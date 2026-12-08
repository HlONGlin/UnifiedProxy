package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hlonglin/unifiedproxy/internal/fleet"
)

func TestSubscriptionPlanCombinesNodesAndStopsWhenQuotaIsUsed(t *testing.T) {
	a := fleetTestApp(t)
	a.manager.mu.Lock()
	a.manager.state.Settings.PanelPath = "/private/"
	a.manager.state.Settings.SubscriptionPort = 2096
	a.manager.mu.Unlock()
	first := addSubscriptionPlanNode(t, a, "hk", "vless", Client{
		ID: "other", Name: "other", UUID: "22222222-2222-4222-8222-222222222222", Enabled: true,
	}, Client{
		ID: "manual-off", Name: "manual-off", UUID: "33333333-3333-4333-8333-333333333333",
	})
	second := addSubscriptionPlanNode(t, a, "jp", "vless")
	report := func(id string, up, down uint64) {
		t.Helper()
		err := a.fleet.store.UpdateStatus(id, fleet.Status{Traffic: map[string]fleet.Usage{"in:user": {
			Up: up, Down: down, AllTimeUp: up, AllTimeDown: down,
		}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	report(first, 40, 50)
	report(second, 5, 10)
	input := subscriptionPlanInput{Name: "airport", Enabled: true, TrafficLimit: 100, ResetPeriod: "monthly",
		Members: []subscriptionPlanMember{{first, "in", "user"}, {second, "in", "user"}},
	}

	admin := a.panelRoutes(false)
	request := func(method, path string, body any, want int) *httptest.ResponseRecorder {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		admin.ServeHTTP(w, fleetAuthRequest(method, "/private/api/fleet/plans"+path, data))
		if w.Code != want {
			t.Fatalf("%s %s: %d: %s", method, path, w.Code, w.Body)
		}
		return w
	}
	w := request(http.MethodPost, "", input, http.StatusOK)
	var created struct{ Data subscriptionPlanView }
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(created.Data.ClashURL, ":2096"+subscriptionPlanPrefix) {
		t.Fatal("dedicated subscription URL", created.Data.ClashURL)
	}
	token := strings.TrimPrefix(strings.Split(created.Data.PageURL, subscriptionPlanPrefix)[1], "/")
	fetch := func(suffix string, html bool) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, created.Data.PageURL+suffix, nil)
		if html {
			r.Header.Set("Accept", "text/html")
		}
		a.subscriptionRoutes().ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatal(w.Code, w.Body.String())
		}
		return w
	}
	w = fetch("/clash", false)
	if !strings.Contains(w.Body.String(), "hk.example") || !strings.Contains(w.Body.String(), "jp.example") {
		t.Fatal("combined nodes missing", w.Body.String())
	}
	if got := w.Header().Get("Subscription-Userinfo"); got != "upload=0; download=0; total=100" {
		t.Fatal("historical traffic counted", got)
	}
	if w = fetch("", true); !strings.Contains(w.Body.String(), created.Data.ClashURL) {
		t.Fatal("HTML page did not use the plan's Clash URL")
	}
	request(http.MethodPost, "", input, http.StatusBadRequest)
	input.SpeedLimit = 20
	request(http.MethodPut, "/"+created.Data.ID, input, http.StatusBadRequest)
	report(second, 20, 30)
	reconcileSubscriptionPlansForTest(t, a, time.Now())
	if got := fetch("/clash", false).Header().Get("Subscription-Userinfo"); got != "upload=15; download=20; total=100" {
		t.Fatal("incorrect traffic delta", got)
	}

	// Stage a draft change that the quota publisher must not release.
	a.fleet.mu.Lock()
	editor, err := a.fleet.editor(first)
	if err != nil {
		a.fleet.mu.Unlock()
		t.Fatal(err)
	}
	editor.manager.mu.Lock()
	editor.manager.state.Inbounds[0].Port = 25000
	editor.manager.mu.Unlock()
	a.fleet.mu.Unlock()
	report(first, 90, 70)
	reconcileSubscriptionPlansForTest(t, a, time.Now())
	for _, id := range []string{first, second} {
		node := a.fleet.store.Node(id)
		var model State
		if err = json.Unmarshal(node.Desired.Model, &model); err != nil {
			t.Fatal(err)
		}
		inbound := model.Inbounds[0]
		if !inbound.Enabled || inbound.Clients[0].Enabled || inbound.Port != 20000 {
			t.Fatal("quota changed the wrong part of the published inbound", inbound)
		}
		if id == first && (!inbound.Clients[1].Enabled || inbound.Clients[2].Enabled) {
			t.Fatal("quota changed unrelated users", inbound.Clients)
		}
		if id == second && !strings.Contains(node.Desired.MihomoYAML, "listeners: []") {
			t.Fatal("published config still contains the stopped listener")
		}
	}
	w = fetch("/clash", false)
	if got := w.Header().Get("Subscription-Userinfo"); got != "upload=65; download=40; total=100" || !strings.Contains(w.Body.String(), "proxies: []") {
		t.Fatalf("depleted subscription: %s: %s", got, w.Body)
	}
	request(http.MethodPost, "/"+token+"/reset", nil, http.StatusBadRequest)
	request(http.MethodPost, "/"+created.Data.ID+"/reset", nil, http.StatusOK)
	if got := fetch("/clash", false).Header().Get("Subscription-Userinfo"); got != "upload=0; download=0; total=100" {
		t.Fatal("reset did not clear usage", got)
	}
	// A time-only transition must publish even without a new traffic report.
	input.SpeedLimit = 0
	due := time.Now().Add(time.Hour).Truncate(time.Second)
	input.ExpiryTime = due.UnixMilli()
	request(http.MethodPut, "/"+created.Data.ID, input, http.StatusOK)
	reconcileSubscriptionPlansForTest(t, a, due)
	if strings.Contains(a.fleet.store.Node(second).Desired.MihomoYAML, "port: 20000") {
		t.Fatal("expiry did not remove the listener")
	}
	request(http.MethodDelete, "/"+created.Data.ID, nil, http.StatusOK)
	if !strings.Contains(a.fleet.store.Node(second).Desired.MihomoYAML, "port: 20000") {
		t.Fatal("delete did not restore the original published listener")
	}
}

func TestSubscriptionPlanBandwidthProjectsAndRestores(t *testing.T) {
	a := fleetTestApp(t)
	id := addSubscriptionPlanNode(t, a, "hk", "hysteria2")
	input := subscriptionPlanInput{Name: "airport", Enabled: true, SpeedLimit: 20,
		Members: []subscriptionPlanMember{{id, "in", "user"}},
	}
	plan, err := a.updateSubscriptionPlan("", "", &input)
	if err != nil {
		t.Fatal(err)
	}
	config := a.fleet.store.Node(id).Desired.MihomoYAML
	for _, want := range []string{`up: "20 Mbps"`, `down: "20 Mbps"`, "ignore-client-bandwidth: true"} {
		if !strings.Contains(config, want) {
			t.Fatalf("published limit missing %q: %s", want, config)
		}
	}
	input.SpeedLimit = 30
	if _, err = a.updateSubscriptionPlan(plan.ID, "", &input); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(a.fleet.store.Node(id).Desired.MihomoYAML, `up: "30 Mbps"`) {
		t.Fatal("speed edit did not update the published rate")
	}
	if _, err = a.updateSubscriptionPlan(plan.ID, "", nil); err != nil {
		t.Fatal(err)
	}
	if config = a.fleet.store.Node(id).Desired.MihomoYAML; !strings.Contains(config, `up: "80 Mbps"`) || strings.Contains(config, "ignore-client-bandwidth") {
		t.Fatal("original bandwidth was not restored", config)
	}
}

func addSubscriptionPlanNode(t *testing.T, a *App, name, protocol string, other ...Client) string {
	t.Helper()
	node, err := a.fleet.store.AddNode(name, name+".example")
	if err != nil {
		t.Fatal(err)
	}
	a.fleet.mu.Lock()
	defer a.fleet.mu.Unlock()
	editor, err := a.fleet.editor(node.ID)
	if err != nil {
		t.Fatal(err)
	}
	user := Client{ID: "user", Name: "user", Username: "user", Password: "test-password",
		UUID: "11111111-1111-4111-8111-111111111111", Enabled: true}
	inbound := Inbound{ID: "in", Name: name, Type: protocol, Listen: "0.0.0.0", Port: 20000, Enabled: true,
		Clients: append([]Client{user}, other...), Hysteria: HysteriaSettings{Up: "80 Mbps"}}
	if protocol == "hysteria2" {
		cert := testFleetCertificate(t)
		inbound.CertificateMode, inbound.Certificate, inbound.PrivateKey = "content", cert.Certificate, cert.PrivateKey
	}
	if err = editor.manager.saveInbound(inbound); err != nil {
		t.Fatal(err)
	}
	if _, err = a.fleet.publish(node.ID, editor, nil); err != nil {
		t.Fatal(err)
	}
	return node.ID
}

func reconcileSubscriptionPlansForTest(t *testing.T, a *App, now time.Time) {
	t.Helper()
	a.fleet.mu.Lock()
	defer a.fleet.mu.Unlock()
	if _, err := a.fleet.reconcileSubscriptionPlans(now); err != nil {
		t.Fatal(err)
	}
}
