package app

import (
	"os"
	"os/exec"
	"path/filepath"

	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/hlonglin/unifiedproxy/internal/agent"
	"github.com/hlonglin/unifiedproxy/internal/fleet"
	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"
	"gopkg.in/yaml.v3"
)

func wgPort(t *testing.T) int {
	c, e := net.ListenPacket("udp4", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).Port
}

func wgFixture(t *testing.T) Inbound {
	i, e := normalizeInboundForSave(Inbound{ID: "wg", Name: "VPN", Listen: "127.0.0.1", Port: wgPort(t), Enabled: true, Type: "wireguard", WireGuard: WireGuardSettings{Address6: "fd66::1/64"}, Clients: []Client{{ID: "a", Name: "alice", Enabled: true}, {ID: "b", Name: "bob", Enabled: true}}})
	if e != nil {
		t.Fatal(e)
	}
	return i
}

func wgTestClient(t *testing.T, i Inbound, c Client) *netstack.Net {
	tun, n, e := netstack.CreateNetTUN([]netip.Addr{netip.MustParsePrefix(c.WGAddress).Addr(), netip.MustParsePrefix(c.WGAddress6).Addr()}, nil, 1420)
	if e != nil {
		t.Fatal(e)
	}
	dev := device.NewDevice(tun, conn.NewDefaultBind(), device.NewLogger(device.LogLevelSilent, ""))
	t.Cleanup(dev.Close)
	cfg := fmt.Sprintf("private_key=%s\npublic_key=%s\nendpoint=127.0.0.1:%d\nallowed_ip=0.0.0.0/0\nallowed_ip=::/0\n", wgHex(c.WGPrivateKey), wgHex(i.WireGuard.PublicKey), i.Port)
	if e = dev.IpcSet(cfg); e != nil {
		t.Fatal(e)
	}
	if e = dev.Up(); e != nil {
		t.Fatal(e)
	}
	return n
}

func TestWireGuardTunnel(t *testing.T) {
	i := wgFixture(t)
	m := &wireguardManager{}
	t.Cleanup(m.StopAll)
	s := State{Inbounds: []Inbound{i}}
	apply := func() {
		s.Inbounds[0] = i
		if e := m.Apply(s); e != nil {
			t.Fatal(e)
		}
	}
	apply()
	core := &CoreManager{wg: m, state: s}
	if e := core.checkInboundBindLocked(i); e != nil {
		t.Fatal(e)
	}
	other := i
	other.ID = "other"
	if core.checkInboundBindLocked(other) == nil {
		t.Fatal("conflicting port accepted")
	}
	payload := bytes.Repeat([]byte("0123456789"), 30000)
	var host string
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if ip, ok := a.(*net.IPNet); ok && ip.IP.To4() != nil && !ip.IP.IsLoopback() {
			host = ip.IP.String()
			break
		}
	}
	if host == "" {
		t.Skip("netstack client rejects loopback sources")
	}
	l, e := net.Listen("tcp4", host+":0")
	if e != nil {
		t.Fatal(e)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(payload) }))
	srv.Listener.Close()
	srv.Listener = l
	srv.Start()
	defer srv.Close()
	echo, e := net.ListenPacket("udp4", host+":0")
	if e != nil {
		t.Fatal(e)
	}
	defer echo.Close()
	go func() {
		var b [2048]byte
		for {
			n, a, e := echo.ReadFrom(b[:])
			if e != nil {
				return
			}
			echo.WriteTo(b[:n], a)
		}
	}()
	a, b := wgTestClient(t, i, i.Clients[0]), wgTestClient(t, i, i.Clients[1])
	udp := func(n *netstack.Net) net.Conn {
		c, e := n.Dial("udp", echo.LocalAddr().String())
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	ping := func(c net.Conn, ok bool) {
		d := 3 * time.Second
		if !ok {
			d = 350 * time.Millisecond
		}
		c.SetDeadline(time.Now().Add(d))
		if _, e := c.Write([]byte("test")); e != nil {
			t.Fatal(e)
		}
		var buf [10]byte
		l, e := c.Read(buf[:])
		if (e == nil && string(buf[:l]) == "test") != ok {
			t.Fatalf("udp want=%v got=%q err=%v", ok, buf[:l], e)
		}
	}
	icmp, err := a.DialPingAddr(netip.Addr{}, netip.MustParseAddr("10.66.0.1"))
	if err != nil {
		t.Fatal(err)
	}
	defer icmp.Close()
	icmp.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err = icmp.Write([]byte{8, 0, 0, 0, 0, 0, 0, 1}); err != nil {
		t.Fatal(err)
	}
	var reply [64]byte
	if n, e := icmp.Read(reply[:]); e != nil || n < 8 || reply[0] != 0 {
		t.Fatalf("ICMP echo: %d %v", n, e)
	}
	x, y := udp(a), udp(b)
	ping(x, true)
	ping(y, true)
	counts := m.SnapshotTraffic()
	if len(counts) != 2 {
		t.Fatal(counts)
	}
	for _, c := range counts {
		if c.up != 4 || c.down != 4 {
			t.Fatal(c)
		}
	}
	get := func(n *netstack.Net) {
		tr := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			return n.DialContext(ctx, network, address)
		}, DisableKeepAlives: true}
		res, e := (&http.Client{Transport: tr, Timeout: 6 * time.Second}).Get(srv.URL)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		data, e := io.ReadAll(res.Body)
		if e != nil || !bytes.Equal(data, payload) {
			t.Fatalf("http %d %v", len(data), e)
		}
	}
	s.SubscriptionPolicy = map[string]subscriptionInboundPolicy{"wg": {PerClientRateLimit: map[string]subscriptionRateLimit{"a": {DownMbps: 2, Engine: "wireguard-native"}}}}
	apply()
	start := time.Now()
	get(a)
	if time.Since(start) < 800*time.Millisecond {
		t.Fatal("peer rate limit bypassed")
	}
	get(b)
	d := m.SnapshotTraffic()
	for _, c := range i.Clients {
		v := d[wgID{i.ID, c.ID}]
		if v.up == 0 || v.down < uint64(len(payload)) || v.last == 0 {
			t.Fatal(v)
		}
	}
	s.SubscriptionPolicy["wg"] = subscriptionInboundPolicy{RateLimit: &subscriptionRateLimit{DownMbps: 2, Engine: "wireguard-native"}}
	apply()
	start = time.Now()
	get(b)
	if time.Since(start) < 800*time.Millisecond {
		t.Fatal("shared rate limit bypassed")
	}
	if !core.collectWGLocked() || core.collectWGLocked() || core.state.Traffic.Down < uint64(len(payload)) || core.state.Inbounds[0].Clients[1].LastOnline == "" {
		t.Fatal("traffic drain")
	}
	i.Clients[0].Enabled = false
	apply()
	ping(x, false)
	ping(y, true)
	i.Clients[1].Total = 1
	i.Clients[1].Traffic.Up = 1
	apply()
	ping(y, false)
	old := i.Port
	i.Port = wgPort(t)
	apply()
	check := func(port int) {
		c, e := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
		if e != nil {
			t.Fatal(e)
		}
		c.Close()
	}
	check(old)
	for range 3 {
		m.StopAll()
		check(i.Port)
		apply()
	}
}

func TestWireGuardRoundTrip(t *testing.T) {
	i := wgFixture(t)
	c := i.Clients[0]
	if c.WGAddress != "10.66.0.2/32" || c.WGAddress6 != "fd66::2/128" {
		t.Fatal("allocation")
	}
	conf, e := buildWireGuardClientConfig(i, c, "::1")
	if e != nil || !strings.Contains(conf, "[::1]:") || strings.Contains(conf, i.WireGuard.PrivateKey) {
		t.Fatal("conf")
	}
	link := subscriptionShareURL(i, c, "::1")
	for _, raw := range []string{conf, link, strings.Replace(link, "wireguard://", "wg://", 1)} {
		items, _, e := convertOutboundInput(mihomoYAMLParseRequest{Link: raw})
		if e != nil || len(items) != 1 || items[0].WireGuardPrivateKey != c.WGPrivateKey || items[0].WireGuardPublicKey != i.WireGuard.PublicKey {
			t.Fatalf("import: %v", e)
		}
	}
}

func TestWireGuardPolicyAndExports(t *testing.T) {
	i := wgFixture(t)
	k, e := generateWireGuardKeyPair()
	if e != nil {
		t.Fatal(e)
	}
	i.Clients[0].WGPresharedKey = k.PresharedKey
	i.WireGuard.Reserved = []int{1, 2, 3}
	s := State{Inbounds: []Inbound{i}}
	store := subscriptionPlanStore{Plans: []subscriptionPlan{{subscriptionPlanInput: subscriptionPlanInput{Name: "alice", Enabled: true, SpeedLimitUp: 2, SpeedLimitDown: 3, SpeedLimitMode: "per-conn", Members: []subscriptionPlanMember{{"n", "wg", "a"}}}}}}
	if e := applySubscriptionPolicy("n", &s, store, time.Now()); e != nil {
		t.Fatal(e)
	}
	rates := s.SubscriptionPolicy["wg"].PerClientRateLimit
	if len(rates) != 1 || rates["a"].Engine != "wireguard-native" || rates["a"].UpMbps != 2 {
		t.Fatal(rates)
	}
	_, specs, e := newRateLimitRelayManager().prepareState(s)
	if e != nil || len(specs) > 0 {
		t.Fatal("unexpected relay", e)
	}
	cfg, e := renderStateConfig(s)
	if e != nil || !strings.Contains(string(cfg), "listeners: []") {
		t.Fatal("listeners", e)
	}
	app := &App{manager: &CoreManager{state: s}}
	r := httptest.NewRequest("GET", "https://example.org:8443/api/inbounds/wireguard-conf?inboundId=wg&clientId=a", nil)
	w := httptest.NewRecorder()
	app.handleWireGuardConf(w, r)
	var response struct{ Data map[string]string }
	if json.Unmarshal(w.Body.Bytes(), &response) != nil || w.Code != 200 || !strings.Contains(response.Data["conf"], "example.org:") || strings.Contains(w.Body.String(), i.WireGuard.PrivateKey) || strings.Contains(w.Body.String(), i.Clients[1].WGPrivateKey) {
		t.Fatal("config export")
	}
	var proxy map[string]any
	if yaml.Unmarshal([]byte(response.Data["clashYaml"]), &proxy) != nil || proxy["pre-shared-key"] != k.PresharedKey {
		t.Fatal("Clash")
	}
	snap := subscriptionSnapshot{Clients: []subscriptionClient{{Inbound: i, Client: i.Clients[0]}}}
	for _, build := range []func(subscriptionSnapshot, string) ([]byte, error){buildStashSubscription, buildEgernSubscription, buildSingboxSubscription} {
		data, e := build(snap, "example.org")
		if e != nil || !bytes.Contains(data, []byte("wireguard")) || !bytes.Contains(data, []byte(k.PresharedKey)) {
			t.Fatal("subscription", e)
		}
	}
	nodes := subscriptionLinks(snap, "example.org")
	if len(nodes) != 1 || nodes[0].Conf != response.Data["conf"] {
		t.Fatal("portal")
	}
	for _, raw := range []string{nodes[0].Conf, nodes[0].URL, response.Data["clashYaml"]} {
		items, _, err := convertOutboundInput(mihomoYAMLParseRequest{YAML: raw})
		if err != nil || len(items) != 1 || items[0].WireGuardPreSharedKey != k.PresharedKey {
			t.Fatal("reverse conversion", err)
		}
	}
	c := i.Clients[0]
	c.WGPrivateKey = ""
	if subscriptionProxy(i, c, "vpn") != nil || subscriptionShareURL(i, c, "vpn") != "" || singboxOutbound(i, c, "vpn") != nil {
		t.Fatal("public-only peer exported")
	}
}

func TestWireGuardValidation(t *testing.T) {
	for _, change := range []func(*Inbound){
		func(i *Inbound) { i.Clients[0].WGAddress = "10.66.0.255/32" },
		func(i *Inbound) { i.Clients[0].WGAddress = i.Clients[1].WGAddress },
		func(i *Inbound) { i.Clients[0].WGPrivateKey = i.WireGuard.PrivateKey },
		func(i *Inbound) { i.Clients[0].WGPrivateKey = i.Clients[1].WGPrivateKey },
		func(i *Inbound) { i.WireGuard.Reserved = []int{1, 2, 256} },
		func(i *Inbound) { i.WireGuard.MTU = 1279 },
		func(i *Inbound) { i.WireGuard.Address6 = "fd66::1/128" },
	} {
		i := wgFixture(t)
		change(&i)
		if normalizeWG(&i) == nil {
			t.Fatal("invalid WireGuard accepted")
		}
	}
	i := wgFixture(t)
	i.Clients[0].WGAddress = ""
	i.Clients[1].WGAddress = "10.66.0.2/32"
	if e := normalizeWG(&i); e != nil || i.Clients[0].WGAddress != "10.66.0.3/32" {
		t.Fatal("reserved addresses", e)
	}
	var w WireGuardSettings
	if json.Unmarshal([]byte(`{"persistentKeepalive":0}`), &w) != nil {
		t.Fatal("json")
	}
	i.WireGuard = w
	i.Clients = nil
	if e := normalizeWG(&i); e != nil || i.WireGuard.PersistentKeepalive != 0 {
		t.Fatal("explicit zero")
	}
	data, _ := json.Marshal(Inbound{Type: "trojan"})
	if bytes.Contains(data, []byte("wireguard")) {
		t.Fatal("legacy JSON changed")
	}
}

func TestWireGuardFleetRollback(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "fleetcore.exe")
	cmd := exec.Command("go", "build", "-o", bin, "./internal/app/testdata/fleetcore")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fixture: %v\n%s", err, out)
	}
	dir := t.TempDir()
	m := &CoreManager{dataDir: dir, panelStarted: time.Now(), connectionStats: map[string]connectionSample{}, enforcedClients: map[string]bool{}}
	if err := m.load(); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	m.mu.Lock()
	m.state.Settings.CorePath = bin
	m.state.Settings.APIAddress = address
	m.state.Settings.APISecret = "local-only-secret"
	m.mu.Unlock()
	if err = m.writeConfig(); err != nil {
		t.Fatal(err)
	}
	if err = m.startCore(); err != nil {
		t.Fatal(err)
	}
	defer m.stopCore()
	n := &nodeRuntime{manager: m, sidecars: &agent.Sidecars{Dir: dir}}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err = n.healthy(ctx); err != nil {
		t.Fatal(err)
	}

	i := wgFixture(t)
	desired := func(rev uint64) fleet.DesiredState {
		s := defaultState()
		s.Inbounds = []Inbound{i}
		model, e := json.Marshal(s)
		if e != nil {
			t.Fatal(e)
		}
		cfg, e := renderStateConfig(s)
		if e != nil {
			t.Fatal(e)
		}
		d := fleet.DesiredState{NodeID: "test-node", Revision: rev, Model: model, MihomoYAML: string(cfg), Metering: "agent"}
		d.Digest, _ = d.ContentDigest()
		return d
	}
	if err = n.Apply(ctx, desired(1)); err != nil {
		t.Fatal(err)
	}
	if !n.wg.OwnsBind(i.ID, i.Listen, i.Port) {
		t.Fatal("missing WireGuard listener")
	}
	counter, _ := m.wg.counters.Load(wgID{"wg", "a"})
	counter.(*wgCounter).lastOnlineUnix.Store(time.Now().Unix())
	counter.(*wgCounter).upBytes.Add(125)
	m.applyTrafficSnapshot(map[string]any{})
	status := n.Snapshot()
	if !status.Running || status.Traffic["wg:a"].Up != 125 || status.Traffic["wg"].Up != 125 {
		t.Fatal("fleet traffic")
	}
	old := i.Port
	i.Port = wgPort(t)
	if err = os.WriteFile(filepath.Join(dir, "fail-reload"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err = n.Apply(ctx, desired(2)); err == nil {
		t.Fatal("expected failed reload")
	}
	if !n.wg.OwnsBind(i.ID, i.Listen, old) || n.applied.Revision != 1 {
		t.Fatal("failed to roll back WireGuard")
	}
	if err = m.restartCore(); err != nil {
		t.Fatal(err)
	}
	if !m.wg.OwnsBind(i.ID, i.Listen, old) {
		t.Fatal("lost WireGuard on restart")
	}
}
