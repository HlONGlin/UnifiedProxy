package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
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

func subscriptionPlanTokenFromPageURL(pageURL string) string {
	_, rest, ok := strings.Cut(pageURL, subscriptionPlanPrefix)
	if !ok {
		return ""
	}
	token, _, _ := strings.Cut(rest, "/")
	return token
}

func subscriptionPlanAdminRequest(t *testing.T, a *App, method, path string, body any, want int) *httptest.ResponseRecorder {
	t.Helper()
	path = strings.TrimPrefix(path, "/private")
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	w := httptest.NewRecorder()
	a.panelRoutes(false).ServeHTTP(w, fleetAuthRequest(method, path, payload))
	if w.Code != want {
		t.Fatalf("%s %s: got %d, want %d: %s", method, path, w.Code, want, w.Body.String())
	}
	return w
}

func subscriptionPlanPublicRequest(t *testing.T, a *App, method, path string, body []byte, acceptHTML bool) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	if acceptHTML {
		r.Header.Set("Accept", "text/html")
	}
	w := httptest.NewRecorder()
	a.subscriptionRoutes().ServeHTTP(w, r)
	return w
}

func decodeSubscriptionPlanView(t *testing.T, w *httptest.ResponseRecorder) subscriptionPlanView {
	t.Helper()
	var response struct {
		Data subscriptionPlanView `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode plan view: %v: %s", err, w.Body.String())
	}
	return response.Data
}

func TestSubscriptionPlanPortalPathsSlugAndTokenRotation(t *testing.T) {
	a := fleetTestApp(t)
	nodeID := addSubscriptionPlanNode(t, a, "hk", "vless")
	input := subscriptionPlanInput{
		Name: "portal-plan", Enabled: true, ResetPeriod: "never",
		CustomerName: "Alice", CustomerNote: "internal-secret-note", Tags: []string{"vip"},
		Slug: "alice-01", SpeedLimitUp: 10, SpeedLimitDown: 20, SpeedLimitMode: "per-conn",
		Members: []subscriptionPlanMember{{NodeID: nodeID, InboundID: "in", ClientID: "user"}},
	}
	created := decodeSubscriptionPlanView(t, subscriptionPlanAdminRequest(t, a, http.MethodPost, "/private/api/fleet/plans", input, http.StatusOK))
	if created.Slug != "alice-01" || created.CustomerName != "Alice" || created.CustomerNote != "internal-secret-note" ||
		len(created.Tags) != 1 || created.Tags[0] != "vip" {
		t.Fatalf("unexpected customer fields: %+v", created)
	}
	if !strings.Contains(created.PortalURL, subscriptionPortalPrefix+"alice-01") ||
		!strings.Contains(created.PortalClashURL, subscriptionPortalPrefix+"alice-01/clash") {
		t.Fatalf("clean portal URLs missing: %q %q", created.PortalURL, created.PortalClashURL)
	}
	if !strings.Contains(created.PageURL, subscriptionPlanPrefix) || !strings.Contains(created.ClashURL, subscriptionPlanPrefix) {
		t.Fatalf("legacy URLs changed: %q %q", created.PageURL, created.ClashURL)
	}
	if created.SpeedLimitUp != 10 || created.SpeedLimitDown != 20 || created.SpeedLimitMode != "per-conn" {
		t.Fatalf("effective speed limit view mismatch: %+v", created)
	}
	oldToken := subscriptionPlanTokenFromPageURL(created.PageURL)
	if !validSubscriptionToken(oldToken) {
		t.Fatalf("invalid legacy token URL: %q", created.PageURL)
	}
	for _, path := range []string{
		subscriptionPortalPrefix + "alice-01/clash",
		subscriptionPortalPrefix + oldToken + "/clash",
		subscriptionPlanPrefix + oldToken + "/clash",
	} {
		if w := subscriptionPlanPublicRequest(t, a, http.MethodGet, path, nil, false); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "hk.example") {
			t.Fatalf("public path %s failed: %d %s", path, w.Code, w.Body.String())
		}
	}
	if w := subscriptionPlanPublicRequest(t, a, http.MethodGet, subscriptionPortalPrefix+"alice-01", nil, true); w.Code != http.StatusOK {
		t.Fatalf("portal HTML failed: %d %s", w.Code, w.Body.String())
	} else if strings.Contains(w.Body.String(), "internal-secret-note") {
		t.Fatal("internal customer note leaked to public portal page")
	}
	var desired State
	if err := json.Unmarshal(a.fleet.store.Node(nodeID).Desired.Model, &desired); err != nil {
		t.Fatal(err)
	}
	policy := desired.SubscriptionPolicy["in"]
	if policy.RateLimit == nil || policy.RateLimit.Engine != "userspace-relay" ||
		policy.RateLimit.UpMbps != 10 || policy.RateLimit.DownMbps != 20 || policy.RateLimit.Mode != "per-conn" {
		t.Fatalf("non-Hysteria2 speed limit did not produce userspace relay policy: %+v", policy)
	}
	if desired.Inbounds[0].Listen != "0.0.0.0" || desired.Inbounds[0].Port != 20000 {
		t.Fatalf("controller state modified public listener: %+v", desired.Inbounds[0])
	}
	otherNode := addSubscriptionPlanNode(t, a, "jp", "vless")
	collision := input
	collision.Name = "slug-collision"
	collision.Members = []subscriptionPlanMember{{NodeID: otherNode, InboundID: "in", ClientID: "user"}}
	subscriptionPlanAdminRequest(t, a, http.MethodPost, "/private/api/fleet/plans", collision, http.StatusBadRequest)
	collision.Name = "token-like-slug"
	collision.Slug = "abcdef1234567890"
	subscriptionPlanAdminRequest(t, a, http.MethodPost, "/private/api/fleet/plans", collision, http.StatusBadRequest)

	rotated := decodeSubscriptionPlanView(t, subscriptionPlanAdminRequest(t, a, http.MethodPost,
		"/private/api/fleet/plans/"+created.ID+"/rotate-token", nil, http.StatusOK))
	newToken := subscriptionPlanTokenFromPageURL(rotated.PageURL)
	if newToken == oldToken || !validSubscriptionToken(newToken) {
		t.Fatalf("token rotation did not issue a new token: old=%s new=%s", oldToken, newToken)
	}
	for _, path := range []string{subscriptionPortalPrefix + oldToken + "/clash", subscriptionPlanPrefix + oldToken + "/clash"} {
		if w := subscriptionPlanPublicRequest(t, a, http.MethodGet, path, nil, false); w.Code != http.StatusNotFound {
			t.Fatalf("rotated old path %s still works: %d", path, w.Code)
		}
	}
	for _, path := range []string{
		subscriptionPortalPrefix + newToken + "/clash",
		subscriptionPlanPrefix + newToken + "/clash",
		subscriptionPortalPrefix + "alice-01/clash",
	} {
		if w := subscriptionPlanPublicRequest(t, a, http.MethodGet, path, nil, false); w.Code != http.StatusOK {
			t.Fatalf("rotated path %s failed: %d %s", path, w.Code, w.Body.String())
		}
	}
}

func TestSubscriptionPlanDefaultsAndPerPlanOverrides(t *testing.T) {
	a := fleetTestApp(t)
	defaults := subscriptionPlanDefaults{
		PortalPrefix: subscriptionPortalPrefix,
		Portal: subscriptionPlanPortal{
			PageTitle: "Default Portal", Announcement: "Welcome",
			ShowNodes: boolPointer(true), ShowUsageChart: boolPointer(false), CustomFooter: "Footer",
		},
	}
	w := subscriptionPlanAdminRequest(t, a, http.MethodPut, "/private/api/fleet/plans/settings", defaults, http.StatusOK)
	var settingResponse struct {
		Data subscriptionPlanDefaults `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &settingResponse); err != nil || settingResponse.Data.Portal.PageTitle != "Default Portal" {
		t.Fatalf("settings response mismatch: %v %s", err, w.Body.String())
	}
	w = subscriptionPlanAdminRequest(t, a, http.MethodGet, "/private/api/fleet/plans/settings", nil, http.StatusOK)
	if err := json.Unmarshal(w.Body.Bytes(), &settingResponse); err != nil || settingResponse.Data.Portal.PageTitle != "Default Portal" {
		t.Fatalf("settings GET mismatch: %v %s", err, w.Body.String())
	}

	nodeOne := addSubscriptionPlanNode(t, a, "hk", "vless")
	baseInput := subscriptionPlanInput{
		Name: "inherit-plan", Enabled: true, ResetPeriod: "never",
		Members: []subscriptionPlanMember{{NodeID: nodeOne, InboundID: "in", ClientID: "user"}},
	}
	inherited := decodeSubscriptionPlanView(t, subscriptionPlanAdminRequest(t, a, http.MethodPost, "/private/api/fleet/plans", baseInput, http.StatusOK))
	if inherited.Portal.PageTitle != "Default Portal" || inherited.Portal.ShowNodes == nil || !*inherited.Portal.ShowNodes ||
		inherited.Portal.ShowUsageChart == nil || *inherited.Portal.ShowUsageChart {
		t.Fatalf("plan did not inherit global defaults: %+v", inherited.Portal)
	}

	nodeTwo := addSubscriptionPlanNode(t, a, "jp", "vless")
	overrideInput := baseInput
	overrideInput.Name = "override-plan"
	overrideInput.Members = []subscriptionPlanMember{{NodeID: nodeTwo, InboundID: "in", ClientID: "user"}}
	overrideInput.Portal = &subscriptionPlanPortal{PageTitle: "VIP Portal", ShowNodes: boolPointer(false)}
	overridden := decodeSubscriptionPlanView(t, subscriptionPlanAdminRequest(t, a, http.MethodPost, "/private/api/fleet/plans", overrideInput, http.StatusOK))
	if overridden.Portal.PageTitle != "VIP Portal" || overridden.Portal.ShowNodes == nil || *overridden.Portal.ShowNodes ||
		overridden.Portal.Announcement != "Welcome" || overridden.Portal.CustomFooter != "Footer" {
		t.Fatalf("portal override did not merge correctly: %+v", overridden.Portal)
	}

}

func TestSubscriptionPlanDailyUsage(t *testing.T) {
	a := fleetTestApp(t)
	nodeID := addSubscriptionPlanNode(t, a, "hk", "vless")
	input := subscriptionPlanInput{
		Name: "daily-plan", Enabled: true, ResetPeriod: "daily", Slug: "daily-plan",
		Members: []subscriptionPlanMember{{NodeID: nodeID, InboundID: "in", ClientID: "user"}},
	}
	created := decodeSubscriptionPlanView(t, subscriptionPlanAdminRequest(t, a, http.MethodPost, "/private/api/fleet/plans", input, http.StatusOK))
	report := func(up, down uint64) {
		t.Helper()
		if err := a.fleet.store.UpdateStatus(nodeID, fleet.Status{Traffic: map[string]fleet.Usage{"in:user": {
			Up: up, Down: down, AllTimeUp: up, AllTimeDown: down,
		}}}); err != nil {
			t.Fatal(err)
		}
	}
	now := a.subscriptionPlanTime()
	report(100, 200)
	reconcileSubscriptionPlansForTest(t, a, now)
	report(350, 600)
	reconcileSubscriptionPlansForTest(t, a, now.Add(time.Minute))
	store, err := loadSubscriptionPlans(a.fleet.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(store.Plans, func(plan subscriptionPlan) bool { return plan.ID == created.ID })
	if index < 0 {
		t.Fatal("plan disappeared")
	}
	plan := store.Plans[index]
	expectedDate := now.Add(time.Minute).Format("2006-01-02")
	foundDaily := false
	for _, usage := range plan.DailyUsage {
		if usage.Date == expectedDate {
			foundDaily = usage.Up == 250 && usage.Down == 400
		}
	}
	if !foundDaily || plan.Uploaded != 250 || plan.Downloaded != 400 {
		t.Fatalf("daily usage did not accumulate: plan=%+v daily=%+v", plan, plan.DailyUsage)
	}
	oldDate := now.AddDate(0, 0, -31).Format("2006-01-02")
	plan.DailyUsage = append(plan.DailyUsage, subscriptionPlanDailyUsage{Date: oldDate, Up: 1})
	plan.account(newPlanNodeLookup(a.fleet.store), now)
	for _, usage := range plan.DailyUsage {
		if usage.Date == oldDate {
			t.Fatalf("old daily usage retained: %+v", plan.DailyUsage)
		}
	}
	view := decodeSubscriptionPlanList(t, subscriptionPlanAdminRequest(t, a, http.MethodGet, "/private/api/fleet/plans", nil, http.StatusOK), created.ID)
	expectedNext := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, now.Location()).UnixMilli()
	if view.NextResetAt != expectedNext {
		t.Fatalf("next reset mismatch: got %d want %d", view.NextResetAt, expectedNext)
	}
}

func TestSubscriptionPlanIsolateMemberEnablesSpeedLimit(t *testing.T) {
	a := fleetTestApp(t)
	other := Client{ID: "other", Name: "other", Username: "other", Password: "other-password",
		UUID: "22222222-2222-4222-8222-222222222222", Enabled: true}
	nodeID := addSubscriptionPlanNode(t, a, "hk", "vless", other)
	input := subscriptionPlanInput{
		Name: "isolate-plan", Enabled: true, ResetPeriod: "never",
		Members: []subscriptionPlanMember{{NodeID: nodeID, InboundID: "in", ClientID: "user"}},
	}
	created := decodeSubscriptionPlanView(t, subscriptionPlanAdminRequest(t, a, http.MethodPost, "/private/api/fleet/plans", input, http.StatusOK))
	input.SpeedLimitUp = 20
	subscriptionPlanAdminRequest(t, a, http.MethodPut, "/private/api/fleet/plans/"+created.ID, input, http.StatusBadRequest)

	w := subscriptionPlanAdminRequest(t, a, http.MethodPost, "/private/api/fleet/plans/isolate-member",
		subscriptionPlanIsolateInput{NodeID: nodeID, InboundID: "in", ClientID: "user", Port: 24567}, http.StatusOK)
	var isolatedResponse struct {
		Data subscriptionPlanIsolatedMember `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &isolatedResponse); err != nil {
		t.Fatal(err)
	}
	isolated := isolatedResponse.Data
	if isolated.NodeID != nodeID || isolated.InboundID == "" || isolated.InboundID == "in" ||
		isolated.ClientID == "" || isolated.ClientID == "user" {
		t.Fatalf("unexpected isolated member: %+v", isolated)
	}
	store, err := loadSubscriptionPlans(a.fleet.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(store.Plans) == 0 || len(store.Plans[0].Members) != 1 ||
		store.Plans[0].Members[0] != (subscriptionPlanMember{NodeID: nodeID, InboundID: isolated.InboundID, ClientID: isolated.ClientID}) {
		t.Fatalf("plan membership did not follow isolated client: %+v", store.Plans)
	}
	var state State
	if err = json.Unmarshal(a.fleet.store.Node(nodeID).Desired.Model, &state); err != nil {
		t.Fatal(err)
	}
	var original, cloned *Inbound
	for index := range state.Inbounds {
		switch state.Inbounds[index].ID {
		case "in":
			original = &state.Inbounds[index]
		case isolated.InboundID:
			cloned = &state.Inbounds[index]
		}
	}
	if original == nil || cloned == nil || len(original.Clients) != 1 || original.Clients[0].ID != "other" ||
		original.Port != 20000 || len(cloned.Clients) != 1 || cloned.Clients[0].ID != isolated.ClientID ||
		cloned.Port != 24567 || cloned.Type != "vless" || cloned.Clients[0].UUID != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("isolated inbound mismatch: original=%+v cloned=%+v", original, cloned)
	}
	input.Members = []subscriptionPlanMember{{NodeID: isolated.NodeID, InboundID: isolated.InboundID, ClientID: isolated.ClientID}}
	input.SpeedLimitUp, input.SpeedLimitDown, input.SpeedLimitMode = 20, 40, "per-conn"
	updated := decodeSubscriptionPlanView(t, subscriptionPlanAdminRequest(t, a, http.MethodPut, "/private/api/fleet/plans/"+created.ID, input, http.StatusOK))
	if updated.SpeedLimitUp != 20 || updated.SpeedLimitDown != 40 || updated.SpeedLimitMode != "per-conn" {
		t.Fatalf("isolated speed limit was not saved: %+v", updated)
	}
	if err = json.Unmarshal(a.fleet.store.Node(nodeID).Desired.Model, &state); err != nil {
		t.Fatal(err)
	}
	policy := state.SubscriptionPolicy[isolated.InboundID]
	if policy.RateLimit == nil || policy.RateLimit.Engine != "userspace-relay" ||
		policy.RateLimit.UpMbps != 20 || policy.RateLimit.DownMbps != 40 || policy.RateLimit.Mode != "per-conn" {
		t.Fatalf("isolated inbound did not receive relay policy: %+v", policy)
	}
	if strings.Contains(a.fleet.store.Node(nodeID).Desired.MihomoYAML, "listen: 127.0.0.1") ||
		!strings.Contains(a.fleet.store.Node(nodeID).Desired.MihomoYAML, "port: 24567") {
		t.Fatalf("controller YAML altered public listener:\n%s", a.fleet.store.Node(nodeID).Desired.MihomoYAML)
	}
}

func decodeSubscriptionPlanList(t *testing.T, w *httptest.ResponseRecorder, id string) subscriptionPlanView {
	t.Helper()
	var response struct {
		Data struct {
			Plans []subscriptionPlanView `json:"plans"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode plan list: %v: %s", err, w.Body.String())
	}
	for _, plan := range response.Data.Plans {
		if plan.ID == id {
			return plan
		}
	}
	t.Fatalf("plan %s not found in list", id)
	return subscriptionPlanView{}
}

func subscriptionPortalPayloadFromHTML(t *testing.T, body string) subscriptionPortalPayload {
	t.Helper()
	const marker = `<script id="portal-data" type="application/json">`
	start := strings.Index(body, marker)
	if start < 0 {
		t.Fatalf("portal data script missing from page")
	}
	rest := body[start+len(marker):]
	end := strings.Index(rest, "</script>")
	if end < 0 {
		t.Fatalf("portal data script is not closed")
	}
	var payload subscriptionPortalPayload
	if err := json.Unmarshal([]byte(rest[:end]), &payload); err != nil {
		t.Fatalf("portal data is not valid JSON: %v: %s", err, rest[:end])
	}
	return payload
}

func TestSubscriptionPlanPortalDataIsSafe(t *testing.T) {
	a := fleetTestApp(t)
	nodeID := addSubscriptionPlanNode(t, a, "hk", "vless")
	scriptPayload := `<script>alert(1)</script>`
	input := subscriptionPlanInput{
		Name: "vip-plan", Enabled: true, ResetPeriod: "monthly",
		CustomerName: "Alice " + scriptPayload, CustomerNote: "INTERNAL-CUSTOMER-NOTE-ONLY",
		Slug: "vip-portal", SpeedLimitUp: 20, SpeedLimitDown: 50, SpeedLimitMode: "total",
		Portal: &subscriptionPlanPortal{
			PageTitle: "VIP Portal " + scriptPayload, Announcement: "Welcome to the VIP portal\nSecond line " + scriptPayload,
			CustomFooter: "Portal footer " + scriptPayload,
			ShowNodes:    boolPointer(true), ShowUsageChart: boolPointer(true), ShowSpeedLimit: boolPointer(true),
			ShowResetCountdown: boolPointer(true), ShowClientGuides: boolPointer(true),
		},
		Members: []subscriptionPlanMember{{NodeID: nodeID, InboundID: "in", ClientID: "user"}},
	}
	created := decodeSubscriptionPlanView(t, subscriptionPlanAdminRequest(t, a, http.MethodPost, "/private/api/fleet/plans", input, http.StatusOK))

	page := subscriptionPlanPublicRequest(t, a, http.MethodGet, subscriptionPortalPrefix+created.Slug, nil, true)
	if page.Code != http.StatusOK {
		t.Fatalf("portal page failed: %d %s", page.Code, page.Body.String())
	}
	body := page.Body.String()
	for _, want := range []string{
		"VIP Portal", "Welcome to the VIP portal", "Second line", "↑20 / ↓50 Mbps (总限速)",
		"Alice", "Portal footer",
		`id="usage-chart"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("portal page missing %q", want)
		}
	}
	if strings.Contains(body, scriptPayload) {
		t.Fatalf("portal page contains an unescaped script payload")
	}
	if !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") &&
		!strings.Contains(body, `\u003cscript\u003ealert(1)\u003c/script\u003e`) {
		t.Fatalf("portal page did not escape the script payload")
	}
	payload := subscriptionPortalPayloadFromHTML(t, body)
	if payload.PlanBasePath != subscriptionPortalPrefix+created.Slug {
		t.Fatal("portal path")
	}
	token := subscriptionPlanTokenFromPageURL(created.PageURL)
	legacy := subscriptionPlanPublicRequest(t, a, http.MethodGet, subscriptionPlanPrefix+token, nil, true)
	if legacy.Code != http.StatusOK {
		t.Fatalf("legacy portal page failed: %d", legacy.Code)
	}
	legacyPayload := subscriptionPortalPayloadFromHTML(t, legacy.Body.String())
	if legacyPayload.PlanBasePath != subscriptionPlanPrefix+token {
		t.Fatalf("legacy plan base path mismatch: %q", legacyPayload.PlanBasePath)
	}
}
