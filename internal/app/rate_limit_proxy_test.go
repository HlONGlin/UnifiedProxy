package app

import (
	"bytes"
	"context"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func freeTCPRelayTestPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	return port
}

func freeUDPRelayTestPort(t *testing.T) int {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := conn.LocalAddr().(*net.UDPAddr).Port
	_ = conn.Close()
	return port
}

func startTCPStreamTestServer(t *testing.T, payloadSize int) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				chunk := bytes.Repeat([]byte("download-data-"), 2048)
				remaining := payloadSize
				for remaining > 0 {
					size := min(len(chunk), remaining)
					if _, err := conn.Write(chunk[:size]); err != nil {
						return
					}
					remaining -= size
				}
			}(conn)
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port
}

func startTCPUploadAckTestServer(t *testing.T, payloadSize int) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				if _, err := io.CopyN(io.Discard, conn, int64(payloadSize)); err != nil {
					return
				}
				_, _ = conn.Write([]byte{0x4f, 0x4b})
			}(conn)
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port
}

func TestRateLimitRelayTCPRateAndCleanup(t *testing.T) {
	const payloadSize = 512 * 1024
	backendPort := startTCPStreamTestServer(t, payloadSize)
	publicPort := freeTCPRelayTestPort(t)
	manager := newRateLimitRelayManager()
	spec := relaySpec{
		InboundID: "download", Listen: "127.0.0.1", Port: publicPort, BackendPort: backendPort,
		TCP: true, DownMbps: 2, Mode: "total",
	}
	if err := manager.Apply([]relaySpec{spec}); err != nil {
		t.Fatal(err)
	}
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(publicPort))
	start := time.Now()
	conn, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(conn)
	_ = conn.Close()
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != payloadSize {
		t.Fatalf("download size = %d, want %d", len(data), payloadSize)
	}
	if elapsed < 1200*time.Millisecond {
		t.Fatalf("2 Mbps download completed too fast: %v", elapsed)
	}
	if elapsed > 6*time.Second {
		t.Fatalf("2 Mbps download completed too slowly: %v", elapsed)
	}
	measuredMbps := float64(len(data)*8) / elapsed.Seconds() / 1e6
	if measuredMbps > 4 {
		t.Fatalf("measured download rate %.2f Mbps exceeded tolerance for 2 Mbps", measuredMbps)
	}
	if err := manager.StopAll(); err != nil {
		t.Fatal(err)
	}
	rebound, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatalf("public TCP port was not released: %v", err)
	}
	_ = rebound.Close()

	uploadBackend := startTCPUploadAckTestServer(t, payloadSize)
	uploadPublic := freeTCPRelayTestPort(t)
	uploadSpec := relaySpec{
		InboundID: "upload", Listen: "127.0.0.1", Port: uploadPublic, BackendPort: uploadBackend,
		TCP: true, UpMbps: 2, Mode: "total",
	}
	if err = manager.Apply([]relaySpec{uploadSpec}); err != nil {
		t.Fatal(err)
	}
	defer manager.StopAll()
	uploadAddress := net.JoinHostPort("127.0.0.1", strconv.Itoa(uploadPublic))
	uploadConn, err := net.DialTimeout("tcp", uploadAddress, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer uploadConn.Close()
	payload := bytes.Repeat([]byte("u"), payloadSize)
	start = time.Now()
	if _, err = uploadConn.Write(payload); err != nil {
		t.Fatal(err)
	}
	ack := make([]byte, 2)
	if _, err = io.ReadFull(uploadConn, ack); err != nil {
		t.Fatal(err)
	}
	uploadElapsed := time.Since(start)
	if string(ack) != "OK" {
		t.Fatalf("upload ack = %q", ack)
	}
	if uploadElapsed < 1200*time.Millisecond {
		t.Fatalf("2 Mbps upload completed too fast: %v", uploadElapsed)
	}
	if uploadElapsed > 6*time.Second {
		t.Fatalf("2 Mbps upload completed too slowly: %v", uploadElapsed)
	}
	measuredUploadMbps := float64(len(payload)*8) / uploadElapsed.Seconds() / 1e6
	if measuredUploadMbps > 4 {
		t.Fatalf("measured upload rate %.2f Mbps exceeded tolerance for 2 Mbps", measuredUploadMbps)
	}
}

func runConcurrentTCPDownloads(t *testing.T, mode string, perConnectionBytes int) time.Duration {
	t.Helper()
	backendPort := startTCPStreamTestServer(t, perConnectionBytes)
	publicPort := freeTCPRelayTestPort(t)
	manager := newRateLimitRelayManager()
	err := manager.Apply([]relaySpec{{
		InboundID: mode, Listen: "127.0.0.1", Port: publicPort, BackendPort: backendPort,
		TCP: true, DownMbps: 2, Mode: mode,
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.StopAll()
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(publicPort))
	start := time.Now()
	var wg sync.WaitGroup
	errCh := make(chan error, 2)
	for index := 0; index < 2; index++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			conn, err := net.DialTimeout("tcp", address, time.Second)
			if err != nil {
				errCh <- err
				return
			}
			defer conn.Close()
			data, err := io.ReadAll(conn)
			if err != nil {
				errCh <- err
				return
			}
			if len(data) != perConnectionBytes {
				errCh <- io.ErrUnexpectedEOF
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatal(err)
		}
	}
	return time.Since(start)
}

func TestRateLimitRelayTCPTotalAndPerConnectionModes(t *testing.T) {
	const perConnectionBytes = 192 * 1024
	totalElapsed := runConcurrentTCPDownloads(t, "total", perConnectionBytes)
	perConnectionElapsed := runConcurrentTCPDownloads(t, "per-conn", perConnectionBytes)
	if totalElapsed < 900*time.Millisecond {
		t.Fatalf("total mode did not share the 2 Mbps bucket: %v", totalElapsed)
	}
	if perConnectionElapsed < 250*time.Millisecond {
		t.Fatalf("per-conn mode rate too fast: %v", perConnectionElapsed)
	}
	if perConnectionElapsed >= time.Duration(float64(totalElapsed)*0.8) {
		t.Fatalf("per-conn should finish materially faster than shared total: total=%v per-conn=%v",
			totalElapsed, perConnectionElapsed)
	}
}

func TestRateLimitRelayUDPForwardingAndCleanup(t *testing.T) {
	backend, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	go func() {
		buffer := make([]byte, 2048)
		for {
			n, address, err := backend.ReadFromUDP(buffer)
			if err != nil {
				return
			}
			_, _ = backend.WriteToUDP(buffer[:n], address)
		}
	}()
	backendPort := backend.LocalAddr().(*net.UDPAddr).Port
	publicPort := freeUDPRelayTestPort(t)
	manager := newRateLimitRelayManager()
	spec := relaySpec{
		InboundID: "udp", Listen: "127.0.0.1", Port: publicPort, BackendPort: backendPort,
		UDP: true, UpMbps: 2, DownMbps: 2, Mode: "per-conn",
	}
	if err = manager.Apply([]relaySpec{spec}); err != nil {
		t.Fatal(err)
	}
	address := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: publicPort}
	client, err := net.DialUDP("udp", nil, address)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	const packetCount = 200
	const packetSize = 1024
	seen := map[byte]bool{}
	readErr := make(chan error, 1)
	go func() {
		_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
		buffer := make([]byte, 2048)
		for len(seen) < packetCount {
			n, err := client.Read(buffer)
			if err != nil {
				readErr <- err
				return
			}
			if n != packetSize {
				readErr <- io.ErrUnexpectedEOF
				return
			}
			seen[buffer[0]] = true
		}
		readErr <- nil
	}()
	start := time.Now()
	for index := 0; index < packetCount; index++ {
		packet := bytes.Repeat([]byte{byte(index)}, packetSize)
		if _, err = client.Write(packet); err != nil {
			t.Fatal(err)
		}
		// Small pacing keeps the public UDP receive buffer from dropping packets
		// while still allowing the relay's token buckets to shape the stream.
		time.Sleep(500 * time.Microsecond)
	}
	if err = <-readErr; err != nil {
		t.Fatalf("UDP relay did not return all packets: %v (%d/%d)", err, len(seen), packetCount)
	}
	elapsed := time.Since(start)
	if elapsed < 300*time.Millisecond {
		t.Fatalf("UDP relay did not throttle 2 Mbps stream: %v", elapsed)
	}
	if elapsed > 4*time.Second {
		t.Fatalf("UDP relay too slow: %v", elapsed)
	}
	if err = manager.StopAll(); err != nil {
		t.Fatal(err)
	}
	rebound, err := net.ListenPacket("udp", net.JoinHostPort("127.0.0.1", strconv.Itoa(publicPort)))
	if err != nil {
		t.Fatalf("public UDP port was not released: %v", err)
	}
	_ = rebound.Close()
}

func singleUserPolicyInbound(id, protocol string, port int) Inbound {
	return Inbound{
		ID: id, Name: id, Type: protocol, Listen: "0.0.0.0", Port: port, Enabled: true,
		Hysteria: HysteriaSettings{Up: "80 Mbps"},
		Clients: []Client{{
			ID: "user", Name: "user", Username: "user", Password: "test-password",
			UUID: "11111111-1111-4111-8111-111111111111", Enabled: true,
		}},
	}
}

func TestApplySubscriptionPolicyAllProtocolsAndRestore(t *testing.T) {
	state := State{Inbounds: []Inbound{
		singleUserPolicyInbound("vless", "vless", 20001),
		singleUserPolicyInbound("mieru", "mieru", 20002),
		singleUserPolicyInbound("trojan", "trojan", 20003),
		singleUserPolicyInbound("tuic", "tuic", 20004),
		singleUserPolicyInbound("hysteria2", "hysteria2", 20005),
	}}
	members := make([]subscriptionPlanMember, 0, len(state.Inbounds))
	for _, inbound := range state.Inbounds {
		members = append(members, subscriptionPlanMember{NodeID: "node", InboundID: inbound.ID, ClientID: "user"})
	}
	store := subscriptionPlanStore{Plans: []subscriptionPlan{{
		subscriptionPlanInput: subscriptionPlanInput{
			Name: "all-protocols", Enabled: true, SpeedLimitUp: 20, SpeedLimitDown: 30,
			SpeedLimitMode: "per-conn", ResetPeriod: "never", Members: members,
		},
		ID: "plan", Token: "abcdefghijklmnop",
	}}}
	if err := applySubscriptionPolicy("node", &state, store, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, inbound := range state.Inbounds {
		policy, ok := state.SubscriptionPolicy[inbound.ID]
		if !ok || policy.RateLimit == nil || policy.SpeedLimit != 30 {
			t.Fatalf("missing policy for %s: %+v", inbound.ID, policy)
		}
		if inbound.Type == "hysteria2" {
			if policy.RateLimit.Engine != "hysteria2-native" || policy.Bandwidth == nil ||
				inbound.Hysteria.Up != "20 Mbps" || inbound.Hysteria.Down != "30 Mbps" ||
				!inbound.Hysteria.IgnoreClientBandwidth {
				t.Fatalf("Hysteria2 native policy mismatch: policy=%+v inbound=%+v", policy, inbound)
			}
			continue
		}
		if policy.RateLimit.Engine != "userspace-relay" || policy.RateLimit.UpMbps != 20 ||
			policy.RateLimit.DownMbps != 30 || policy.RateLimit.Mode != "per-conn" || policy.Bandwidth != nil {
			t.Fatalf("userspace relay policy mismatch for %s: %+v", inbound.ID, policy)
		}
	}
	rewritten, specs, err := rewriteInboundsForCore(state.Inbounds, state.SubscriptionPolicy)
	if err != nil {
		t.Fatal(err)
	}
	if len(specs) != 4 {
		t.Fatalf("relay specs = %d, want 4: %+v", len(specs), specs)
	}
	specByID := map[string]relaySpec{}
	for _, spec := range specs {
		specByID[spec.InboundID] = spec
	}
	for index, original := range state.Inbounds {
		item := rewritten[index]
		if original.Type == "hysteria2" {
			if item.Listen != original.Listen || item.Port != original.Port {
				t.Fatalf("native Hysteria2 listener rewritten: %+v", item)
			}
			continue
		}
		if item.Listen != "127.0.0.1" || item.Port == original.Port || item.Port <= 0 {
			t.Fatalf("inbound %s was not rewritten to loopback: %+v", original.ID, item)
		}
		if original.Listen != "0.0.0.0" || original.Port < 20001 || original.Port > 20005 {
			t.Fatalf("source inbound mutated: %+v", original)
		}
	}
	if !specByID["tuic"].UDP || specByID["tuic"].TCP ||
		!specByID["vless"].TCP || specByID["vless"].UDP ||
		!specByID["mieru"].TCP || !specByID["trojan"].TCP {
		t.Fatalf("transport mapping mismatch: %+v", specByID)
	}

	clearSubscriptionPolicy(&state)
	if state.SubscriptionPolicy != nil {
		t.Fatalf("subscription policy not cleared: %+v", state.SubscriptionPolicy)
	}
	for _, inbound := range state.Inbounds {
		if inbound.Listen != "0.0.0.0" || inbound.Port < 20001 || inbound.Port > 20005 {
			t.Fatalf("inbound listener not restored: %+v", inbound)
		}
		if inbound.Type == "hysteria2" &&
			(inbound.Hysteria.Up != "80 Mbps" || inbound.Hysteria.IgnoreClientBandwidth) {
			t.Fatalf("Hysteria2 bandwidth not restored: %+v", inbound.Hysteria)
		}
	}
}

func TestApplySubscriptionPolicyLegacyFallbackAndMultiUserBoundary(t *testing.T) {
	legacy := singleUserPolicyInbound("vless", "vless", 21000)
	state := State{Inbounds: []Inbound{legacy}}
	store := subscriptionPlanStore{Plans: []subscriptionPlan{{
		subscriptionPlanInput: subscriptionPlanInput{
			Name: "legacy", Enabled: true, SpeedLimit: 12, ResetPeriod: "never",
			Members: []subscriptionPlanMember{{NodeID: "node", InboundID: "vless", ClientID: "user"}},
		},
		ID: "legacy-plan", Token: "abcdefghijklmnop",
	}}}
	if err := applySubscriptionPolicy("node", &state, store, time.Now()); err != nil {
		t.Fatal(err)
	}
	rate := state.SubscriptionPolicy["vless"].RateLimit
	if rate == nil || rate.UpMbps != 12 || rate.DownMbps != 12 || rate.Mode != "total" || rate.Engine != "userspace-relay" {
		t.Fatalf("legacy SpeedLimit fallback failed: %+v", rate)
	}

	shared := singleUserPolicyInbound("shared", "vless", 21001)
	shared.Clients = append(shared.Clients, Client{
		ID: "other", Name: "other", Username: "other", Password: "other-password",
		UUID: "22222222-2222-4222-8222-222222222222", Enabled: true,
	})
	sharedState := State{Inbounds: []Inbound{shared}}
	sharedStore := subscriptionPlanStore{Plans: []subscriptionPlan{{
		subscriptionPlanInput: subscriptionPlanInput{
			Name: "shared", Enabled: true, SpeedLimitUp: 10, ResetPeriod: "never",
			Members: []subscriptionPlanMember{{NodeID: "node", InboundID: "shared", ClientID: "user"}},
		},
		ID: "shared-plan", Token: "qrstuvwxyzabcdef",
	}}}
	err := applySubscriptionPolicy("node", &sharedState, sharedStore, time.Now())
	if err == nil || !strings.Contains(err.Error(), "多用户共享入站请先使用一键独立端口隔离后再限速") {
		t.Fatalf("multi-user speed limit boundary not enforced: %v", err)
	}
	if supportsPlanSpeedLimit(shared) {
		t.Fatal("multi-user inbound reported speed limit support")
	}
}

func TestTokenBucketAllowAndWait(t *testing.T) {
	bucket := newTokenBucket(100000)
	if bucket == nil {
		t.Fatal("bucket is nil")
	}
	if !bucket.Allow(int(relayTokenBurstFloor)) || bucket.Allow(1) {
		t.Fatal("burst tokens not enforced")
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := bucket.Wait(ctx, 1000); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	if elapsed < 8*time.Millisecond || elapsed > 500*time.Millisecond {
		t.Fatalf("token wait elapsed %v, want about 10ms", elapsed)
	}
}

func TestCheckInboundBindLockedRecognizesRelayOwner(t *testing.T) {
	publicPort := freeTCPRelayTestPort(t)
	manager := newRateLimitRelayManager()
	if err := manager.Apply([]relaySpec{{
		InboundID: "owned", Listen: "127.0.0.1", Port: publicPort, BackendPort: freeTCPRelayTestPort(t),
		TCP: true, DownMbps: 1, Mode: "total",
	}}); err != nil {
		t.Fatal(err)
	}
	defer manager.StopAll()
	m := &CoreManager{dataDir: t.TempDir(), relays: manager}
	owned := Inbound{
		ID: "owned", Name: "owned", Type: "vless", Listen: "127.0.0.1", Port: publicPort, Enabled: true,
		Clients: []Client{{ID: "user", Enabled: true}},
	}
	if err := m.checkInboundBindLocked(owned); err != nil {
		t.Fatalf("relay-owned inbound reported as conflicting: %v", err)
	}
	other := owned
	other.ID = "other"
	other.Name = "other"
	if err := m.checkInboundBindLocked(other); err == nil {
		t.Fatal("another inbound was allowed to claim a relay-owned public port")
	}
}

func TestNodeRuntimeRecoverAndStopCoreCleanRelays(t *testing.T) {
	publicPort := freeTCPRelayTestPort(t)
	manager := newRateLimitRelayManager()
	if err := manager.Apply([]relaySpec{{
		InboundID: "owned", Listen: "127.0.0.1", Port: publicPort, BackendPort: freeTCPRelayTestPort(t),
		TCP: true, DownMbps: 1, Mode: "total",
	}}); err != nil {
		t.Fatal(err)
	}
	n := &nodeRuntime{manager: &CoreManager{dataDir: t.TempDir()}, relays: manager}
	if err := n.recover(); err != nil {
		t.Fatal(err)
	}
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(publicPort))
	listener, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatalf("recover left relay port occupied: %v", err)
	}
	_ = listener.Close()

	if err = manager.Apply([]relaySpec{{
		InboundID: "owned", Listen: "127.0.0.1", Port: publicPort, BackendPort: freeTCPRelayTestPort(t),
		TCP: true, DownMbps: 1, Mode: "total",
	}}); err != nil {
		t.Fatal(err)
	}
	n.manager.relays = manager
	if err = n.manager.stopCore(); err != nil {
		t.Fatal(err)
	}
	listener, err = net.Listen("tcp", address)
	if err != nil {
		t.Fatalf("stopCore left relay port occupied: %v", err)
	}
	_ = listener.Close()
}
