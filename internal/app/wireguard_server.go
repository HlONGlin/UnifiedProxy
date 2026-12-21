package app

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.zx2c4.com/wireguard/device"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"
)

type wgID struct{ inbound, client string }
type wgCounter struct {
	upBytes, downBytes atomic.Uint64
	lastOnlineUnix     atomic.Int64
}
type wgDelta struct {
	up, down uint64
	last     int64
}
type wireguardManager struct {
	mu       sync.Mutex
	gateways map[string]*wgGateway
	counters sync.Map
	binds    sync.Map
}

func (m *wireguardManager) OwnsBind(id, listen string, port int) bool {
	if m == nil {
		return false
	}
	a, _ := m.binds.Load(id)
	return a == net.JoinHostPort(listen, strconv.Itoa(port))
}

// SnapshotTraffic drains each interval once, including peers removed since the last sample.
func (m *wireguardManager) SnapshotTraffic() map[wgID]wgDelta {
	if m == nil {
		return nil
	}
	result := map[wgID]wgDelta{}
	m.counters.Range(func(k, v any) bool {
		c := v.(*wgCounter)
		d := wgDelta{c.upBytes.Swap(0), c.downBytes.Swap(0), c.lastOnlineUnix.Load()}
		if d.up+d.down > 0 {
			result[k.(wgID)] = d
		}
		return true
	})
	return result
}

func (m *wireguardManager) StopAll() {
	if m != nil {
		_ = m.Apply(State{})
	}
}

// StopMismatched closes any running WireGuard gateway that is removed or whose
// bind/network parameters changed, releasing its UDP port before Mihomo reloads.
func (m *wireguardManager) StopMismatched(state State) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UnixMilli()
	desired := map[string]Inbound{}
	for _, i := range state.Inbounds {
		if i.Type != "wireguard" || inboundDepleted(i, now) {
			continue
		}
		listen, err := parseInboundListen(i.Listen)
		if err != nil {
			continue
		}
		i.Listen = listen
		desired[i.ID] = i
	}
	for id, g := range m.gateways {
		i, ok := desired[id]
		a, b := i.WireGuard, g.in.WireGuard
		if !ok || i.Listen != g.in.Listen || i.Port != g.in.Port || a.Address != b.Address || a.Address6 != b.Address6 || a.PrivateKey != b.PrivateKey || a.MTU != b.MTU {
			g.close()
			delete(m.gateways, id)
			m.binds.Delete(id)
		}
	}
}

func (m *wireguardManager) Apply(state State) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.gateways == nil {
		m.gateways = map[string]*wgGateway{}
	}
	now := time.Now().UnixMilli()
	desired := map[string]Inbound{}
	for _, i := range state.Inbounds {
		if i.Type != "wireguard" || inboundDepleted(i, now) {
			continue
		}
		var err error
		i.Listen, err = parseInboundListen(i.Listen)
		if err != nil {
			return err
		}
		i.Clients = append([]Client(nil), i.Clients...)
		if err = normalizeWG(&i); err != nil {
			return err
		}
		desired[i.ID] = i
	}
	for id, g := range m.gateways {
		i, ok := desired[id]
		a, b := i.WireGuard, g.in.WireGuard
		if !ok || i.Listen != g.in.Listen || i.Port != g.in.Port || a.Address != b.Address || a.Address6 != b.Address6 || a.PrivateKey != b.PrivateKey || a.MTU != b.MTU {
			g.close()
			delete(m.gateways, id)
			m.binds.Delete(id)
		}
	}
	for id, i := range desired {
		g := m.gateways[id]
		if g == nil {
			settings := i
			settings.Clients = nil
			g = &wgGateway{in: settings, peers: map[string]*wgPeer{}, sources: map[string]*wgPeer{}, sessions: map[stack.TransportEndpointID]bool{}}
			t, e := g.newTun()
			if e != nil {
				return e
			}
			g.dev = device.NewDevice(t, &wgBind{ip: net.ParseIP(i.Listen)}, device.NewLogger(device.LogLevelSilent, ""))
			if e = g.dev.IpcSet(fmt.Sprintf("private_key=%s\nlisten_port=%d\n", wgHex(i.WireGuard.PrivateKey), i.Port)); e == nil {
				e = g.dev.Up()
			}
			if e != nil {
				g.close()
				return fmt.Errorf("WireGuard listen %s:%d: %w", i.Listen, i.Port, e)
			}
			m.gateways[id] = g
			m.binds.Store(id, net.JoinHostPort(i.Listen, strconv.Itoa(i.Port)))
		}
		if err := g.update(m, i, state.SubscriptionPolicy[id], now); err != nil {
			return err
		}
	}
	// Drop counters only after all writers for an old peer have stopped.
	m.counters.Range(func(key, value any) bool {
		id := key.(wgID)
		c := value.(*wgCounter)
		g := m.gateways[id.inbound]
		if (g == nil || g.peers[id.client] == nil) && c.upBytes.Load() == 0 && c.downBytes.Load() == 0 {
			m.counters.CompareAndDelete(key, c)
		}
		return true
	})
	return nil
}

func wgHex(s string) string { b, _ := wgKey(s); return hex.EncodeToString(b) }

type wgLimit struct {
	spec     subscriptionRateLimit
	up, down *tokenBucket
}

func newWGLimit(s subscriptionRateLimit) *wgLimit {
	return &wgLimit{s, newTokenBucket(mbpsToBytesPerSecond(s.UpMbps)), newTokenBucket(mbpsToBytesPerSecond(s.DownMbps))}
}

func setWGLimit(dst *atomic.Pointer[wgLimit], s subscriptionRateLimit) {
	if old := dst.Load(); old == nil || old.spec != s {
		dst.Store(newWGLimit(s))
	}
}

type wgPeer struct {
	ctx     context.Context
	cancel  context.CancelFunc
	client  Client
	active  sync.WaitGroup
	counter *wgCounter
	limit   atomic.Pointer[wgLimit]
}
type wgGateway struct {
	in       Inbound
	dev      *device.Device
	stack    *stack.Stack
	limit    atomic.Pointer[wgLimit]
	peers    map[string]*wgPeer
	mu       sync.Mutex
	sources  map[string]*wgPeer
	sessions map[stack.TransportEndpointID]bool
	active   sync.WaitGroup
}

func (g *wgGateway) close() {
	g.mu.Lock()
	clear(g.sources)
	for _, p := range g.peers {
		p.cancel()
	}
	g.mu.Unlock()
	g.dev.Close()
	g.stack.Close()
	g.active.Wait()
	g.stack.Wait()
}

func (g *wgGateway) update(m *wireguardManager, i Inbound, policy subscriptionInboundPolicy, now int64) error {
	var shared subscriptionRateLimit
	if policy.RateLimit != nil {
		shared = *policy.RateLimit
	}
	setWGLimit(&g.limit, shared)
	want := map[string]Client{}
	for _, c := range i.Clients {
		if !clientDepleted(c, now) {
			want[c.ID] = c
		}
	}
	for id, p := range g.peers {
		c, ok := want[id]
		old := p.client
		if ok && c.WGPublicKey == old.WGPublicKey && c.WGPresharedKey == old.WGPresharedKey && c.WGAddress == old.WGAddress && c.WGAddress6 == old.WGAddress6 {
			continue
		}
		g.mu.Lock()
		for _, a := range wgAddresses(old) {
			delete(g.sources, strings.Split(a, "/")[0])
		}
		p.cancel()
		g.mu.Unlock()
		if e := g.dev.IpcSet("public_key=" + wgHex(old.WGPublicKey) + "\nremove=true\n"); e != nil {
			return e
		}
		p.active.Wait()
		delete(g.peers, id)
	}
	for id, c := range want {
		if p := g.peers[id]; p != nil {
			setWGLimit(&p.limit, policy.PerClientRateLimit[id])
			continue
		}
		cfg := "public_key=" + wgHex(c.WGPublicKey) + "\n"
		if c.WGPresharedKey != "" {
			cfg += "preshared_key=" + wgHex(c.WGPresharedKey) + "\n"
		}
		for _, a := range wgAddresses(c) {
			cfg += "allowed_ip=" + a + "\n"
		}
		if err := g.dev.IpcSet(cfg); err != nil {
			return err
		}
		v, _ := m.counters.LoadOrStore(wgID{i.ID, id}, &wgCounter{})
		p := &wgPeer{client: c, counter: v.(*wgCounter)}
		p.ctx, p.cancel = context.WithCancel(context.Background())
		setWGLimit(&p.limit, policy.PerClientRateLimit[id])
		g.peers[id] = p
		g.mu.Lock()
		for _, a := range wgAddresses(c) {
			g.sources[netip.MustParsePrefix(a).Addr().String()] = p
		}
		g.mu.Unlock()
	}
	return nil
}

func (g *wgGateway) reserve(id stack.TransportEndpointID, datagram bool) *wgPeer {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.sources[id.RemoteAddress.String()]
	if p == nil {
		return nil
	}
	if datagram {
		if len(g.sessions) >= 2048 || g.sessions[id] {
			return nil
		}
		g.sessions[id] = true
	}
	g.active.Add(1)
	if datagram {
		p.active.Add(1)
	}
	return p
}

func (g *wgGateway) tcp(r *tcp.ForwarderRequest) {
	id := r.ID()
	p := g.reserve(id, false)
	if p == nil {
		r.Complete(true)
		return
	}
	defer g.active.Done()
	var q waiter.Queue
	ep, err := r.CreateEndpoint(&q)
	r.Complete(err != nil)
	if err != nil {
		return
	}
	// A half-open TCP handshake must not delay revocation. Recheck ownership
	// before starting the dial, since the tunnel IP may have been reassigned.
	g.mu.Lock()
	if g.sources[id.RemoteAddress.String()] != p {
		g.mu.Unlock()
		ep.Close()
		return
	}
	p.active.Add(1)
	g.mu.Unlock()
	defer p.active.Done()
	g.forward(p, id, gonet.NewTCPConn(&q, ep), "tcp")
}

func (g *wgGateway) udp(r *udp.ForwarderRequest) {
	id := r.ID()
	p := g.reserve(id, true)
	if p == nil {
		return
	}
	done := func() { g.mu.Lock(); delete(g.sessions, id); g.mu.Unlock(); p.active.Done(); g.active.Done() }
	var q waiter.Queue
	ep, err := r.CreateEndpoint(&q)
	if err != nil {
		done()
		return
	}
	go func() { defer done(); g.forward(p, id, gonet.NewUDPConn(&q, ep), "udp") }()
}

func (g *wgGateway) forward(p *wgPeer, id stack.TransportEndpointID, local net.Conn, network string) {
	defer local.Close()
	dst := net.JoinHostPort(id.LocalAddress.String(), strconv.Itoa(int(id.LocalPort)))
	remote, e := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(p.ctx, network, dst)
	if e != nil {
		return
	}
	defer remote.Close()
	ctx, cancel := context.WithCancel(p.ctx)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { local.Close(); remote.Close() })
	defer stop()
	idle := time.Duration(0)
	if network == "udp" {
		idle = 2 * time.Minute
		if id.LocalPort == 53 {
			idle = 30 * time.Second
		}
	}
	refresh := func() {
		if idle != 0 {
			until := time.Now().Add(idle)
			local.SetDeadline(until)
			remote.SetDeadline(until)
		}
	}
	refresh()
	pump := func(to, from net.Conn, upload bool) {
		size := 16384
		if idle != 0 {
			size = 65535
		}
		buf := make([]byte, size)
		var prev, limits [2]*wgLimit
		for {
			n, err := from.Read(buf)
			if n > 0 || idle != 0 && err == nil {
				for j, l := range [2]*wgLimit{g.limit.Load(), p.limit.Load()} {
					if prev[j] != l {
						prev[j] = l
						limits[j] = l
						if l.spec.Mode == "per-conn" {
							limits[j] = newWGLimit(l.spec)
						}
					}
					b := limits[j].down
					if upload {
						b = limits[j].up
					}
					if b.Wait(ctx, n) != nil {
						cancel()
						return
					}
				}
				if ctx.Err() != nil {
					return
				}
				written, we := to.Write(buf[:n])
				count := &p.counter.downBytes
				if upload {
					count = &p.counter.upBytes
				}
				p.counter.lastOnlineUnix.Store(time.Now().Unix())
				count.Add(uint64(written))
				if we != nil || written != n {
					cancel()
					return
				}
				refresh()
			}
			if err != nil {
				if idle == 0 && err == io.EOF {
					if half, ok := to.(interface{ CloseWrite() error }); ok {
						half.CloseWrite()
						to.SetReadDeadline(time.Now().Add(2 * time.Minute))
						return
					}
				}
				cancel()
				return
			}
		}
	}
	done := make(chan struct{})
	go func() { defer close(done); pump(remote, local, true) }()
	pump(local, remote, false)
	<-done
}

func (m *CoreManager) ensureWGLocked() *wireguardManager {
	if m.wg == nil {
		m.wg = &wireguardManager{}
	}
	return m.wg
}

func wgOnly(s State) State {
	out := State{SubscriptionPolicy: s.SubscriptionPolicy}
	for _, in := range s.Inbounds {
		if in.Type == "wireguard" {
			in.Clients = append([]Client(nil), in.Clients...)
			out.Inbounds = append(out.Inbounds, in)
		}
	}
	return out
}

func (m *CoreManager) syncWireGuard() error {
	m.coreMu.Lock()
	defer m.coreMu.Unlock()
	m.mu.Lock()
	if m.remote || m.fleetApplying || !m.runningLocked() {
		m.mu.Unlock()
		return nil
	}
	s := wgOnly(m.state)
	wg := m.ensureWGLocked()
	m.mu.Unlock()
	e := wg.Apply(s)
	m.mu.Lock()
	if e != nil {
		m.addLogLocked("WireGuard: " + e.Error())
	}
	alive := m.runningLocked()
	m.mu.Unlock()
	if !alive {
		wg.StopAll()
	}
	return e
}

func (m *CoreManager) collectWGLocked() bool {
	d := m.wg.SnapshotTraffic()
	if len(d) == 0 {
		return false
	}
	now := time.Now()
	for _, v := range d {
		m.state.Traffic.Up += v.up
		m.state.Traffic.Down += v.down
		m.state.Traffic.AllTimeUp += v.up
		m.state.Traffic.AllTimeDown += v.down
		m.state.Traffic.UpdatedAt = now.Format(time.RFC3339)
	}
	for j := range m.state.Inbounds {
		i := &m.state.Inbounds[j]
		if i.Type != "wireguard" {
			continue
		}
		for k := range i.Clients {
			c := &i.Clients[k]
			v, ok := d[wgID{i.ID, c.ID}]
			if !ok {
				continue
			}
			addTraffic(&i.Traffic, v.up, v.down)
			m.recordExternalInboundDeltaLocked(i.ID, i.Name, v.up, v.down)
			addTraffic(&c.Traffic, v.up, v.down)
			c.LastOnline = time.Unix(v.last, 0).Format(time.RFC3339)
			if c.FirstOnline == "" {
				c.FirstOnline = c.LastOnline
				if c.ExpireAfterDays > 0 && c.ExpiryTime == 0 {
					c.ExpiryTime = now.AddDate(0, 0, c.ExpireAfterDays).UnixMilli()
				}
			}
			m.recordExternalClientDeltaLocked(i.ID, *c, v.up, v.down)
		}
	}
	return true
}
