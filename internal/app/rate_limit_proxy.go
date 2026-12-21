package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const (
	relayTokenBurstFloor  = 64 * 1024
	relayCopyBufferSize   = 32 * 1024
	relayDialTimeout      = 5 * time.Second
	udpRelaySessionIdle   = 2 * time.Minute
	udpRelayPruneInterval = 30 * time.Second
	udpRelaySessionQueue  = 256
	maxUDPRelayPacket     = 65535
)

// tokenBucket is a concurrency-safe byte bucket. Wait reserves tokens even when
// the bucket is in debt, which keeps concurrent readers/writers on an accurate
// shared schedule instead of waking in a burst when tokens replenish.
type tokenBucket struct {
	mu     sync.Mutex
	rate   float64
	burst  float64
	tokens float64
	last   time.Time
}

func newTokenBucket(bytesPerSecond int64) *tokenBucket {
	if bytesPerSecond <= 0 {
		return nil
	}
	burst := max(int64(relayTokenBurstFloor), bytesPerSecond/10)
	return &tokenBucket{
		rate:   float64(bytesPerSecond),
		burst:  float64(burst),
		tokens: float64(burst),
		last:   time.Now(),
	}
}

func mbpsToBytesPerSecond(mbps int) int64 {
	if mbps <= 0 {
		return 0
	}
	return int64(mbps) * 125000
}

func (bucket *tokenBucket) refillLocked(now time.Time) {
	if bucket.last.IsZero() {
		bucket.last = now
		return
	}
	elapsed := now.Sub(bucket.last)
	if elapsed <= 0 {
		return
	}
	bucket.last = now
	bucket.tokens = min(bucket.burst, bucket.tokens+elapsed.Seconds()*bucket.rate)
}

func (bucket *tokenBucket) Wait(ctx context.Context, n int) error {
	if bucket == nil || n <= 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	for n > 0 {
		chunk := n
		if chunk > int(bucket.burst) {
			chunk = int(bucket.burst)
		}
		if err := bucket.waitChunk(ctx, chunk); err != nil {
			return err
		}
		n -= chunk
	}
	return nil
}

func (bucket *tokenBucket) waitChunk(ctx context.Context, n int) error {
	bucket.mu.Lock()
	now := time.Now()
	bucket.refillLocked(now)
	bucket.tokens -= float64(n)
	var wait time.Duration
	if bucket.tokens < 0 {
		wait = time.Duration((-bucket.tokens / bucket.rate) * float64(time.Second))
		if wait <= 0 {
			wait = time.Nanosecond
		}
	}
	bucket.mu.Unlock()
	if wait <= 0 {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (bucket *tokenBucket) Allow(n int) bool {
	if bucket == nil || n <= 0 {
		return true
	}
	bucket.mu.Lock()
	defer bucket.mu.Unlock()
	bucket.refillLocked(time.Now())
	if bucket.tokens < float64(n) {
		return false
	}
	bucket.tokens -= float64(n)
	return true
}

type relaySpec struct {
	InboundID   string
	Listen      string
	Port        int
	BackendPort int
	TCP         bool
	UDP         bool
	UpMbps      int
	DownMbps    int
	Mode        string
}

func normalizeRelayMode(mode string) string {
	if mode == "per-conn" {
		return "per-conn"
	}
	return "total"
}

func (spec relaySpec) normalized() relaySpec {
	spec.Mode = normalizeRelayMode(spec.Mode)
	if listen, err := parseInboundListen(spec.Listen); err == nil {
		spec.Listen = listen
	}
	return spec
}

func (spec relaySpec) validate() error {
	if spec.InboundID == "" {
		return errors.New("relay inbound ID is required")
	}
	if spec.Port < 1 || spec.Port > 65535 || spec.BackendPort < 1 || spec.BackendPort > 65535 {
		return errors.New("relay ports must be between 1 and 65535")
	}
	if !spec.TCP && !spec.UDP {
		return errors.New("relay requires TCP or UDP")
	}
	if spec.UpMbps < 0 || spec.DownMbps < 0 || spec.UpMbps > 100000 || spec.DownMbps > 100000 {
		return errors.New("relay rate must be between 0 and 100000 Mbps")
	}
	if _, err := parseInboundListen(spec.Listen); err != nil {
		return err
	}
	return nil
}

func relaySpecEqual(left, right relaySpec) bool {
	return left.normalized() == right.normalized()
}

func relayInboundActive(inbound Inbound, now int64) bool {
	if inboundDepleted(inbound, now) {
		return false
	}
	activeClients := 0
	for _, client := range inbound.Clients {
		if !clientDepleted(client, now) {
			activeClients++
		}
	}
	if len(inbound.Clients) > 0 && activeClients == 0 {
		simple := inbound.Type == "mixed" || inbound.Type == "socks" || inbound.Type == "http"
		if !simple || inbound.SimpleAuthEnabled || !inbound.SimpleAuthConfigured {
			return false
		}
	}
	if singleSecretType(inbound.Type) && activeClients == 0 {
		return false
	}
	return true
}

func allocateLoopbackPort(needTCP, needUDP bool) (int, error) {
	if !needTCP && !needUDP {
		return 0, errors.New("relay requires at least one transport")
	}
	var lastErr error
	for attempt := 0; attempt < 64; attempt++ {
		var tcpListener net.Listener
		var udpConn net.PacketConn
		port := 0
		if needTCP {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				lastErr = err
				continue
			}
			tcpListener = listener
			port = listener.Addr().(*net.TCPAddr).Port
		} else {
			conn, err := net.ListenPacket("udp", "127.0.0.1:0")
			if err != nil {
				lastErr = err
				continue
			}
			udpConn = conn
			port = conn.LocalAddr().(*net.UDPAddr).Port
		}
		if needTCP && needUDP {
			conn, err := net.ListenPacket("udp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
			if err != nil {
				_ = tcpListener.Close()
				lastErr = err
				continue
			}
			udpConn = conn
		}
		if tcpListener != nil {
			_ = tcpListener.Close()
		}
		if udpConn != nil {
			_ = udpConn.Close()
		}
		return port, nil
	}
	if lastErr == nil {
		lastErr = errors.New("no loopback port available")
	}
	return 0, fmt.Errorf("allocate loopback relay port: %w", lastErr)
}

func relayReservedPorts(state State) map[int]bool {
	reserved := map[int]bool{}
	for _, inbound := range state.Inbounds {
		if inbound.Port > 0 {
			reserved[inbound.Port] = true
		}
	}
	for _, address := range []string{state.Settings.PanelListen, state.Settings.APIAddress} {
		if _, port := hostPortFromAddress(address); port > 0 {
			reserved[port] = true
		}
	}
	if state.Settings.SubscriptionPort > 0 {
		reserved[state.Settings.SubscriptionPort] = true
	}
	return reserved
}

func rewriteInboundsForCore(inbounds []Inbound, policies map[string]subscriptionInboundPolicy) ([]Inbound, []relaySpec, error) {
	return rewriteInboundsForCoreAt(inbounds, policies, nil, nil, time.Now().UnixMilli())
}

func rewriteInboundsForCoreAt(inbounds []Inbound, policies map[string]subscriptionInboundPolicy,
	preferred map[string]int, extraReserved map[int]bool, now int64) ([]Inbound, []relaySpec, error) {
	rewritten := append([]Inbound(nil), inbounds...)
	reserved := map[int]bool{}
	for port := range extraReserved {
		reserved[port] = true
	}
	for _, inbound := range inbounds {
		if inbound.Port > 0 {
			reserved[inbound.Port] = true
		}
	}
	used := map[int]bool{}
	specs := make([]relaySpec, 0)
	for index := range inbounds {
		inbound := inbounds[index]
		policy, ok := policies[inbound.ID]
		if inbound.Type == "wireguard" || !ok || policy.RateLimit == nil || policy.RateLimit.Engine != "userspace-relay" ||
			policy.RateLimit.UpMbps <= 0 && policy.RateLimit.DownMbps <= 0 {
			continue
		}
		if inbound.Native != nil {
			continue
		}
		if !relayInboundActive(inbound, now) {
			continue
		}
		tcp, udp := inboundBindNetworks(inbound)
		if !tcp && !udp {
			continue
		}
		listen, err := parseInboundListen(inbound.Listen)
		if err != nil {
			return nil, nil, err
		}
		backendPort := 0
		if candidate := preferred[inbound.ID]; candidate > 0 && !used[candidate] && !reserved[candidate] {
			backendPort = candidate
			used[candidate] = true
		}
		for attempt := 0; backendPort == 0 && attempt < 128; attempt++ {
			candidate, err := allocateLoopbackPort(tcp, udp)
			if err != nil {
				return nil, nil, err
			}
			if used[candidate] || reserved[candidate] {
				continue
			}
			backendPort = candidate
			used[candidate] = true
		}
		if backendPort == 0 {
			return nil, nil, fmt.Errorf("no internal relay port available for inbound %s", inbound.ID)
		}
		rewritten[index].Listen = "127.0.0.1"
		rewritten[index].Port = backendPort
		specs = append(specs, relaySpec{
			InboundID:   inbound.ID,
			Listen:      listen,
			Port:        inbound.Port,
			BackendPort: backendPort,
			TCP:         tcp,
			UDP:         udp,
			UpMbps:      policy.RateLimit.UpMbps,
			DownMbps:    policy.RateLimit.DownMbps,
			Mode:        normalizeRelayMode(policy.RateLimit.Mode),
		})
	}
	sort.Slice(specs, func(i, j int) bool { return specs[i].InboundID < specs[j].InboundID })
	return rewritten, specs, nil
}

type rateLimitRelayManager struct {
	opMu         sync.Mutex
	mu           sync.Mutex
	active       map[string]*relayHandle
	backendPorts map[string]int
}

func newRateLimitRelayManager() *rateLimitRelayManager {
	return &rateLimitRelayManager{
		active:       map[string]*relayHandle{},
		backendPorts: map[string]int{},
	}
}

func (manager *rateLimitRelayManager) Prepare(inbounds []Inbound, policies map[string]subscriptionInboundPolicy) ([]Inbound, []relaySpec, error) {
	if manager == nil {
		return rewriteInboundsForCore(inbounds, policies)
	}
	manager.mu.Lock()
	preferred := make(map[string]int, len(manager.backendPorts))
	for id, port := range manager.backendPorts {
		preferred[id] = port
	}
	manager.mu.Unlock()
	rewritten, specs, err := rewriteInboundsForCoreAt(inbounds, policies, preferred, nil, time.Now().UnixMilli())
	if err != nil {
		return nil, nil, err
	}
	return rewritten, specs, nil
}

func (manager *rateLimitRelayManager) prepareState(state State) ([]Inbound, []relaySpec, error) {
	if manager == nil {
		return rewriteInboundsForCore(state.Inbounds, state.SubscriptionPolicy)
	}
	manager.mu.Lock()
	preferred := make(map[string]int, len(manager.backendPorts))
	for id, port := range manager.backendPorts {
		preferred[id] = port
	}
	manager.mu.Unlock()
	rewritten, specs, err := rewriteInboundsForCoreAt(
		state.Inbounds, state.SubscriptionPolicy, preferred, relayReservedPorts(state), time.Now().UnixMilli(),
	)
	if err != nil {
		return nil, nil, err
	}
	return rewritten, specs, nil
}

func (manager *rateLimitRelayManager) Specs() []relaySpec {
	if manager == nil {
		return nil
	}
	manager.mu.Lock()
	defer manager.mu.Unlock()
	specs := make([]relaySpec, 0, len(manager.active))
	for _, handle := range manager.active {
		specs = append(specs, handle.spec)
	}
	sort.Slice(specs, func(i, j int) bool { return specs[i].InboundID < specs[j].InboundID })
	return specs
}

func (manager *rateLimitRelayManager) OwnsBind(inboundID, listen string, port int) (tcp, udp bool) {
	if manager == nil {
		return false, false
	}
	parsed, err := parseInboundListen(listen)
	if err != nil {
		parsed = listen
	}
	manager.mu.Lock()
	defer manager.mu.Unlock()
	for _, handle := range manager.active {
		if handle == nil || handle.spec.InboundID != inboundID || handle.spec.Port != port {
			continue
		}
		if !listenAddressesOverlap(handle.spec.Listen, parsed) {
			continue
		}
		tcp = tcp || handle.spec.TCP
		udp = udp || handle.spec.UDP
	}
	return tcp, udp
}

func backendPortsFromHandles(handles map[string]*relayHandle) map[string]int {
	ports := make(map[string]int, len(handles))
	for id, handle := range handles {
		ports[id] = handle.spec.BackendPort
	}
	return ports
}

func (manager *rateLimitRelayManager) StopMismatched(wanted []relaySpec) error {
	if manager == nil {
		return nil
	}
	manager.opMu.Lock()
	defer manager.opMu.Unlock()
	wantedByID := make(map[string]relaySpec, len(wanted))
	for _, spec := range wanted {
		normalized := spec.normalized()
		wantedByID[normalized.InboundID] = normalized
	}
	manager.mu.Lock()
	toStop := make([]*relayHandle, 0)
	for id, handle := range manager.active {
		want, ok := wantedByID[id]
		if !ok || !relaySpecEqual(handle.spec, want) {
			toStop = append(toStop, handle)
		}
	}
	manager.mu.Unlock()
	var firstErr error
	for _, handle := range toStop {
		if err := handle.Stop(); err != nil && firstErr == nil {
			firstErr = err
		}
		manager.mu.Lock()
		if manager.active[handle.spec.InboundID] == handle {
			delete(manager.active, handle.spec.InboundID)
		}
		manager.mu.Unlock()
	}
	return firstErr
}

func (manager *rateLimitRelayManager) Apply(specs []relaySpec) error {
	if manager == nil {
		return nil
	}
	desired := make(map[string]relaySpec, len(specs))
	for _, spec := range specs {
		spec = spec.normalized()
		if err := spec.validate(); err != nil {
			return err
		}
		if _, duplicate := desired[spec.InboundID]; duplicate {
			return fmt.Errorf("duplicate relay inbound %s", spec.InboundID)
		}
		desired[spec.InboundID] = spec
	}

	manager.opMu.Lock()
	defer manager.opMu.Unlock()
	manager.mu.Lock()
	oldHandles := make(map[string]*relayHandle, len(manager.active))
	for id, handle := range manager.active {
		oldHandles[id] = handle
	}
	manager.mu.Unlock()

	kept := make(map[string]*relayHandle, len(desired))
	toStop := make([]*relayHandle, 0)
	for id, handle := range oldHandles {
		if want, ok := desired[id]; ok && relaySpecEqual(handle.spec, want) {
			kept[id] = handle
			continue
		}
		toStop = append(toStop, handle)
	}
	for _, handle := range toStop {
		_ = handle.Stop()
	}

	ids := make([]string, 0, len(desired))
	for id := range desired {
		if _, ok := kept[id]; !ok {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	started := map[string]*relayHandle{}
	for _, id := range ids {
		handle, err := startRelayHandle(desired[id])
		if err != nil {
			for _, startedHandle := range started {
				_ = startedHandle.Stop()
			}
			restored := make(map[string]*relayHandle, len(oldHandles))
			for keptID, keptHandle := range kept {
				restored[keptID] = keptHandle
			}
			var restoreErr error
			oldIDs := make([]string, 0, len(oldHandles))
			for oldID := range oldHandles {
				oldIDs = append(oldIDs, oldID)
			}
			sort.Strings(oldIDs)
			for _, oldID := range oldIDs {
				if _, isKept := kept[oldID]; isKept {
					continue
				}
				oldHandle := oldHandles[oldID]
				restarted, restartErr := startRelayHandle(oldHandle.spec)
				if restartErr != nil {
					if restoreErr == nil {
						restoreErr = restartErr
					}
					continue
				}
				restored[oldID] = restarted
			}
			manager.mu.Lock()
			manager.active = restored
			manager.backendPorts = backendPortsFromHandles(restored)
			manager.mu.Unlock()
			if restoreErr != nil {
				return fmt.Errorf("start relay %s: %w; restore old relays: %v", id, err, restoreErr)
			}
			return fmt.Errorf("start relay %s: %w", id, err)
		}
		started[id] = handle
	}

	nextActive := make(map[string]*relayHandle, len(desired))
	for id, handle := range kept {
		nextActive[id] = handle
	}
	for id, handle := range started {
		nextActive[id] = handle
	}
	manager.mu.Lock()
	manager.active = nextActive
	manager.backendPorts = backendPortsFromHandles(nextActive)
	manager.mu.Unlock()
	return nil
}

func (manager *rateLimitRelayManager) StopAll() error {
	return manager.Apply(nil)
}

type relayHandle struct {
	spec        relaySpec
	ctx         context.Context
	cancel      context.CancelFunc
	tcpListener net.Listener
	udpConn     net.PacketConn
	totalUp     *tokenBucket
	totalDown   *tokenBucket
	mu          sync.Mutex
	closed      bool
	tcpConns    map[net.Conn]struct{}
	sessions    map[string]*udpRelaySession
	loopWG      sync.WaitGroup
	connWG      sync.WaitGroup
	stopOnce    sync.Once
	stopErr     error
}

type udpRelaySession struct {
	ctx          context.Context
	cancel       context.CancelFunc
	clientAddr   *net.UDPAddr
	backend      *net.UDPConn
	incoming     chan []byte
	up           *tokenBucket
	down         *tokenBucket
	lastActivity atomic.Int64
}

func (session *udpRelaySession) touch() {
	session.lastActivity.Store(time.Now().UnixNano())
}

func startRelayHandle(spec relaySpec) (*relayHandle, error) {
	spec = spec.normalized()
	if err := spec.validate(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	handle := &relayHandle{
		spec:      spec,
		ctx:       ctx,
		cancel:    cancel,
		totalUp:   newTokenBucket(mbpsToBytesPerSecond(spec.UpMbps)),
		totalDown: newTokenBucket(mbpsToBytesPerSecond(spec.DownMbps)),
		tcpConns:  map[net.Conn]struct{}{},
		sessions:  map[string]*udpRelaySession{},
	}
	address := net.JoinHostPort(spec.Listen, strconv.Itoa(spec.Port))
	if spec.TCP {
		listener, err := net.Listen("tcp", address)
		if err != nil {
			cancel()
			return nil, err
		}
		handle.tcpListener = listener
	}
	if spec.UDP {
		packetConn, err := net.ListenPacket("udp", address)
		if err != nil {
			if handle.tcpListener != nil {
				_ = handle.tcpListener.Close()
			}
			cancel()
			return nil, err
		}
		handle.udpConn = packetConn
	}
	if handle.tcpListener != nil {
		handle.loopWG.Add(1)
		go handle.acceptTCP()
	}
	if handle.udpConn != nil {
		handle.loopWG.Add(1)
		go handle.readUDP()
		handle.loopWG.Add(1)
		go handle.pruneUDPSessions()
	}
	return handle, nil
}

func (handle *relayHandle) isClosed() bool {
	handle.mu.Lock()
	defer handle.mu.Unlock()
	return handle.closed
}

func (handle *relayHandle) Stop() error {
	handle.stopOnce.Do(func() {
		handle.mu.Lock()
		handle.closed = true
		tcpListener := handle.tcpListener
		udpConn := handle.udpConn
		handle.mu.Unlock()
		handle.cancel()
		var stopErr error
		if tcpListener != nil {
			if err := tcpListener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				stopErr = err
			}
		}
		if udpConn != nil {
			if err := udpConn.Close(); err != nil && !errors.Is(err, net.ErrClosed) && stopErr == nil {
				stopErr = err
			}
		}
		handle.loopWG.Wait()
		handle.mu.Lock()
		conns := make([]net.Conn, 0, len(handle.tcpConns))
		for conn := range handle.tcpConns {
			conns = append(conns, conn)
		}
		sessions := make([]*udpRelaySession, 0, len(handle.sessions))
		for _, session := range handle.sessions {
			sessions = append(sessions, session)
		}
		handle.tcpConns = map[net.Conn]struct{}{}
		handle.sessions = map[string]*udpRelaySession{}
		handle.mu.Unlock()
		for _, conn := range conns {
			_ = conn.Close()
		}
		for _, session := range sessions {
			session.cancel()
			_ = session.backend.Close()
		}
		handle.connWG.Wait()
		handle.stopErr = stopErr
	})
	return handle.stopErr
}

func (handle *relayHandle) addTCPConn(conn net.Conn) bool {
	handle.mu.Lock()
	defer handle.mu.Unlock()
	if handle.closed {
		return false
	}
	handle.tcpConns[conn] = struct{}{}
	return true
}

func (handle *relayHandle) removeTCPConn(conn net.Conn) {
	handle.mu.Lock()
	delete(handle.tcpConns, conn)
	handle.mu.Unlock()
}

func (handle *relayHandle) acceptTCP() {
	defer handle.loopWG.Done()
	for {
		conn, err := handle.tcpListener.Accept()
		if err != nil {
			if handle.isClosed() || errors.Is(err, net.ErrClosed) {
				return
			}
			var networkError net.Error
			if errors.As(err, &networkError) && networkError.Temporary() {
				time.Sleep(10 * time.Millisecond)
				continue
			}
			return
		}
		if !handle.addTCPConn(conn) {
			_ = conn.Close()
			continue
		}
		handle.connWG.Add(1)
		go handle.serveTCPConn(conn)
	}
}

func (handle *relayHandle) serveTCPConn(client net.Conn) {
	defer handle.connWG.Done()
	defer func() {
		handle.removeTCPConn(client)
		_ = client.Close()
	}()
	dialer := net.Dialer{Timeout: relayDialTimeout}
	backend, err := dialer.DialContext(handle.ctx, "tcp",
		net.JoinHostPort("127.0.0.1", strconv.Itoa(handle.spec.BackendPort)))
	if err != nil {
		return
	}
	if !handle.addTCPConn(backend) {
		_ = backend.Close()
		return
	}
	defer func() {
		handle.removeTCPConn(backend)
		_ = backend.Close()
	}()
	up, down := handle.totalUp, handle.totalDown
	if handle.spec.Mode == "per-conn" {
		up = newTokenBucket(mbpsToBytesPerSecond(handle.spec.UpMbps))
		down = newTokenBucket(mbpsToBytesPerSecond(handle.spec.DownMbps))
	}
	done := make(chan error, 2)
	go func() {
		err := copyRateLimited(backend, client, up, handle.ctx)
		closeWrite(backend)
		done <- err
	}()
	go func() {
		err := copyRateLimited(client, backend, down, handle.ctx)
		closeWrite(client)
		done <- err
	}()
	if err := <-done; err != nil {
		_ = client.Close()
		_ = backend.Close()
	}
	<-done
}

func copyRateLimited(dst io.Writer, src io.Reader, bucket *tokenBucket, ctx context.Context) error {
	buffer := make([]byte, relayCopyBufferSize)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, readErr := src.Read(buffer)
		if n > 0 {
			if err := bucket.Wait(ctx, n); err != nil {
				return err
			}
			data := buffer[:n]
			for len(data) > 0 {
				written, writeErr := dst.Write(data)
				if written > 0 {
					data = data[written:]
				}
				if writeErr != nil {
					return writeErr
				}
				if written == 0 {
					return io.ErrShortWrite
				}
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			return readErr
		}
	}
}

func closeWrite(conn net.Conn) {
	if half, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = half.CloseWrite()
		return
	}
	_ = conn.Close()
}

func cloneUDPAddr(address net.Addr) *net.UDPAddr {
	if udp, ok := address.(*net.UDPAddr); ok {
		cloned := *udp
		if udp.IP != nil {
			cloned.IP = append(net.IP(nil), udp.IP...)
		}
		return &cloned
	}
	host, portText, err := net.SplitHostPort(address.String())
	if err != nil {
		return &net.UDPAddr{}
	}
	port, _ := strconv.Atoi(portText)
	return &net.UDPAddr{IP: net.ParseIP(host), Port: port}
}

func (handle *relayHandle) readUDP() {
	defer handle.loopWG.Done()
	buffer := make([]byte, maxUDPRelayPacket)
	for {
		n, address, err := handle.udpConn.ReadFrom(buffer)
		if err != nil {
			if handle.isClosed() || errors.Is(err, net.ErrClosed) {
				return
			}
			var networkError net.Error
			if errors.As(err, &networkError) && networkError.Temporary() {
				time.Sleep(10 * time.Millisecond)
				continue
			}
			return
		}
		if n <= 0 {
			continue
		}
		key := address.String()
		handle.mu.Lock()
		if handle.closed {
			handle.mu.Unlock()
			return
		}
		session := handle.sessions[key]
		if session == nil {
			backendAddress := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: handle.spec.BackendPort}
			backend, dialErr := net.DialUDP("udp", nil, backendAddress)
			if dialErr != nil {
				handle.mu.Unlock()
				continue
			}
			sessionCtx, cancel := context.WithCancel(handle.ctx)
			session = &udpRelaySession{
				ctx:        sessionCtx,
				cancel:     cancel,
				clientAddr: cloneUDPAddr(address),
				backend:    backend,
				incoming:   make(chan []byte, udpRelaySessionQueue),
			}
			if handle.spec.Mode == "per-conn" {
				session.up = newTokenBucket(mbpsToBytesPerSecond(handle.spec.UpMbps))
				session.down = newTokenBucket(mbpsToBytesPerSecond(handle.spec.DownMbps))
			} else {
				session.up = handle.totalUp
				session.down = handle.totalDown
			}
			session.touch()
			handle.sessions[key] = session
			handle.connWG.Add(2)
			go handle.serveUDPUpload(key, session)
			go handle.serveUDPDownload(key, session)
		}
		handle.mu.Unlock()
		packet := append([]byte(nil), buffer[:n]...)
		session.touch()
		select {
		case <-handle.ctx.Done():
		case session.incoming <- packet:
		default:
		}
	}
}

func (handle *relayHandle) closeUDPSession(key string, session *udpRelaySession) {
	handle.mu.Lock()
	if handle.sessions[key] == session {
		delete(handle.sessions, key)
	}
	handle.mu.Unlock()
	session.cancel()
	_ = session.backend.Close()
}

func (handle *relayHandle) serveUDPUpload(key string, session *udpRelaySession) {
	defer handle.connWG.Done()
	defer handle.closeUDPSession(key, session)
	for {
		select {
		case <-session.ctx.Done():
			return
		case packet := <-session.incoming:
			if len(packet) == 0 {
				continue
			}
			if err := session.up.Wait(session.ctx, len(packet)); err != nil {
				return
			}
			if _, err := session.backend.Write(packet); err != nil {
				return
			}
			session.touch()
		}
	}
}

func (handle *relayHandle) serveUDPDownload(key string, session *udpRelaySession) {
	defer handle.connWG.Done()
	defer handle.closeUDPSession(key, session)
	buffer := make([]byte, maxUDPRelayPacket)
	for {
		n, err := session.backend.Read(buffer)
		if err != nil {
			return
		}
		if n <= 0 {
			continue
		}
		if err = session.down.Wait(session.ctx, n); err != nil {
			return
		}
		if _, err = handle.udpConn.WriteTo(buffer[:n], session.clientAddr); err != nil {
			if handle.isClosed() || errors.Is(err, net.ErrClosed) {
				return
			}
			return
		}
		session.touch()
	}
}

func (handle *relayHandle) pruneUDPSessions() {
	defer handle.loopWG.Done()
	ticker := time.NewTicker(udpRelayPruneInterval)
	defer ticker.Stop()
	for {
		select {
		case <-handle.ctx.Done():
			return
		case now := <-ticker.C:
			cutoff := now.Add(-udpRelaySessionIdle).UnixNano()
			expired := make([]*udpRelaySession, 0)
			handle.mu.Lock()
			for key, session := range handle.sessions {
				if session.lastActivity.Load() < cutoff {
					delete(handle.sessions, key)
					expired = append(expired, session)
				}
			}
			handle.mu.Unlock()
			for _, session := range expired {
				session.cancel()
				_ = session.backend.Close()
			}
		}
	}
}
