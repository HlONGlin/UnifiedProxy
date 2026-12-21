package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/hlonglin/unifiedproxy/internal/agent"
	"github.com/hlonglin/unifiedproxy/internal/control"
	"github.com/hlonglin/unifiedproxy/internal/fleet"
	installers "github.com/hlonglin/unifiedproxy/scripts"
)

type fleetConsole struct {
	store   *control.Store
	server  *control.Server
	dataDir string
	mu      sync.Mutex
	editors map[string]*App
}

func (a *App) withFleetTransport(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fleet/v1/install.sh" {
			if a.fleet == nil {
				http.NotFound(w, r)
				return
			}
			if r.Method != "GET" && r.Method != "HEAD" {
				w.Header().Set("Allow", "GET, HEAD")
				http.Error(w, "GET required", http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			if r.Method == "GET" {
				_, _ = io.WriteString(w, installers.NodeInstaller)
			}
			return
		}
		if r.URL.Path == "/fleet/v1/health" && r.Method == "GET" {
			host, _, _ := net.SplitHostPort(r.RemoteAddr)
			ip := net.ParseIP(host)
			if ip == nil || !ip.IsLoopback() {
				http.NotFound(w, r)
				return
			}
			if a.nodeRuntime != nil {
				a.nodeRuntime.mu.Lock()
				sidecarError := a.nodeRuntime.sidecarError
				a.nodeRuntime.mu.Unlock()
				a.manager.mu.Lock()
				running := a.manager.runningLocked()
				a.manager.mu.Unlock()
				stopped, stateErr := a.manager.coreStopped()
				if stateErr != nil || (!running && !stopped) || sidecarError != "" {
					http.Error(w, "runtime unhealthy", http.StatusServiceUnavailable)
					return
				}
			}
			path, err := os.Executable()
			digest := ""
			if err == nil {
				digest, err = executableDigest(path)
			}
			if err != nil {
				http.Error(w, "unhealthy", 503)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"version": appVersion, "sha256": digest})
			return
		}
		if strings.HasPrefix(r.URL.Path, "/fleet/v1/") {
			if a.fleet == nil {
				http.NotFound(w, r)
				return
			}
			a.fleet.server.ServeHTTP(w, r)
			return
		}
		if (a.fleet != nil || a.nodeRuntime != nil) && strings.HasPrefix(r.URL.Path, "/_UnifiedProxy/peer/") {
			http.Error(w, "P2P is disabled in fleet mode", http.StatusGone)
			return
		}
		next.ServeHTTP(w, r)
	})
}

const managedNodeReadOnly = "managed node is read-only"

func (a *App) managedAgentAttached() bool {
	_, attached := os.Stat(filepath.Join(a.manager.dataDir, "agent.json"))
	return attached == nil
}

func (a *App) withFleetPanel(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.nodeRuntime != nil && strings.HasPrefix(r.URL.Path, "/api/") && !strings.HasPrefix(r.URL.Path, "/api/fleet") && r.URL.Path != "/api/config-draft" &&
			r.Method != http.MethodGet && r.Method != http.MethodHead && !strings.HasPrefix(r.URL.Path, "/api/auth/") && a.managedAgentAttached() {
			a.nodeRuntime.mu.Lock()
			defer a.nodeRuntime.mu.Unlock()
			if !a.localUnmanagedMutation(r) {
				writeJSON(w, http.StatusConflict, apiResponse{Message: managedNodeReadOnly})
				return
			}
		}
		if a.fleet != nil && strings.HasPrefix(r.URL.Path, "/api/") && !strings.HasPrefix(r.URL.Path, "/api/fleet") {
			if r.URL.Path == "/api/multi-control" || strings.HasPrefix(r.URL.Path, "/api/multi-control/") || r.URL.Path == "/api/inbound-sync" {
				writeJSON(w, 410, apiResponse{Message: "P2P synchronization is replaced by fleet management"})
				return
			}
			if id := r.Header.Get("X-Fleet-Node"); id != "" {
				if a.remoteRoute(r.URL.Path) {
					a.auth(func(w http.ResponseWriter, r *http.Request) { a.handleRemotePanel(w, r, id) })(w, r)
					return
				}
			}
			if r.Method != "GET" && (r.URL.Path == "/api/inbounds" || r.URL.Path == "/api/clients" || r.URL.Path == "/api/config-draft" || strings.HasPrefix(r.URL.Path, "/api/core/") || r.URL.Path == "/api/geofiles/update") {
				writeJSON(w, 409, apiResponse{Message: "select a fleet node before changing runtime objects"})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (a *App) remoteRoute(path string) bool {
	switch path {
	case "/api/config-draft":
		return true
	case "/api/state", "/api/config", "/api/logs/download", "/api/subscriptions/token", "/api/inbounds", "/api/inbounds/import", "/api/clients", "/api/raw-config", "/api/config/download", "/api/traffic/reset", "/api/mihomo/settings", "/api/mihomo/outbound/parse", "/api/mihomo/warp", "/api/mihomo/vpngate", "/api/core/test", "/api/core/install", "/api/geofiles/update", "/api/core/logs", "/api/import/xray":
		return true
	case "/api/tools/wireguard-keypair":
		return true
	case "/api/inbounds/wireguard-conf":
		return true
	case "/api/tools/uuid", "/api/tools/inbound-port", "/api/tools/inbound-yaml", "/api/tools/subscription-path", "/api/tools/reality-keypair", "/api/tools/vless-encryption", "/api/tools/ech-keypair":
		return true
	case "/api/core/start", "/api/core/stop", "/api/core/restart", "/api/core/connections":
		return true
	case "/api/mihomo/outbound/delay":
		return true
	}
	return strings.HasPrefix(path, "/api/mihomo/vpngate/") || strings.HasPrefix(path, "/api/mihomo/warp/") || strings.HasPrefix(path, "/api/server/cpuHistory/") || strings.HasPrefix(path, "/api/node-tasks/")
}

func (f *fleetConsole) editor(id string) (*App, error) {
	if !fleet.SafeName(id) {
		return nil, errors.New("invalid node ID")
	}
	n := f.store.Node(id)
	if n == nil || n.Revoked {
		return nil, errors.New("unknown or revoked node")
	}
	if app := f.editors[id]; app != nil {
		return app, nil
	}
	dir := filepath.Join(f.dataDir, "fleet-nodes", id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	m := &CoreManager{remote: true, dataDir: dir, panelStarted: time.Now(), connectionStats: map[string]connectionSample{}, enforcedClients: map[string]bool{}}
	_, draftErr := os.Stat(filepath.Join(dir, "state.json"))
	if draftErr != nil && !errors.Is(draftErr, os.ErrNotExist) {
		return nil, draftErr
	}
	if err := m.load(); err != nil {
		return nil, err
	}
	if errors.Is(draftErr, os.ErrNotExist) && n.Desired != nil {
		if err := json.Unmarshal(n.Desired.Model, &m.state); err != nil {
			return nil, err
		}
		clearSubscriptionPolicy(&m.state)
		for i := range m.state.Inbounds {
			in := &m.state.Inbounds[i]
			for _, c := range n.Desired.Certificates {
				if in.Certificate == "__FLEET_CERT_DIR__/"+c.Name+".crt" {
					in.Certificate = c.Certificate
					in.PrivateKey = c.PrivateKey
					in.CertificateMode = "content"
				}
			}
		}
		if err := m.saveLocked(); err != nil {
			return nil, err
		}
	}
	app := &App{manager: m, role: "editor"}
	f.editors[id] = app
	return app, nil
}

func (f *fleetConsole) publish(id string, app *App, sidecars []fleet.Sidecar) (*fleet.DesiredState, error) {
	m := app.manager
	m.mu.Lock()
	state := copyState(m.state)
	m.mu.Unlock()
	desired, err := f.prepareDesired(id, state, sidecars)
	if err != nil {
		return nil, err
	}
	return f.store.SetDesired(id, desired)
}

func (f *fleetConsole) prepareDesired(id string, state State, sidecars []fleet.Sidecar) (fleet.DesiredState, error) {
	state = copyState(state)
	var desired fleet.DesiredState
	state.Settings.Username = ""
	state.Settings.Password = ""
	state.Settings.CorePath = ""
	state.Settings.PanelCertFile = ""
	state.Settings.PanelKeyFile = ""
	// Policy digests exclude timestamps and node-owned runtime counters.
	state.UpdatedAt = ""
	state.Traffic = TrafficTotals{}
	state.OutboundTraffic = nil
	state.SubscriptionTokens = nil
	state.LegacyMigrations = nil
	for i := range state.Inbounds {
		in := &state.Inbounds[i]
		in.Traffic = TrafficStats{}
		in.LastTrafficReset = ""
		in.SyncOrigin = nil
		for j := range in.Clients {
			c := &in.Clients[j]
			c.Traffic = TrafficStats{}
			c.LastOnline = ""
			c.FirstOnline = ""
			c.LastTrafficReset = ""
			c.RenewCount = 0
		}
	}
	certificates := []fleet.Certificate{}
	for i := range state.Inbounds {
		in := &state.Inbounds[i]
		if !inboundLoadsCertificate(*in) || in.Certificate == "" || in.PrivateKey == "" {
			continue
		}
		if _, local, err := nodeCertificateReferenceName(*in); err != nil {
			return desired, fmt.Errorf("invalid node-local certificate for %s: %w", in.Name, err)
		} else if local {
			in.CertificateMode = "file"
			continue
		}
		cert, key := []byte(in.Certificate), []byte(in.PrivateKey)
		if !strings.Contains(in.Certificate, "-----BEGIN") {
			var err error
			cert, err = os.ReadFile(in.Certificate)
			if err != nil {
				return desired, fmt.Errorf("read certificate for %s: %w", in.Name, err)
			}
		}
		if !strings.Contains(in.PrivateKey, "-----BEGIN") {
			var err error
			key, err = os.ReadFile(in.PrivateKey)
			if err != nil {
				return desired, fmt.Errorf("read private key for %s: %w", in.Name, err)
			}
		}
		name := "inbound-" + in.ID
		if !fleet.SafeName(name) {
			return desired, errors.New("invalid inbound ID for certificate")
		}
		certificates = append(certificates, fleet.Certificate{Name: name, Certificate: string(cert), PrivateKey: string(key)})
		in.Certificate = "__FLEET_CERT_DIR__/" + name + ".crt"
		in.PrivateKey = "__FLEET_CERT_DIR__/" + name + ".key"
		in.CertificateMode = "file"
	}
	if sidecars == nil {
		if n := f.store.Node(id); n != nil && n.Desired != nil {
			sidecars = n.Desired.Sidecars
		}
	}
	plans, err := loadSubscriptionPlans(f.dataDir)
	if err != nil {
		return desired, err
	}
	clearSubscriptionPolicy(&state)
	if err := applySubscriptionPolicy(id, &state, plans, time.Now()); err != nil {
		return desired, err
	}
	return prepareFleetState(state, certificates, sidecars)
}

type captureResponse struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func (c *captureResponse) Header() http.Header { return c.header }
func (c *captureResponse) WriteHeader(code int) {
	if c.code == 0 {
		c.code = code
	}
}
func (c *captureResponse) Write(b []byte) (int, error) {
	if c.code == 0 {
		c.code = 200
	}
	return c.body.Write(b)
}

func (a *App) handleRemotePanel(w http.ResponseWriter, r *http.Request, id string) {
	f := a.fleet
	if strings.HasPrefix(r.URL.Path, "/api/node-tasks/") {
		a.handleRemoteNodeTask(w, r, id)
		return
	}
	if r.URL.Path == "/api/state" {
		if r.Method != http.MethodGet {
			writeJSON(w, 405, apiResponse{})
			return
		}
		f.mu.Lock()
		editor, err := f.editor(id)
		f.mu.Unlock()
		if err != nil {
			writeJSON(w, 404, apiResponse{Message: err.Error()})
			return
		}
		m := editor.manager
		m.mu.Lock()
		state := copyState(m.state)
		draftRevision := configDraftRevision(state)
		m.mu.Unlock()
		state.Settings = state.Settings.maskSecrets()
		a.fleetSubscriptionView(&state)
		state.LegacyMigrations = nil
		state.WARP = nil
		basics := effectiveMihomoBasics(state)
		state.MihomoBasics = &basics
		state.Traffic = TrafficTotals{}
		n := f.store.Node(id)
		if n == nil || n.Revoked {
			writeJSON(w, 404, apiResponse{Message: "unknown or revoked node"})
			return
		}
		for i := range state.Inbounds {
			in := &state.Inbounds[i]
			if u, ok := n.Status.Traffic[in.ID]; ok {
				in.Traffic = fleetUsageStats(u)
			}
			state.Traffic.Up += in.Traffic.Up
			state.Traffic.Down += in.Traffic.Down
			state.Traffic.AllTimeUp += in.Traffic.AllTimeUp
			state.Traffic.AllTimeDown += in.Traffic.AllTimeDown
			state.Traffic.LegacyCombined += in.Traffic.LegacyCombined
			state.Traffic.AllTimeLegacyCombined += in.Traffic.AllTimeLegacyCombined
			for j := range in.Clients {
				c := &in.Clients[j]
				if u, ok := n.Status.Traffic[in.ID+":"+c.ID]; ok {
					c.Traffic = fleetUsageStats(u)
					c.LastOnline = u.LastOnline
				}
			}
		}
		var details map[string]any
		_ = json.Unmarshal(n.Status.Details, &details)
		if details == nil {
			details = map[string]any{}
		}
		if totals, ok := details["totals"]; ok {
			b, _ := json.Marshal(totals)
			_ = json.Unmarshal(b, &state.Traffic)
		}
		if traffic, ok := details["outboundTraffic"]; ok {
			b, _ := json.Marshal(traffic)
			_ = json.Unmarshal(b, &state.OutboundTraffic)
		}
		details["state"] = state
		details["running"] = n.Status.Running
		details["version"] = n.Status.Version
		details["fleetNode"] = n.ID
		details["lastSeen"] = n.LastSeen
		details["nodeName"] = n.Name
		details["nodeAddress"] = n.EffectiveAddress()
		details["online"] = n.Online(time.Now())
		details["draftRevision"] = draftRevision
		writeJSON(w, 200, apiResponse{OK: true, Data: details})
		return
	}
	if a.remoteSnapshotResponse(w, r, id) {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	editor, err := f.editor(id)
	if err != nil {
		writeJSON(w, 404, apiResponse{Message: err.Error()})
		return
	}
	if r.URL.Path == "/api/config-draft" {
		a.handleRemoteConfigDraft(w, r, id, editor.manager)
		return
	}
	if r.URL.Path == "/api/core/install" || r.URL.Path == "/api/geofiles/update" || r.URL.Path == "/api/core/test" || r.URL.Path == "/api/core/start" || r.URL.Path == "/api/core/stop" || r.URL.Path == "/api/core/restart" || r.URL.Path == "/api/core/connections" || r.URL.Path == "/api/traffic/reset" || r.URL.Path == "/api/mihomo/vpngate/install" || r.URL.Path == "/api/mihomo/vpngate/reconnect" {
		if r.Method != "POST" && !(r.URL.Path == "/api/core/connections" && r.Method == "DELETE") {
			writeJSON(w, 405, apiResponse{})
			return
		}
		kind := "collect-status"
		payload := json.RawMessage(`{}`)
		if r.URL.Path == "/api/core/install" {
			kind = "kernel-switch"
			var p struct {
				Tag string `json:"tag"`
			}
			if err := decodeJSON(r, &p); err != nil {
				writeJSON(w, 400, apiResponse{Message: err.Error()})
				return
			}
			payload, _ = json.Marshal(map[string]string{"version": p.Tag})
		}
		if r.URL.Path == "/api/geofiles/update" {
			kind = "geo-update"
		}
		if strings.HasPrefix(r.URL.Path, "/api/core/") && r.URL.Path != "/api/core/install" {
			kind = "core-control"
			action := strings.TrimPrefix(r.URL.Path, "/api/core/")
			if action == "test" {
				action = "validate"
			}
			if action == "connections" {
				action = "close-connections"
			}
			payload, _ = json.Marshal(map[string]string{"action": action, "id": r.URL.Query().Get("id")})
		}
		if r.URL.Path == "/api/traffic/reset" || r.URL.Path == "/api/mihomo/vpngate/reconnect" {
			data, readErr := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			if readErr != nil || !json.Valid(data) {
				writeJSON(w, 400, apiResponse{Message: "invalid task payload"})
				return
			}
			payload = data
			kind = "traffic-reset"
			if strings.Contains(r.URL.Path, "vpngate") {
				kind = "vpngate-reconnect"
			}
		}
		if r.URL.Path == "/api/mihomo/vpngate/install" {
			kind = "vpngate-install"
		}
		task, err := f.store.Enqueue(id, kind, fleet.ID(), payload, 10*time.Minute)
		if err != nil {
			writeJSON(w, 400, apiResponse{Message: err.Error()})
			return
		}
		writeJSON(w, 202, apiResponse{OK: true, Data: task})
		return
	}
	if a.remoteTaskResponse(w, r, id, editor) {
		return
	}
	if r.URL.Path == "/api/subscriptions/token" {
		a.handleFleetNodeSubscriptionToken(w, r, editor)
		return
	}
	handlers := map[string]http.HandlerFunc{
		"/api/config":              editor.handleConfig,
		"/api/subscriptions/token": editor.handleSubscriptionToken,
		"/api/inbounds":            editor.handleInbounds, "/api/inbounds/import": editor.handleInboundImport,
		"/api/clients": editor.handleClients, "/api/raw-config": editor.handleRawConfig,
		"/api/config/download": editor.handleConfigDownload, "/api/traffic/reset": editor.handleTrafficReset,
		"/api/mihomo/settings": editor.handleMihomoSettings, "/api/mihomo/outbound/parse": editor.handleMihomoOutboundYAML,
		"/api/core/logs": editor.handleCoreLogs, "/api/import/xray": editor.handleXrayImport,
		"/api/tools/uuid": editor.handleNewUUID, "/api/tools/inbound-port": editor.handleAvailableInboundPort,
		"/api/tools/inbound-yaml":      editor.handleInboundImport,
		"/api/tools/subscription-path": editor.handleNewSubscriptionPath,
		"/api/tools/wireguard-keypair": editor.handleWireGuardKeyPair,
		"/api/inbounds/wireguard-conf": func(w http.ResponseWriter, r *http.Request) {
			node := f.store.Node(id)
			if node == nil {
				http.NotFound(w, r)
				return
			}
			editor.writeWireGuardConf(w, r, node.EffectiveAddress())
		},
		"/api/tools/reality-keypair": editor.handleRealityKeyPair, "/api/tools/vless-encryption": editor.handleVLESSEncryption,
		"/api/tools/ech-keypair": editor.handleECHKeyPair,
	}
	if strings.HasPrefix(r.URL.Path, "/api/mihomo/warp") {
		handlers[r.URL.Path] = editor.handleWarp
	}
	if strings.HasPrefix(r.URL.Path, "/api/mihomo/vpngate") {
		if r.Method == "GET" {
			n := f.store.Node(id)
			var details map[string]json.RawMessage
			_ = json.Unmarshal(n.Status.Details, &details)
			if view := details["vpngate"]; view != nil {
				writeJSON(w, 200, apiResponse{OK: true, Data: view})
				return
			}
		}
		handlers[r.URL.Path] = editor.handleVPNGate
	}
	handler := handlers[r.URL.Path]
	if handler == nil {
		http.NotFound(w, r)
		return
	}
	captured := &captureResponse{header: make(http.Header)}
	handler(captured, r)
	if captured.code < 300 && r.Method != "GET" && r.Method != "HEAD" && !strings.HasPrefix(r.URL.Path, "/api/tools/") {
		desired, publishErr := f.publish(id, editor, nil)
		if publishErr != nil {
			writeJSON(w, 400, apiResponse{Message: "draft saved but publish failed: " + publishErr.Error()})
			return
		}
		if err = a.refreshFleetSubscriptions(); err != nil {
			writeJSON(w, 500, apiResponse{Message: err.Error()})
			return
		}
		if r.URL.Path == "/api/inbounds" || r.URL.Path == "/api/clients" {
			writeJSON(w, 200, apiResponse{OK: true, Data: map[string]any{"fleetTask": f.policyTask(id, desired)}})
			return
		}
	}
	for key, values := range captured.header {
		for _, v := range values {
			w.Header().Add(key, v)
		}
	}
	if captured.code == 0 {
		captured.code = 200
	}
	w.WriteHeader(captured.code)
	_, _ = w.Write(captured.body.Bytes())
}

func (a *App) handleFleet(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if a.fleet == nil {
		a.handleNodeFleet(w, r)
		return
	}
	f := a.fleet
	path := strings.TrimPrefix(r.URL.Path, "/api/fleet")
	path = strings.Trim(path, "/")
	respond := func(data any, err error) {
		if err != nil {
			writeJSON(w, 400, apiResponse{Message: err.Error()})
		} else {
			writeJSON(w, 200, apiResponse{OK: true, Data: data})
		}
	}
	if path == "certificates" || strings.HasPrefix(path, "certificates/") {
		a.handleFleetCertificates(w, r, strings.TrimPrefix(strings.TrimPrefix(path, "certificates"), "/"))
		return
	}
	switch path {
	case "update":
		a.handleFleetUpdate(w, r)
	case "update/check":
		a.handleFleetRelease(w, r)
	case "":
		if r.Method != "GET" {
			writeJSON(w, 405, apiResponse{Message: "GET required"})
			return
		}
		full := r.URL.Query().Get("full") == "1"
		var nodes []*control.Node
		var tasks []*fleet.Task
		if full {
			nodes = f.store.Nodes()
			tasks = f.store.Tasks()
		} else {
			nodes = f.store.NodeSummaries()
			tasks = f.store.RecentTasks(50, true)
		}
		now := time.Now()
		views := make([]map[string]any, 0, len(nodes))
		for _, n := range nodes {
			var desiredRev uint64
			if n.Desired != nil {
				desiredRev = n.Desired.Revision
			}
			views = append(views, map[string]any{
				"id":                n.ID,
				"name":              n.Name,
				"address":           n.EffectiveAddress(),
				"configuredAddress": n.Address,
				"seenIP":            n.SeenIP,
				"addressSource":     n.AddressSource(),
				"revoked":           n.Revoked,
				"online":            n.Online(now),
				"lastSeen":          n.LastSeen,
				"latencyMs":         n.LatencyMS,
				"status":            n.Status,
				"needsUpgrade":      n.NeedsUpgrade,
				"desiredRevision":   desiredRev,
			})
		}
		respond(map[string]any{"role": "control", "publicKey": f.store.Identity.Public(), "fingerprint": fleet.Fingerprint(f.store.Identity.Public()), "nodes": views, "tasks": tasks}, nil)
	case "tokens":
		if r.Method != "POST" {
			writeJSON(w, 405, apiResponse{})
			return
		}
		var p struct {
			Name   string `json:"name"`
			NodeID string `json:"nodeId"`
		}
		if err := decodeJSON(r, &p); err != nil {
			respond(nil, err)
			return
		}
		token, err := f.store.IssueToken(p.Name, p.NodeID)
		respond(map[string]any{"token": token, "expiresIn": 900, "controlKey": f.store.Identity.Public(), "installerVersion": appVersion}, err)
	case "tokens/revoke":
		if r.Method != "POST" {
			writeJSON(w, 405, apiResponse{})
			return
		}
		var p struct {
			Token string `json:"token"`
		}
		if err := decodeJSON(r, &p); err != nil {
			respond(nil, err)
			return
		}
		respond(nil, f.store.RevokeToken(p.Token))
	case "nodes":
		if r.Method == http.MethodGet {
			nodes := f.store.NodeSummaries()
			now := time.Now()
			list := make([]map[string]any, 0, len(nodes))
			for _, n := range nodes {
				list = append(list, map[string]any{
					"id":           n.ID,
					"name":         n.Name,
					"address":      n.EffectiveAddress(),
					"revoked":      n.Revoked,
					"online":       n.Online(now),
					"latencyMs":    n.LatencyMS,
					"needsUpgrade": n.NeedsUpgrade,
				})
			}
			respond(map[string]any{"nodes": list}, nil)
			return
		}
		if r.Method == http.MethodDelete {
			var p struct {
				Nodes []string `json:"nodes"`
			}
			if err := decodeJSON(r, &p); err != nil {
				respond(nil, err)
				return
			}
			if err := a.deleteFleetNodeRecords(p.Nodes); err != nil {
				respond(nil, err)
				return
			}
			respond(map[string]any{"deleted": p.Nodes}, nil)
			return
		}
		if r.Method != "POST" {
			writeJSON(w, 405, apiResponse{})
			return
		}
		var p struct {
			Name    string `json:"name"`
			Address string `json:"address"`
		}
		if err := decodeJSON(r, &p); err != nil {
			respond(nil, err)
			return
		}
		n, err := f.store.AddNode(p.Name, p.Address)
		respond(n, err)
	case "tasks":
		if r.Method == "GET" {
			respond(f.store.Tasks(), nil)
			return
		}
		if r.Method != "POST" {
			writeJSON(w, 405, apiResponse{})
			return
		}
		var p struct {
			NodeID  string          `json:"nodeId"`
			Kind    string          `json:"kind"`
			Key     string          `json:"idempotencyKey"`
			Payload json.RawMessage `json:"payload"`
			TTL     int             `json:"ttlSeconds"`
		}
		if err := decodeJSON(r, &p); err != nil {
			respond(nil, err)
			return
		}
		if p.Key == "" {
			p.Key = fleet.ID()
		}
		if p.TTL == 0 {
			p.TTL = 600
		}
		task, err := f.store.Enqueue(p.NodeID, p.Kind, p.Key, p.Payload, time.Duration(p.TTL)*time.Second)
		respond(task, err)
	case "batch":
		a.handleFleetBatch(w, r)
	case "import/merit":
		a.handleMeritImport(w, r)
	case "plans":
		a.handleSubscriptionPlans(w, r)
	case "subscriptions":
		if r.Method != "GET" {
			writeJSON(w, 405, apiResponse{})
			return
		}
		if err := a.refreshFleetSubscriptions(); err != nil {
			respond(nil, err)
			return
		}
		a.manager.mu.Lock()
		tokens := map[string]string{}
		for user, t := range a.manager.state.SubscriptionTokens {
			tokens[user] = t
		}
		a.manager.mu.Unlock()
		respond(tokens, nil)
	default:
		parts := strings.Split(path, "/")
		if len(parts) >= 2 && parts[0] == "plans" {
			switch {
			case len(parts) == 2 && parts[1] == "settings":
				a.handleSubscriptionPlanSettings(w, r)
			case len(parts) == 2 && parts[1] == "isolate-member":
				a.handleSubscriptionPlanIsolateMember(w, r)
			case len(parts) == 2:
				a.handleSubscriptionPlan(w, r, parts[1], "")
			case len(parts) == 3:
				a.handleSubscriptionPlan(w, r, parts[1], parts[2])
			default:
				http.NotFound(w, r)
			}
			return
		}
		if len(parts) < 2 || parts[0] != "nodes" {
			http.NotFound(w, r)
			return
		}
		id := parts[1]
		if len(parts) == 4 && parts[2] == "certificates" {
			switch parts[3] {
			case "issue":
				a.handleFleetNodeCertificateIssue(w, r, id)
			case "bind":
				a.handleFleetNodeCertificateBind(w, r, id)
			case "delete", "update":
				a.handleFleetNodeCertificateManage(w, r, id, parts[3])
			case "dns-credentials":
				a.handleFleetNodeDNSCredentials(w, r, id)
			default:
				http.NotFound(w, r)
			}
			return
		}
		if len(parts) == 2 {
			if r.Method == "GET" {
				n := f.store.Node(id)
				if n == nil {
					http.NotFound(w, r)
					return
				}
				var draft *State
				if !n.Revoked {
					f.mu.Lock()
					ed, err := f.editor(id)
					if err == nil {
						ed.manager.mu.Lock()
						state := copyState(ed.manager.state)
						ed.manager.mu.Unlock()
						state.Settings = state.Settings.maskSecrets()
						draft = &state
					}
					f.mu.Unlock()
					if err != nil {
						respond(nil, err)
						return
					}
				}
				respond(struct {
					*control.Node
					Draft *State `json:"draft,omitempty"`
				}{n, draft}, nil)
				return
			}
			if r.Method == "PUT" {
				var p struct {
					Name    string `json:"name"`
					Address string `json:"address"`
				}
				if err := decodeJSON(r, &p); err != nil {
					respond(nil, err)
					return
				}
				respond(nil, f.store.UpdateNode(id, p.Name, p.Address))
				return
			}
			if r.Method == http.MethodDelete {
				if err := a.deleteFleetNodeRecords([]string{id}); err != nil {
					respond(nil, err)
					return
				}
				respond(map[string]string{"deleted": id}, nil)
				return
			}
		}
		if len(parts) != 3 || r.Method != "POST" {
			writeJSON(w, 405, apiResponse{})
			return
		}
		switch parts[2] {
		case "sidecar":
			var input fleetSidecarInput
			if err := decodeJSON(r, &input); err != nil {
				respond(nil, err)
				return
			}
			f.mu.Lock()
			state, err := f.createSidecar(id, input)
			f.mu.Unlock()
			respond(state, err)
		case "revoke":
			respond(nil, f.store.Revoke(id))
		case "restore":
			respond(nil, f.store.RestoreNode(id))
		case "publish":
			f.mu.Lock()
			editor, err := f.editor(id)
			var state *fleet.DesiredState
			if err == nil {
				state, err = f.publish(id, editor, nil)
			}
			f.mu.Unlock()
			if err == nil {
				err = a.refreshFleetSubscriptions()
			}
			respond(state, err)
		case "model":
			var state State
			if err := decodeJSON(r, &state); err != nil {
				respond(nil, err)
				return
			}
			state.SubscriptionPolicy = nil
			for _, in := range state.Inbounds {
				if err := validateInbound(in); err != nil {
					respond(nil, err)
					return
				}
			}
			f.mu.Lock()
			editor, err := f.editor(id)
			var desired *fleet.DesiredState
			if err == nil {
				editor.manager.mu.Lock()
				editor.manager.state = state
				err = editor.manager.saveLocked()
				editor.manager.mu.Unlock()
				if err == nil {
					desired, err = f.publish(id, editor, nil)
				}
			}
			f.mu.Unlock()
			if err == nil {
				err = a.refreshFleetSubscriptions()
			}
			respond(desired, err)
		case "sidecars":
			var sidecars []fleet.Sidecar
			if err := decodeJSON(r, &sidecars); err != nil {
				respond(nil, err)
				return
			}
			for _, s := range sidecars {
				if !fleet.SafeName(s.ID) || !json.Valid([]byte(s.Config)) {
					respond(nil, errors.New("invalid sidecar"))
					return
				}
			}
			f.mu.Lock()
			editor, err := f.editor(id)
			var state *fleet.DesiredState
			if err == nil {
				state, err = f.publish(id, editor, sidecars)
			}
			f.mu.Unlock()
			respond(state, err)
		default:
			http.NotFound(w, r)
		}
	}
}

func (a *App) deleteFleetNodeRecords(ids []string) error {
	f := a.fleet
	f.mu.Lock()
	if err := f.store.DeleteRevokedNodes(ids); err != nil {
		f.mu.Unlock()
		return err
	}
	for _, id := range ids {
		delete(f.editors, id)
		dir := filepath.Join(f.dataDir, "fleet-nodes", id)
		if err := os.Remove(filepath.Join(dir, "state.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("remove deleted fleet node draft %s: %v", id, err)
		}
	}
	f.mu.Unlock()
	return a.refreshFleetSubscriptions()
}

func (a *App) handleNodeFleet(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/fleet/import/merit" {
		a.handleStandaloneImport(w, r)
		return
	}
	if r.URL.Path == "/api/fleet/sidecars" {
		a.handleStandaloneSidecars(w, r)
		return
	}
	if strings.TrimRight(r.URL.Path, "/") == "/api/fleet" && r.Method == "GET" {
		data := map[string]any{"role": "node", "managed": a.nodeRuntime != nil}
		if a.nodeRuntime != nil {
			data["status"] = a.nodeRuntime.Snapshot()
		}
		writeJSON(w, 200, apiResponse{OK: true, Data: data})
		return
	}
	if r.URL.Path == "/api/fleet/join" && r.Method == "POST" {
		var p struct {
			URL   string `json:"url"`
			Key   string `json:"key"`
			Token string `json:"token"`
			Name  string `json:"name"`
		}
		if err := decodeJSON(r, &p); err != nil {
			writeJSON(w, 400, apiResponse{Message: err.Error()})
			return
		}
		_, err := agent.Enroll(r.Context(), a.manager.dataDir, p.URL, p.Key, p.Token, p.Name)
		if err != nil {
			writeJSON(w, 400, apiResponse{Message: err.Error()})
			return
		}
		writeJSON(w, 200, apiResponse{OK: true, Message: "enrolled; restart node to activate management"})
		return
	}
	http.NotFound(w, r)
}
