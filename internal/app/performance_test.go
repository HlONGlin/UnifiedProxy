package app

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hlonglin/unifiedproxy/internal/fleet"
)

func TestGzipCompressionAndSlimFleetEndpoints(t *testing.T) {
	app := newFleetTestControlApp(t)
	handler := app.routes()

	// 1. Pre-compressed embedded static asset.
	req := httptest.NewRequest(http.MethodGet, "/static/fleet-workspace.js", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("static asset status=%d", rec.Code)
	}
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip static asset, got Content-Encoding=%q", rec.Header().Get("Content-Encoding"))
	}
	gzipETag := rec.Header().Get("ETag")
	if !strings.HasPrefix(gzipETag, `W/"`) || !strings.HasSuffix(gzipETag, `-gz"`) {
		t.Fatalf("expected compressed ETag with -gz variant, got %q", gzipETag)
	}
	if !strings.Contains(strings.Join(rec.Header().Values("Vary"), ","), "Accept-Encoding") {
		t.Fatalf("compressed asset must vary on Accept-Encoding: %v", rec.Header().Values("Vary"))
	}
	cachedReq := httptest.NewRequest(http.MethodGet, "/static/fleet-workspace.js", nil)
	cachedReq.Header.Set("Accept-Encoding", "gzip")
	cachedReq.Header.Set("If-None-Match", gzipETag)
	cachedRec := httptest.NewRecorder()
	handler.ServeHTTP(cachedRec, cachedReq)
	if cachedRec.Code != http.StatusNotModified || cachedRec.Body.Len() != 0 || cachedRec.Header().Get("ETag") != gzipETag {
		t.Fatalf("compressed revalidation failed: code=%d body=%d etag=%q", cachedRec.Code, cachedRec.Body.Len(), cachedRec.Header().Get("ETag"))
	}
	plainReq := httptest.NewRequest(http.MethodGet, "/static/fleet-workspace.js", nil)
	plainRec := httptest.NewRecorder()
	handler.ServeHTTP(plainRec, plainReq)
	plainETag := plainRec.Header().Get("ETag")
	if plainRec.Code != http.StatusOK || plainRec.Header().Get("Content-Encoding") != "" || plainETag == "" || plainETag == gzipETag {
		t.Fatalf("uncompressed variant mismatch: code=%d encoding=%q etag=%q", plainRec.Code, plainRec.Header().Get("Content-Encoding"), plainETag)
	}
	plainCachedReq := httptest.NewRequest(http.MethodGet, "/static/fleet-workspace.js", nil)
	plainCachedReq.Header.Set("If-None-Match", plainETag)
	plainCachedRec := httptest.NewRecorder()
	handler.ServeHTTP(plainCachedRec, plainCachedReq)
	if plainCachedRec.Code != http.StatusNotModified || plainCachedRec.Body.Len() != 0 {
		t.Fatalf("uncompressed revalidation failed: code=%d body=%d", plainCachedRec.Code, plainCachedRec.Body.Len())
	}
	gr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("invalid gzip body: %v", err)
	}
	raw, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil || !strings.Contains(string(raw), "UPFleetWorkspace") {
		t.Fatalf("decompressed static asset invalid: err=%v len=%d", err, len(raw))
	}

	// Enroll a node with bulky details and verify slim /api/fleet and /api/fleet/nodes.
	token, err := app.fleet.store.IssueToken("edge-1", "")
	if err != nil {
		t.Fatal(err)
	}
	nodeIDObj, _ := fleet.NewIdentity()
	n, err := app.fleet.store.Enroll(fleet.Enrollment{Token: token, PublicKey: nodeIDObj.Public()})
	if err != nil {
		t.Fatal(err)
	}
	details, _ := json.Marshal(map[string]any{
		"logs":                            []string{strings.Repeat("logline\n", 1000)},
		"cloudflareCredentialsConfigured": true,
		"managedCertificates":             []map[string]string{{"name": "cert.example"}},
	})
	if err := app.fleet.store.UpdateStatus(n.ID, fleet.Status{
		Version:      "v1.8.0",
		Protocol:     1,
		Capabilities: []string{"apply-state", "collect-status"},
		Running:      true,
		Details:      details,
	}, n.PublicKey); err != nil {
		t.Fatal(err)
	}

	cookie := fleetTestLoginCookie(t, app)

	// 2. Slim /api/fleet with gzip.
	fleetReq := httptest.NewRequest(http.MethodGet, "/api/fleet", nil)
	fleetReq.Header.Set("Accept-Encoding", "gzip")
	fleetReq.AddCookie(cookie)
	fleetRec := httptest.NewRecorder()
	handler.ServeHTTP(fleetRec, fleetReq)
	if fleetRec.Code != http.StatusOK {
		t.Fatalf("/api/fleet status=%d body=%s", fleetRec.Code, fleetRec.Body.String())
	}
	var bodyBytes []byte
	if fleetRec.Header().Get("Content-Encoding") == "gzip" {
		zr, err := gzip.NewReader(fleetRec.Body)
		if err != nil {
			t.Fatal(err)
		}
		bodyBytes, err = io.ReadAll(zr)
		_ = zr.Close()
		if err != nil {
			t.Fatal(err)
		}
	} else {
		bodyBytes = fleetRec.Body.Bytes()
	}
	if strings.Contains(string(bodyBytes), "logline") {
		t.Fatal("slim /api/fleet leaked bulky logs in status.details")
	}
	if !strings.Contains(string(bodyBytes), "cert.example") {
		t.Fatal("slim /api/fleet dropped managedCertificates metadata")
	}

	// 3. Lightweight /api/fleet/nodes endpoint.
	nodesReq := httptest.NewRequest(http.MethodGet, "/api/fleet/nodes", nil)
	nodesReq.AddCookie(cookie)
	nodesRec := httptest.NewRecorder()
	handler.ServeHTTP(nodesRec, nodesReq)
	if nodesRec.Code != http.StatusOK {
		t.Fatalf("/api/fleet/nodes status=%d body=%s", nodesRec.Code, nodesRec.Body.String())
	}
	if !strings.Contains(nodesRec.Body.String(), "edge-1") || strings.Contains(nodesRec.Body.String(), "managedCertificates") {
		t.Fatalf("unexpected /api/fleet/nodes body: %s", nodesRec.Body.String())
	}

	// 4. Long-poll /api/node-tasks/{id}?wait=5 wakes immediately when result arrives.
	task, err := app.fleet.store.Enqueue(n.ID, "collect-status", "wait-test-1", json.RawMessage(`{}`), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.fleet.store.Claim(n.ID, time.Now(), n.PublicKey); err != nil {
		t.Fatal(err)
	}
	waitReq := httptest.NewRequest(http.MethodGet, "/api/node-tasks/"+task.ID+"?wait=5", nil)
	waitReq.Header.Set("X-Fleet-Node", n.ID)
	waitReq.AddCookie(cookie)
	waitRec := httptest.NewRecorder()
	done := make(chan time.Duration, 1)
	go func() {
		start := time.Now()
		handler.ServeHTTP(waitRec, waitReq)
		done <- time.Since(start)
	}()
	time.Sleep(60 * time.Millisecond)
	if err := app.fleet.store.Result(n.ID, fleet.Result{TaskID: task.ID, Status: "success", Data: json.RawMessage(`{"ok":true}`)}, n.PublicKey); err != nil {
		t.Fatal(err)
	}
	elapsed := <-done
	if waitRec.Code != http.StatusOK || elapsed > 2*time.Second {
		t.Fatalf("node-task long-poll failed: code=%d elapsed=%v body=%s", waitRec.Code, elapsed, waitRec.Body.String())
	}
	if !strings.Contains(waitRec.Body.String(), `"status":"success"`) {
		t.Fatalf("expected completed task result, got %s", waitRec.Body.String())
	}
}

func TestGzipNegotiationRejectsExplicitZeroQuality(t *testing.T) {
	for header, want := range map[string]bool{
		"gzip":                   true,
		"br, gzip;q=0.5":         true,
		"x-gzip":                 true,
		"gzip;q=0, br":           false,
		"gzip; q=0.000":          false,
		"identity":               false,
		"gzip;q=invalid":         false,
		"br, deflate":            false,
		"gzip;q=0.2, gzip;q=0.8": true,
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Accept-Encoding", header)
		if got := acceptsGzip(req); got != want {
			t.Fatalf("acceptsGzip(%q)=%v, want %v", header, got, want)
		}
	}
}

func TestGzipSniffsPlainContentTypeBeforeCompression(t *testing.T) {
	payload := strings.Repeat("plain ASCII response body for content type detection\n", 30)
	handler := withGzip(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, payload)
	}))
	request := httptest.NewRequest(http.MethodGet, "/sniff", nil)
	request.Header.Set("Accept-Encoding", "gzip")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("unexpected compressed response: code=%d encoding=%q", response.Code, response.Header().Get("Content-Encoding"))
	}
	if got := response.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Fatalf("sniffed Content-Type=%q, want text/plain; charset=utf-8", got)
	}
	reader, err := gzip.NewReader(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil || string(decoded) != payload {
		t.Fatalf("invalid compressed payload: err=%v len=%d", err, len(decoded))
	}
}

func TestGzipLoggingPreservesFinalStatusAfterInformationalHeader(t *testing.T) {
	var logs bytes.Buffer
	previousWriter, previousFlags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
	}()

	handler := logging(withGzip(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, strings.Repeat("accepted response body\n", 30))
	})))
	request := httptest.NewRequest(http.MethodGet, "/informational", nil)
	request.Header.Set("Accept-Encoding", "gzip")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if !strings.Contains(logs.String(), "GET /informational 202 ") {
		t.Fatalf("log did not record final status after 103: %q", logs.String())
	}
}

func TestLoggingRecordsFinalStatusAndGzipDuration(t *testing.T) {
	var logs bytes.Buffer
	previousWriter, previousFlags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
	}()

	payload := strings.Repeat(`{"ok":true}`, 120)
	handler := logging(withGzip(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, payload)
	})))
	request := httptest.NewRequest(http.MethodGet, "/probe", nil)
	request.Header.Set("Accept-Encoding", "gzip")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusCreated || response.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("unexpected gzip response: code=%d encoding=%q", response.Code, response.Header().Get("Content-Encoding"))
	}
	line := strings.TrimSpace(logs.String())
	if matched := regexp.MustCompile(`^GET /probe 201 [0-9]+(\.[0-9]+)?(ns|µs|ms|s)$`).MatchString(line); !matched {
		t.Fatalf("log line missing final status or duration: %q", line)
	}

	logs.Reset()
	missing := logging(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	response = httptest.NewRecorder()
	missing.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/missing", nil))
	if !strings.Contains(logs.String(), "GET /missing 404 ") {
		t.Fatalf("log line missing 404 status: %q", logs.String())
	}
}

func newFleetTestControlApp(t *testing.T) *App {
	t.Helper()
	dir := t.TempDir()
	mgr := &CoreManager{dataDir: dir, panelStarted: time.Now(), connectionStats: map[string]connectionSample{}, enforcedClients: map[string]bool{}}
	if err := mgr.load(); err != nil {
		t.Fatal(err)
	}
	app := &App{manager: mgr, role: "control", restart: make(chan struct{}, 1), sessions: map[string]time.Time{}}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := app.initializeFleet(ctx, dir); err != nil {
		t.Fatal(err)
	}
	return app
}

func fleetTestLoginCookie(t *testing.T, app *App) *http.Cookie {
	t.Helper()
	token := "test-session-" + fleet.ID()
	app.sessionMu.Lock()
	app.sessions[token] = time.Now().Add(time.Hour)
	app.sessionMu.Unlock()
	return &http.Cookie{Name: sessionCookieName, Value: token}
}

func TestHeartbeatDetailsAreBoundedWithoutLosingManagementMetadata(t *testing.T) {
	lines := make([]string, 300)
	for index := range lines {
		lines[index] = fmt.Sprintf("line-%03d %s", index, strings.Repeat("日志", 700))
	}
	logs := boundedStatusLogs(lines)
	if len(logs) == 0 || len(logs) > statusDetailsLogLimit {
		t.Fatalf("bounded logs count=%d, want 1..%d", len(logs), statusDetailsLogLimit)
	}
	for _, line := range logs {
		if len(line) > statusDetailsLogLineBytes {
			t.Fatalf("log line exceeded %d bytes: %d", statusDetailsLogLineBytes, len(line))
		}
	}
	if !strings.HasPrefix(logs[len(logs)-1], "line-299 ") {
		t.Fatalf("bounded logs dropped the newest entry: %q", logs[len(logs)-1])
	}

	connections := make([]any, 160)
	for index := range connections {
		connections[index] = map[string]any{
			"id": fmt.Sprintf("connection-%03d", index),
			"metadata": map[string]any{
				"host": strings.Repeat("example.", 120) + "com",
			},
		}
	}
	snapshot, ok := boundedConnectionSnapshot(map[string]any{
		"connections":   connections,
		"downloadTotal": int64(100),
		"uploadTotal":   int64(200),
	})
	if !ok {
		t.Fatal("connection snapshot type was rejected")
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded) > statusDetailsConnectionBudgetByte {
		t.Fatalf("bounded connection snapshot is %d bytes, want <= %d", len(encoded), statusDetailsConnectionBudgetByte)
	}
	if _, ok := snapshot["connections"]; !ok && snapshot["truncated"] != true {
		t.Fatal("dropping oversized connection list must set truncated")
	}

	details := map[string]any{
		"logs":                            lines,
		"connections":                     snapshot,
		"cpuHistory":                      map[string]any{"2": lines[:20]},
		"managedCertificates":             []map[string]string{{"name": "cert.example"}},
		"cloudflareCredentialsConfigured": true,
	}
	raw := compactStatusDetails(details)
	if len(raw) > statusDetailsBudgetBytes {
		t.Fatalf("compacted status details is %d bytes, want <= %d", len(raw), statusDetailsBudgetBytes)
	}
	var kept map[string]any
	if err := json.Unmarshal(raw, &kept); err != nil {
		t.Fatal(err)
	}
	if kept["cloudflareCredentialsConfigured"] != true || kept["managedCertificates"] == nil {
		t.Fatalf("details compaction dropped management metadata: %+v", kept)
	}
}

func TestCertificateRenewalSkipsDiskWritesWhenNothingIsDue(t *testing.T) {
	dir := t.TempDir()
	console := &fleetConsole{dataDir: dir}
	certificates := map[string]fleetCertificate{
		"future": {
			Name:      "future",
			Domain:    "future.example.com",
			Automatic: true,
			ExpiresAt: time.Now().Add(60 * 24 * time.Hour),
		},
	}
	if err := console.saveCertificates(certificates); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, fleetCertificateFile)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := console.renewDueFleetCertificates(context.Background()); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	afterInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) || !beforeInfo.ModTime().Equal(afterInfo.ModTime()) {
		t.Fatal("certificate renewal rewrote the file when no certificate was due")
	}

	emptyDir := t.TempDir()
	empty := &fleetConsole{dataDir: emptyDir}
	if err := empty.renewDueFleetCertificates(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(emptyDir, fleetCertificateFile)); !os.IsNotExist(err) {
		t.Fatalf("empty certificate scan created a file: %v", err)
	}
}

func TestSubscriptionReconcileSkipsDiskWriteWhenUnchanged(t *testing.T) {
	app := fleetTestApp(t)
	nodeID := addSubscriptionPlanNode(t, app, "hk", "vless")
	input := subscriptionPlanInput{
		Name: "steady-plan", Enabled: true, ResetPeriod: "never",
		Members: []subscriptionPlanMember{{NodeID: nodeID, InboundID: "in", ClientID: "user"}},
	}
	if _, err := app.updateSubscriptionPlan("", "", &input); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(app.fleet.dataDir, subscriptionPlanFile)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	app.fleet.mu.Lock()
	_, err = app.fleet.reconcileSubscriptionPlans(app.subscriptionPlanTime())
	app.fleet.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	afterInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) || !beforeInfo.ModTime().Equal(afterInfo.ModTime()) {
		t.Fatal("unchanged subscription reconciliation rewrote subscription-plans.json")
	}
}

func TestRound2FrontendPerformanceContracts(t *testing.T) {
	read := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	fleetPage := read("web/fleet.html")
	for _, needle := range []string{`class="fleet-load-status fleet-skeleton"`, `aria-busy="true"`, `fleet-skeleton-grid`} {
		if !strings.Contains(fleetPage, needle) {
			t.Fatalf("fleet.html loading skeleton missing %q", needle)
		}
	}
	themes := read("web/themes.css")
	for _, needle := range []string{"--shell-pad:", "@media (min-width: 2200px)", "@media (min-width: 3200px)"} {
		if !strings.Contains(themes, needle) {
			t.Fatalf("themes.css missing responsive contract %q", needle)
		}
	}
	layout := read("web/layout.css")
	for _, needle := range []string{"html body .drawer-native.fleet-dialog", "min(var(--dialog-width), calc(100vw - 24px))", "display: grid; grid-template-columns: repeat(2, minmax(0, 1fr))", "max-height: min(68vh,720px)"} {
		if !strings.Contains(layout, needle) {
			t.Fatalf("layout.css missing round-two contract %q", needle)
		}
	}
	workspace := read("web/fleet-workspace.js")
	for _, needle := range []string{"captureCardUiState", "restoreCardUiState", "lastTaskSignature", "primary.disabled=false"} {
		if !strings.Contains(workspace, needle) {
			t.Fatalf("fleet-workspace.js missing polling-state contract %q", needle)
		}
	}
	if strings.Contains(read("web/mihomo-settings.css"), "transition: all") || strings.Contains(read("web/panel.css"), "transition: all") {
		t.Fatal("heavy transition: all rules remain in panel/mihomo styles")
	}
	if strings.Contains(read("web/panel.css"), "animation: runningAnimation") {
		t.Fatal("decorative infinite runningAnimation remains in panel.css")
	}
}
