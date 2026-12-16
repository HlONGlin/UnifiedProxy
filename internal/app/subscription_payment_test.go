package app

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hlonglin/unifiedproxy/internal/fleet"
)

func decodePaymentAdminData[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var response struct {
		Data T `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode payment admin response: %v: %s", err, w.Body.String())
	}
	return response.Data
}

func getPaymentConfigForTest(t *testing.T, a *App) paymentConfigResponse {
	t.Helper()
	w := subscriptionPlanAdminRequest(t, a, http.MethodGet, "/private/api/fleet/payments/config", nil, http.StatusOK)
	return decodePaymentAdminData[paymentConfigResponse](t, w)
}

func updatePaymentConfigForTest(t *testing.T, a *App, config paymentConfig) paymentConfigResponse {
	t.Helper()
	w := subscriptionPlanAdminRequest(t, a, http.MethodPut, "/private/api/fleet/payments/config", config, http.StatusOK)
	return decodePaymentAdminData[paymentConfigResponse](t, w)
}

func enablePaymentForTest(t *testing.T, a *App, mutate func(*paymentConfig)) paymentConfig {
	t.Helper()
	config := getPaymentConfigForTest(t, a).paymentConfig
	config.Enabled = true
	config.ListenerMode = "redroid-webhook"
	config.AlipayEnabled = true
	config.AlipayQRContent = "https://qr.alipay.com/unifiedproxy-test"
	config.WechatEnabled = true
	config.WechatQRContent = "wxp://unifiedproxy-test"
	if mutate != nil {
		mutate(&config)
	}
	return updatePaymentConfigForTest(t, a, config).paymentConfig
}

func paymentStoreForTest(t *testing.T, a *App) paymentStore {
	t.Helper()
	a.fleet.mu.Lock()
	defer a.fleet.mu.Unlock()
	store, err := a.fleet.loadPaymentStoreLocked()
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func mutatePaymentStoreForTest(t *testing.T, a *App, mutate func(*paymentStore)) {
	t.Helper()
	a.fleet.mu.Lock()
	defer a.fleet.mu.Unlock()
	store, err := a.fleet.loadPaymentStoreLocked()
	if err != nil {
		t.Fatal(err)
	}
	mutate(&store)
	if err = a.fleet.savePaymentStoreLocked(store); err != nil {
		t.Fatal(err)
	}
}

func planStoreForTest(t *testing.T, a *App) subscriptionPlanStore {
	t.Helper()
	a.fleet.mu.Lock()
	defer a.fleet.mu.Unlock()
	store, err := loadSubscriptionPlans(a.fleet.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func createPaymentTestPlan(t *testing.T, a *App, name, slug string) subscriptionPlanView {
	t.Helper()
	nodeID := addSubscriptionPlanNode(t, a, name, "vless")
	input := subscriptionPlanInput{
		Name: name + "-plan", Enabled: true, ResetPeriod: "never", Slug: slug,
		Members: []subscriptionPlanMember{{NodeID: nodeID, InboundID: "in", ClientID: "user"}},
	}
	return decodeSubscriptionPlanView(t, subscriptionPlanAdminRequest(t, a, http.MethodPost,
		"/private/api/fleet/plans", input, http.StatusOK))
}

func paymentPublicResponse(t *testing.T, a *App, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	return subscriptionPlanPublicRequest(t, a, method, path, payload, false)
}

func standardPaymentBody(channel string, amountFen *int64, amount, fingerprint, rawText string) []byte {
	payload := struct {
		Channel     string `json:"channel"`
		AmountFen   *int64 `json:"amountFen,omitempty"`
		Amount      string `json:"amount,omitempty"`
		Fingerprint string `json:"fingerprint,omitempty"`
		RawText     string `json:"rawText,omitempty"`
	}{
		Channel: channel, AmountFen: amountFen, Amount: amount,
		Fingerprint: fingerprint, RawText: rawText,
	}
	body, _ := json.Marshal(payload)
	return body
}

func paymentHMACSignatureForTest(secret string, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(timestamp + "."))
	_, _ = mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func sendSignedPaymentWebhook(t *testing.T, a *App, body []byte, secret string, timestamp time.Time) *httptest.ResponseRecorder {
	t.Helper()
	ts := timestamp.Unix()
	tsText := strconv.FormatInt(ts, 10)
	request := httptest.NewRequest(http.MethodPost, "/api/payments/webhook/personal", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-UP-Timestamp", tsText)
	request.Header.Set("X-UP-Signature", paymentHMACSignatureForTest(secret, tsText, body))
	response := httptest.NewRecorder()
	a.panelRoutes(false).ServeHTTP(response, request)
	return response
}

func sendSignedHeartbeat(t *testing.T, a *App, body []byte, secret string, timestamp time.Time) *httptest.ResponseRecorder {
	t.Helper()
	tsText := strconv.FormatInt(timestamp.Unix(), 10)
	request := httptest.NewRequest(http.MethodPost, "/api/payments/webhook/heartbeat", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-UP-Timestamp", tsText)
	request.Header.Set("X-UP-Signature", paymentHMACSignatureForTest(secret, tsText, body))
	response := httptest.NewRecorder()
	a.panelRoutes(false).ServeHTTP(response, request)
	return response
}

func TestPaymentDefaultsDisabledAndPublicIsolation(t *testing.T) {
	a := fleetTestApp(t)
	store := paymentStoreForTest(t, a)
	if store.Config.Enabled {
		t.Fatal("payment must default to disabled")
	}
	if len(store.Config.WebhookSecret) != 64 {
		t.Fatalf("webhook secret length = %d, want 64 hex chars", len(store.Config.WebhookSecret))
	}
	if _, err := hex.DecodeString(store.Config.WebhookSecret); err != nil {
		t.Fatalf("webhook secret is not hex: %v", err)
	}
	if store.Config.ListenerMode != "redroid-webhook" || store.Config.OrderTTLSeconds != 300 ||
		store.Config.MaxOffsetFen != 20 || !store.Config.AllowManualClaim || store.Config.HeartbeatTimeoutSec != 120 {
		t.Fatalf("unexpected payment defaults: %+v", store.Config)
	}
	if store.Config.Redroid.ContainerName != "unifiedproxy-redroid" ||
		store.Config.Redroid.AndroidImage != "redroid/redroid:12.0.0-latest" ||
		store.Config.Redroid.ListenerApp != "vmq" || store.Config.Redroid.AutoStart {
		t.Fatalf("unexpected Redroid defaults: %+v", store.Config.Redroid)
	}
	if len(store.Config.SKUs) != 2 ||
		store.Config.SKUs[0].ID != "reset-current" || store.Config.SKUs[0].PriceFen != 1000 || store.Config.SKUs[0].Action != "reset_traffic" ||
		store.Config.SKUs[1].ID != "add-100g" || store.Config.SKUs[1].PriceFen != 1500 || store.Config.SKUs[1].Action != "add_traffic" || store.Config.SKUs[1].AddTrafficGB != 100 {
		t.Fatalf("unexpected default SKUs: %+v", store.Config.SKUs)
	}
	mutatePaymentStoreForTest(t, a, func(store *paymentStore) {
		store.Config.AlipayEnabled = true
		store.Config.AlipayQRContent = "https://qr.alipay.com/disabled-secret-qr"
		store.Config.WechatEnabled = true
		store.Config.WechatQRContent = "wxp://disabled-secret-wechat"
	})
	createPaymentTestPlan(t, a, "hk", "disabled-plan")

	catalogResponse := paymentPublicResponse(t, a, http.MethodGet, subscriptionPortalPrefix+"disabled-plan/payment/catalog", nil)
	if catalogResponse.Code != http.StatusOK {
		t.Fatalf("disabled catalog status = %d: %s", catalogResponse.Code, catalogResponse.Body.String())
	}
	var catalog paymentCatalogResponse
	if err := json.Unmarshal(catalogResponse.Body.Bytes(), &catalog); err != nil {
		t.Fatal(err)
	}
	if catalog.Enabled || catalog.ListenerOnline || catalog.AllowManualClaim ||
		catalog.Channels.Alipay || catalog.Channels.Wechat || len(catalog.SKUs) != 0 || len(catalog.Orders) != 0 {
		t.Fatalf("disabled catalog exposed payment details: %+v", catalog)
	}
	for _, secret := range []string{
		store.Config.WebhookSecret,
		"https://qr.alipay.com/disabled-secret-qr",
		"wxp://disabled-secret-wechat",
		"webhookSecret",
		"qrContent",
	} {
		if strings.Contains(catalogResponse.Body.String(), secret) {
			t.Fatalf("disabled catalog leaked %q: %s", secret, catalogResponse.Body.String())
		}
	}

	createResponse := paymentPublicResponse(t, a, http.MethodPost, subscriptionPortalPrefix+"disabled-plan/payment/orders",
		paymentCreateOrderRequest{SKUID: "reset-current", Channel: "alipay"})
	if createResponse.Code != http.StatusForbidden || !strings.Contains(createResponse.Body.String(), "payment disabled") {
		t.Fatalf("disabled order creation was not rejected: %d %s", createResponse.Code, createResponse.Body.String())
	}

	a.manager.mu.Lock()
	a.manager.state.Settings.PanelPath = "/private/"
	a.manager.mu.Unlock()
	amountFen := int64(1000)
	body := standardPaymentBody("alipay", &amountFen, "", "disabled-fingerprint", "disabled")
	webhookResponse := sendSignedPaymentWebhook(t, a, body, store.Config.WebhookSecret, time.Now())
	if webhookResponse.Code != http.StatusForbidden || !strings.Contains(webhookResponse.Body.String(), "payment disabled") {
		t.Fatalf("disabled webhook was not rejected without panel path/login: %d %s", webhookResponse.Code, webhookResponse.Body.String())
	}
	store = paymentStoreForTest(t, a)
	if len(store.WebhookEvents) == 0 {
		t.Fatal("disabled webhook rejection was not audited")
	}
	lastEvent := store.WebhookEvents[len(store.WebhookEvents)-1]
	if lastEvent.Status != "rejected" || lastEvent.Detail != "payment disabled" {
		t.Fatalf("unexpected rejected webhook event: %+v", lastEvent)
	}
}

func TestPaymentOrderAllocationReuseAndIsolation(t *testing.T) {
	a := fleetTestApp(t)
	enablePaymentForTest(t, a, func(config *paymentConfig) {
		config.MaxOffsetFen = 20
	})
	planA := createPaymentTestPlan(t, a, "hk", "pay-a")
	planB := createPaymentTestPlan(t, a, "jp", "pay-b")

	type result struct {
		slug   string
		status int
		order  paymentOrderResponse
		body   string
	}
	results := make(chan result, 2)
	var wg sync.WaitGroup
	for _, slug := range []string{planA.Slug, planB.Slug} {
		wg.Add(1)
		go func(slug string) {
			defer wg.Done()
			payload, _ := json.Marshal(paymentCreateOrderRequest{SKUID: "reset-current", Channel: "alipay"})
			request := httptest.NewRequest(http.MethodPost, subscriptionPortalPrefix+slug+"/payment/orders", bytes.NewReader(payload))
			response := httptest.NewRecorder()
			a.subscriptionRoutes().ServeHTTP(response, request)
			var order paymentOrderResponse
			_ = json.Unmarshal(response.Body.Bytes(), &order)
			results <- result{slug: slug, status: response.Code, order: order, body: response.Body.String()}
		}(slug)
	}
	wg.Wait()
	close(results)
	ordersByPlan := map[string]paymentOrderResponse{}
	payable := map[int64]bool{}
	index := 0
	for item := range results {
		if item.status != http.StatusOK {
			t.Fatalf("concurrent order %d failed: %d %s", index, item.status, item.body)
		}
		if item.order.Status != "pending" || len(item.order.ConfirmCode) != 4 || item.order.QRContent == "" {
			t.Fatalf("invalid pending order response: %+v", item.order)
		}
		ordersByPlan[item.slug] = item.order
		payable[item.order.PayableFen] = true
		index++
	}
	if !payable[1000] || !payable[999] || len(payable) != 2 {
		t.Fatalf("collision allocation did not produce 1000 and 999: %+v", payable)
	}
	orderA, orderB := ordersByPlan[planA.Slug], ordersByPlan[planB.Slug]

	reused := paymentPublicResponse(t, a, http.MethodPost, subscriptionPortalPrefix+planA.Slug+"/payment/orders",
		paymentCreateOrderRequest{SKUID: "reset-current", Channel: "alipay"})
	if reused.Code != http.StatusOK {
		t.Fatalf("pending order reuse failed: %d %s", reused.Code, reused.Body.String())
	}
	var reusedOrder paymentOrderResponse
	if err := json.Unmarshal(reused.Body.Bytes(), &reusedOrder); err != nil {
		t.Fatal(err)
	}
	if reusedOrder.ID != orderA.ID || reusedOrder.PayableFen != orderA.PayableFen {
		t.Fatalf("same plan/sku/channel did not reuse order: old=%+v new=%+v", orderA, reusedOrder)
	}

	conflict := paymentPublicResponse(t, a, http.MethodPost, subscriptionPortalPrefix+planA.Slug+"/payment/orders",
		paymentCreateOrderRequest{SKUID: "add-100g", Channel: "alipay"})
	if conflict.Code != http.StatusConflict {
		t.Fatalf("second pending order for same plan was allowed: %d %s", conflict.Code, conflict.Body.String())
	}

	crossCustomer := paymentPublicResponse(t, a, http.MethodGet,
		subscriptionPortalPrefix+planA.Slug+"/payment/orders/"+orderB.ID, nil)
	if crossCustomer.Code != http.StatusNotFound {
		t.Fatalf("cross-plan order lookup status = %d, want 404: %s", crossCustomer.Code, crossCustomer.Body.String())
	}
	ownOrder := paymentPublicResponse(t, a, http.MethodGet,
		subscriptionPortalPrefix+planB.Slug+"/payment/orders/"+orderB.ID, nil)
	if ownOrder.Code != http.StatusOK {
		t.Fatalf("own order lookup failed: %d %s", ownOrder.Code, ownOrder.Body.String())
	}
	legacyToken := subscriptionPlanTokenFromPageURL(planA.PageURL)
	legacyOrder := paymentPublicResponse(t, a, http.MethodGet,
		subscriptionPlanPrefix+legacyToken+"/payment/orders/"+orderA.ID, nil)
	if legacyOrder.Code != http.StatusOK {
		t.Fatalf("legacy payment order path failed: %d %s", legacyOrder.Code, legacyOrder.Body.String())
	}
}

func TestPaymentDecimalFenParsing(t *testing.T) {
	valid := map[string]int64{
		"10":    1000,
		"9.99":  999,
		"0.01":  1,
		"10.00": 1000,
		"9.9":   990,
		"0":     0,
	}
	for input, want := range valid {
		got, err := parsePaymentDecimalFen(input)
		if err != nil || got != want {
			t.Fatalf("parsePaymentDecimalFen(%q) = %d, %v; want %d", input, got, err, want)
		}
	}
	for _, input := range []string{"", "-1", "+1", "1.234", "abc", ".99", "9.", "1e2"} {
		if got, err := parsePaymentDecimalFen(input); err == nil {
			t.Fatalf("parsePaymentDecimalFen(%q) unexpectedly returned %d", input, got)
		}
	}
}

func TestPaymentConfigUpdatePreservesOmittedDefaults(t *testing.T) {
	a := fleetTestApp(t)
	original := getPaymentConfigForTest(t, a).paymentConfig
	response := subscriptionPlanAdminRequest(t, a, http.MethodPut, "/private/api/fleet/payments/config", map[string]any{
		"enabled": true, "alipayEnabled": true, "alipayQRContent": "https://qr.alipay.com/partial",
	}, http.StatusOK)
	updated := decodePaymentAdminData[paymentConfigResponse](t, response).paymentConfig
	if !updated.Enabled || !updated.AlipayEnabled || updated.WebhookSecret != original.WebhookSecret ||
		len(updated.SKUs) != 2 || updated.MaxOffsetFen != 20 || !updated.AllowManualClaim ||
		updated.Redroid.ContainerName != "unifiedproxy-redroid" || updated.OrderTTLSeconds != 300 ||
		updated.HeartbeatTimeoutSec != 120 {
		t.Fatalf("partial payment config update did not preserve defaults: %+v", updated)
	}
	response = subscriptionPlanAdminRequest(t, a, http.MethodPut, "/private/api/fleet/payments/config", map[string]any{
		"allowManualClaim": false, "maxOffsetFen": 0, "skus": []paymentSKU{},
	}, http.StatusOK)
	updated = decodePaymentAdminData[paymentConfigResponse](t, response).paymentConfig
	if updated.AllowManualClaim || updated.MaxOffsetFen != 0 || len(updated.SKUs) != 0 ||
		!updated.Enabled || updated.WebhookSecret != original.WebhookSecret {
		t.Fatalf("explicit zero/false payment config update was not honored: %+v", updated)
	}
	bad := original
	bad.SKUs = []paymentSKU{{ID: "bad", Name: "bad", Enabled: true, PriceFen: 0, Action: "reset_traffic"}}
	subscriptionPlanAdminRequest(t, a, http.MethodPut, "/private/api/fleet/payments/config", bad, http.StatusBadRequest)
}

func TestPaymentSKUPlanFiltering(t *testing.T) {
	a := fleetTestApp(t)
	createPaymentTestPlan(t, a, "hk", "filter-a")
	planB := createPaymentTestPlan(t, a, "jp", "filter-b")
	config := getPaymentConfigForTest(t, a).paymentConfig
	config.Enabled = true
	config.AlipayEnabled = true
	config.AlipayQRContent = "https://qr.alipay.com/filter"
	config.SKUs = []paymentSKU{
		{ID: "reset-current", Name: "all plans", Enabled: true, PriceFen: 1000, Action: "reset_traffic"},
		{ID: "plan-b-only", Name: "plan b only", Enabled: true, PriceFen: 1200, Action: "reset_traffic", PlanIDs: []string{planB.ID}},
		{ID: "disabled", Name: "disabled", Enabled: false, PriceFen: 1300, Action: "reset_traffic"},
	}
	updatePaymentConfigForTest(t, a, config)

	catalogA := paymentPublicResponse(t, a, http.MethodGet, subscriptionPortalPrefix+"filter-a/payment/catalog", nil)
	var viewA paymentCatalogResponse
	if err := json.Unmarshal(catalogA.Body.Bytes(), &viewA); err != nil {
		t.Fatal(err)
	}
	if len(viewA.SKUs) != 1 || viewA.SKUs[0].ID != "reset-current" {
		t.Fatalf("plan A SKU filtering mismatch: %+v", viewA.SKUs)
	}
	catalogB := paymentPublicResponse(t, a, http.MethodGet, subscriptionPortalPrefix+"filter-b/payment/catalog", nil)
	var viewB paymentCatalogResponse
	if err := json.Unmarshal(catalogB.Body.Bytes(), &viewB); err != nil {
		t.Fatal(err)
	}
	if len(viewB.SKUs) != 2 || viewB.SKUs[0].ID != "reset-current" || viewB.SKUs[1].ID != "plan-b-only" {
		t.Fatalf("plan B SKU filtering mismatch: %+v", viewB.SKUs)
	}
	rejected := paymentPublicResponse(t, a, http.MethodPost, subscriptionPortalPrefix+"filter-a/payment/orders",
		paymentCreateOrderRequest{SKUID: "plan-b-only", Channel: "alipay"})
	if rejected.Code != http.StatusBadRequest {
		t.Fatalf("inapplicable SKU was accepted for plan A: %d %s", rejected.Code, rejected.Body.String())
	}
	accepted := paymentPublicResponse(t, a, http.MethodPost, subscriptionPortalPrefix+"filter-b/payment/orders",
		paymentCreateOrderRequest{SKUID: "plan-b-only", Channel: "alipay"})
	if accepted.Code != http.StatusOK {
		t.Fatalf("applicable SKU was rejected for plan B: %d %s", accepted.Code, accepted.Body.String())
	}
}

func reportPaymentNodeTraffic(t *testing.T, a *App, nodeID string, up, down uint64, now time.Time) {
	t.Helper()
	if err := a.fleet.store.UpdateStatus(nodeID, fleet.Status{Traffic: map[string]fleet.Usage{"in:user": {
		Up: up, Down: down, AllTimeUp: up, AllTimeDown: down,
	}}}); err != nil {
		t.Fatal(err)
	}
	reconcileSubscriptionPlansForTest(t, a, now)
}

func paymentPlanByIDForTest(t *testing.T, a *App, id string) subscriptionPlan {
	t.Helper()
	store := planStoreForTest(t, a)
	for _, plan := range store.Plans {
		if plan.ID == id {
			return plan
		}
	}
	t.Fatalf("plan %s not found", id)
	return subscriptionPlan{}
}

func TestPaymentWebhookHMACFulfillmentAndIdempotency(t *testing.T) {
	a := fleetTestApp(t)
	now := a.subscriptionPlanTime()
	nodeID := addSubscriptionPlanNode(t, a, "hk", "vless")
	reportPaymentNodeTraffic(t, a, nodeID, 100, 0, now)
	input := subscriptionPlanInput{
		Name: "paid-plan", Enabled: true, TrafficLimit: 100, ResetPeriod: "never", Slug: "paid-plan",
		Members: []subscriptionPlanMember{{NodeID: nodeID, InboundID: "in", ClientID: "user"}},
	}
	created := decodeSubscriptionPlanView(t, subscriptionPlanAdminRequest(t, a, http.MethodPost,
		"/private/api/fleet/plans", input, http.StatusOK))
	reportPaymentNodeTraffic(t, a, nodeID, 200, 50, now.Add(time.Second))
	if !paymentPlanByIDForTest(t, a, created.ID).suspended(now.Add(time.Second)) {
		t.Fatal("plan should be suspended after exceeding traffic quota")
	}
	if strings.Contains(a.fleet.store.Node(nodeID).Desired.MihomoYAML, "port: 20000") {
		t.Fatal("suspended plan listener was not removed from node YAML")
	}

	config := enablePaymentForTest(t, a, func(config *paymentConfig) {
		config.MaxOffsetFen = 20
		config.SKUs = []paymentSKU{
			{ID: "reset-current", Name: "重置本期流量", Enabled: true, PriceFen: 1000, Action: "reset_traffic"},
			{ID: "add-100g", Name: "叠加 100GB", Enabled: true, PriceFen: 1500, Action: "add_traffic", AddTrafficGB: 100},
			{ID: "extend-reset", Name: "续期并重置", Enabled: true, PriceFen: 2000, Action: "extend_and_reset", ExtendDays: 30},
			{ID: "reset-999", Name: "9.99 重置", Enabled: true, PriceFen: 999, Action: "reset_traffic"},
		}
	})
	secret := config.WebhookSecret

	order := decodePaymentPublicOrder(t, paymentPublicResponse(t, a, http.MethodPost,
		subscriptionPortalPrefix+"paid-plan/payment/orders", paymentCreateOrderRequest{SKUID: "reset-current", Channel: "alipay"}))
	if order.PayableFen != 1000 || order.QRContent != config.AlipayQRContent {
		t.Fatalf("unexpected created order: %+v", order)
	}
	resetAmount := int64(1000)
	resetBody := standardPaymentBody("alipay", &resetAmount, "", "fp-reset-1", "alipay 10.00 tail 1234")
	if response := sendSignedPaymentWebhook(t, a, resetBody, "wrong-secret", time.Now()); response.Code != http.StatusUnauthorized {
		t.Fatalf("wrong webhook signature status = %d: %s", response.Code, response.Body.String())
	}
	if response := sendSignedPaymentWebhook(t, a, resetBody, secret, time.Now().Add(-10*time.Minute)); response.Code != http.StatusUnauthorized {
		t.Fatalf("expired webhook timestamp status = %d: %s", response.Code, response.Body.String())
	}
	if failedPlan := paymentPlanByIDForTest(t, a, created.ID); failedPlan.Uploaded != 100 || failedPlan.Downloaded != 50 {
		t.Fatalf("invalid webhooks changed plan usage: %+v", failedPlan)
	}

	response := sendSignedPaymentWebhook(t, a, resetBody, secret, time.Now())
	if response.Code != http.StatusOK {
		t.Fatalf("valid webhook failed: %d %s", response.Code, response.Body.String())
	}
	var webhook paymentWebhookResponse
	if err := json.Unmarshal(response.Body.Bytes(), &webhook); err != nil {
		t.Fatal(err)
	}
	if !webhook.OK || webhook.Status != "matched" || webhook.OrderID != order.ID {
		t.Fatalf("unexpected webhook response: %+v", webhook)
	}
	plan := paymentPlanByIDForTest(t, a, created.ID)
	if plan.Uploaded != 0 || plan.Downloaded != 0 || plan.suspended(time.Now()) {
		t.Fatalf("reset_traffic fulfillment did not restore plan: %+v", plan)
	}
	if !strings.Contains(a.fleet.store.Node(nodeID).Desired.MihomoYAML, "port: 20000") {
		t.Fatal("fulfillment did not immediately republish the unblocked node listener")
	}
	paymentStore := paymentStoreForTest(t, a)
	orderIndex := findPaymentOrderIndex(&paymentStore, order.ID)
	if orderIndex < 0 || paymentStore.Orders[orderIndex].Status != "fulfilled" ||
		paymentStore.Orders[orderIndex].ExternalFingerprint != "fp-reset-1" ||
		paymentStore.Orders[orderIndex].PaidAt == "" || paymentStore.Orders[orderIndex].FulfilledAt == "" ||
		paymentStore.Orders[orderIndex].FulfillmentSummary == "" {
		t.Fatalf("order was not fulfilled atomically: %+v", paymentStore.Orders[orderIndex])
	}

	reportPaymentNodeTraffic(t, a, nodeID, 210, 60, time.Now().Add(time.Second))
	if paymentPlanByIDForTest(t, a, created.ID).Uploaded != 10 {
		t.Fatal("new traffic after fulfillment was not accounted")
	}
	duplicate := sendSignedPaymentWebhook(t, a, resetBody, secret, time.Now())
	if duplicate.Code != http.StatusOK {
		t.Fatalf("duplicate webhook failed: %d %s", duplicate.Code, duplicate.Body.String())
	}
	if err := json.Unmarshal(duplicate.Body.Bytes(), &webhook); err != nil || webhook.Status != "duplicate" {
		t.Fatalf("duplicate fingerprint was not idempotent: %v %s", err, duplicate.Body.String())
	}
	if plan = paymentPlanByIDForTest(t, a, created.ID); plan.Uploaded != 10 || plan.Downloaded != 10 {
		t.Fatalf("duplicate webhook repeated fulfillment: %+v", plan)
	}

	// add_traffic
	addOrder := decodePaymentPublicOrder(t, paymentPublicResponse(t, a, http.MethodPost,
		subscriptionPortalPrefix+"paid-plan/payment/orders", paymentCreateOrderRequest{SKUID: "add-100g", Channel: "alipay"}))
	addAmount := int64(1500)
	addBody := standardPaymentBody("alipay", &addAmount, "", "fp-add-1", "add 100g")
	addResponse := sendSignedPaymentWebhook(t, a, addBody, secret, time.Now())
	if addResponse.Code != http.StatusOK {
		t.Fatalf("add_traffic webhook failed: %d %s", addResponse.Code, addResponse.Body.String())
	}
	plan = paymentPlanByIDForTest(t, a, created.ID)
	wantLimit := uint64(100 + 100*1073741824)
	if plan.TrafficLimit != wantLimit {
		t.Fatalf("add_traffic limit = %d, want %d", plan.TrafficLimit, wantLimit)
	}
	addDuplicate := sendSignedPaymentWebhook(t, a, addBody, secret, time.Now())
	if addDuplicate.Code != http.StatusOK {
		t.Fatalf("duplicate add webhook failed: %d", addDuplicate.Code)
	}
	if plan = paymentPlanByIDForTest(t, a, created.ID); plan.TrafficLimit != wantLimit {
		t.Fatalf("duplicate add_traffic webhook doubled quota: %d", plan.TrafficLimit)
	}
	if addOrder.ID == "" {
		t.Fatal("add_traffic order missing id")
	}

	// extend_and_reset after the plan expires and has recorded traffic.
	a.fleet.mu.Lock()
	planStore, err := loadSubscriptionPlans(a.fleet.dataDir)
	if err != nil {
		a.fleet.mu.Unlock()
		t.Fatal(err)
	}
	planIndex := -1
	for index := range planStore.Plans {
		if planStore.Plans[index].ID == created.ID {
			planIndex = index
			break
		}
	}
	if planIndex < 0 {
		a.fleet.mu.Unlock()
		t.Fatal("plan missing from store")
	}
	planStore.Plans[planIndex].ExpiryTime = time.Now().Add(-24 * time.Hour).UnixMilli()
	planStore.Plans[planIndex].Uploaded = 80
	planStore.Plans[planIndex].Downloaded = 90
	err = a.fleet.saveSubscriptionPlans(planStore)
	a.fleet.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	reconcileSubscriptionPlansForTest(t, a, time.Now())
	if !paymentPlanByIDForTest(t, a, created.ID).suspended(time.Now()) {
		t.Fatal("expired plan was not suspended before extend_and_reset")
	}
	extendOrder := decodePaymentPublicOrder(t, paymentPublicResponse(t, a, http.MethodPost,
		subscriptionPortalPrefix+"paid-plan/payment/orders", paymentCreateOrderRequest{SKUID: "extend-reset", Channel: "alipay"}))
	extendAmount := int64(2000)
	extendBody := standardPaymentBody("alipay", &extendAmount, "", "fp-extend-1", "extend and reset")
	extendResponse := sendSignedPaymentWebhook(t, a, extendBody, secret, time.Now())
	if extendResponse.Code != http.StatusOK {
		t.Fatalf("extend_and_reset webhook failed: %d %s", extendResponse.Code, extendResponse.Body.String())
	}
	plan = paymentPlanByIDForTest(t, a, created.ID)
	if plan.Uploaded != 0 || plan.Downloaded != 0 || plan.suspended(time.Now()) {
		t.Fatalf("extend_and_reset did not reset traffic and restore plan: %+v", plan)
	}
	minExpiry := time.Now().Add(29 * 24 * time.Hour).UnixMilli()
	maxExpiry := time.Now().Add(31 * 24 * time.Hour).UnixMilli()
	if plan.ExpiryTime < minExpiry || plan.ExpiryTime > maxExpiry {
		t.Fatalf("extend_and_reset expiry = %d, want 30 days from now", plan.ExpiryTime)
	}
	extendedAt := plan.ExpiryTime
	if !strings.Contains(a.fleet.store.Node(nodeID).Desired.MihomoYAML, "port: 20000") {
		t.Fatal("extend_and_reset did not restore node listener")
	}
	extendDuplicate := sendSignedPaymentWebhook(t, a, extendBody, secret, time.Now())
	if extendDuplicate.Code != http.StatusOK {
		t.Fatalf("duplicate extend webhook failed: %d", extendDuplicate.Code)
	}
	if after := paymentPlanByIDForTest(t, a, created.ID).ExpiryTime; after != extendedAt {
		t.Fatalf("duplicate extend_and_reset changed expiry: before=%d after=%d", extendedAt, after)
	}
	if extendOrder.ID == "" {
		t.Fatal("extend_and_reset order missing id")
	}

	// amount as exact decimal string "9.99" without amountFen.
	decOrder := decodePaymentPublicOrder(t, paymentPublicResponse(t, a, http.MethodPost,
		subscriptionPortalPrefix+"paid-plan/payment/orders", paymentCreateOrderRequest{SKUID: "reset-999", Channel: "alipay"}))
	if decOrder.PayableFen != 999 {
		t.Fatalf("9.99 decimal order payable = %d", decOrder.PayableFen)
	}
	decBody := standardPaymentBody("alipay", nil, "9.99", "fp-decimal-1", "decimal amount")
	decResponse := sendSignedPaymentWebhook(t, a, decBody, secret, time.Now())
	if decResponse.Code != http.StatusOK || !strings.Contains(decResponse.Body.String(), `"status":"matched"`) {
		t.Fatalf("decimal string amount webhook failed: %d %s", decResponse.Code, decResponse.Body.String())
	}
	paymentStore = paymentStoreForTest(t, a)
	idx := findPaymentOrderIndex(&paymentStore, decOrder.ID)
	if idx < 0 {
		t.Fatal("decimal string amount order missing")
	}
	if paymentStore.Orders[idx].Status != "fulfilled" {
		t.Fatalf("decimal string amount order was not fulfilled: %+v", paymentStore.Orders[idx])
	}
}

func decodePaymentPublicOrder(t *testing.T, response *httptest.ResponseRecorder) paymentOrderResponse {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("order request failed: %d %s", response.Code, response.Body.String())
	}
	var order paymentOrderResponse
	if err := json.Unmarshal(response.Body.Bytes(), &order); err != nil {
		t.Fatalf("decode payment order: %v: %s", err, response.Body.String())
	}
	return order
}

func TestPaymentVMQWebhookCompatibility(t *testing.T) {
	a := fleetTestApp(t)
	config := enablePaymentForTest(t, a, nil)
	createPaymentTestPlan(t, a, "vmq", "vmq-plan")
	order := decodePaymentPublicOrder(t, paymentPublicResponse(t, a, http.MethodPost,
		subscriptionPortalPrefix+"vmq-plan/payment/orders", paymentCreateOrderRequest{SKUID: "reset-current", Channel: "wechat"}))

	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	digest := sha256.Sum256([]byte("1" + "10.00" + timestamp + config.WebhookSecret))
	form := url.Values{
		"type": {"1"}, "price": {"10.00"}, "t": {timestamp}, "sign": {hex.EncodeToString(digest[:])},
	}.Encode()
	request := httptest.NewRequest(http.MethodPost, "/api/payments/webhook/personal", strings.NewReader(form))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	a.panelRoutes(false).ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"status":"matched"`) {
		t.Fatalf("VMQ sha256 webhook failed: %d %s", response.Code, response.Body.String())
	}
	store := paymentStoreForTest(t, a)
	index := findPaymentOrderIndex(&store, order.ID)
	if index < 0 {
		t.Fatal("VMQ order missing")
	}
	if store.Orders[index].Status != "fulfilled" {
		t.Fatalf("VMQ webhook did not fulfill order: %+v", store.Orders[index])
	}

	second := decodePaymentPublicOrder(t, paymentPublicResponse(t, a, http.MethodPost,
		subscriptionPortalPrefix+"vmq-plan/payment/orders", paymentCreateOrderRequest{SKUID: "add-100g", Channel: "wechat"}))
	timestampMillis := strconv.FormatInt(time.Now().UnixMilli(), 10)
	mac := hmac.New(sha256.New, []byte(config.WebhookSecret))
	_, _ = mac.Write([]byte("1" + "15.00" + timestampMillis))
	form = url.Values{
		"type": {"1"}, "price": {"15.00"}, "t": {timestampMillis},
		"sign": {"hmac-sha256:" + hex.EncodeToString(mac.Sum(nil))},
	}.Encode()
	request = httptest.NewRequest(http.MethodPost, "/api/payments/webhook/personal", strings.NewReader(form))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response = httptest.NewRecorder()
	a.panelRoutes(false).ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"status":"matched"`) {
		t.Fatalf("VMQ HMAC webhook failed: %d %s", response.Code, response.Body.String())
	}
	store = paymentStoreForTest(t, a)
	index = findPaymentOrderIndex(&store, second.ID)
	if index < 0 {
		t.Fatal("VMQ HMAC order missing")
	}
	if store.Orders[index].Status != "fulfilled" {
		t.Fatalf("VMQ HMAC webhook did not fulfill order: %+v", store.Orders[index])
	}
}

func createSuspendedPaymentPlanForTest(t *testing.T, a *App, nodeName, slug string, now time.Time) (subscriptionPlanView, string) {
	t.Helper()
	nodeID := addSubscriptionPlanNode(t, a, nodeName, "vless")
	reportPaymentNodeTraffic(t, a, nodeID, 100, 0, now)
	input := subscriptionPlanInput{
		Name: slug + "-plan", Enabled: true, TrafficLimit: 100, ResetPeriod: "never", Slug: slug,
		Members: []subscriptionPlanMember{{NodeID: nodeID, InboundID: "in", ClientID: "user"}},
	}
	created := decodeSubscriptionPlanView(t, subscriptionPlanAdminRequest(t, a, http.MethodPost,
		"/private/api/fleet/plans", input, http.StatusOK))
	reportPaymentNodeTraffic(t, a, nodeID, 200, 50, now.Add(time.Second))
	if !paymentPlanByIDForTest(t, a, created.ID).suspended(now.Add(time.Second)) {
		t.Fatalf("plan %s was not suspended after quota exhaustion", created.ID)
	}
	return created, nodeID
}

func paymentAdminOrdersForTest(t *testing.T, a *App) paymentOrdersResponse {
	t.Helper()
	response := subscriptionPlanAdminRequest(t, a, http.MethodGet, "/private/api/fleet/payments/orders", nil, http.StatusOK)
	return decodePaymentAdminData[paymentOrdersResponse](t, response)
}

func TestPaymentHeartbeatClaimApproveSimulateAndTemplate(t *testing.T) {
	a := fleetTestApp(t)
	now := a.subscriptionPlanTime()
	config := enablePaymentForTest(t, a, nil)
	secret := config.WebhookSecret

	planA, nodeA := createSuspendedPaymentPlanForTest(t, a, "hk", "paid-a", now)

	// Heartbeat works outside PanelPath, without a panel login cookie.
	a.manager.mu.Lock()
	a.manager.state.Settings.PanelPath = "/private/"
	a.manager.mu.Unlock()
	heartbeatBody := []byte(`{"deviceName":"Redroid NAS","appVersion":"vmq-1.2"}`)
	heartbeat := sendSignedHeartbeat(t, a, heartbeatBody, secret, time.Now())
	a.manager.mu.Lock()
	a.manager.state.Settings.PanelPath = "/"
	a.manager.mu.Unlock()
	if heartbeat.Code != http.StatusOK || !strings.Contains(heartbeat.Body.String(), `"online":true`) {
		t.Fatalf("heartbeat failed: %d %s", heartbeat.Code, heartbeat.Body.String())
	}
	adminOrders := paymentAdminOrdersForTest(t, a)
	if !adminOrders.Listener.Online || adminOrders.Listener.DeviceName != "Redroid NAS" ||
		adminOrders.Listener.AppVersion != "vmq-1.2" || adminOrders.Listener.LastHeartbeatAt == "" ||
		adminOrders.Listener.LastIP == "" {
		t.Fatalf("listener heartbeat state mismatch: %+v", adminOrders.Listener)
	}

	// Rotating the secret invalidates the old signature immediately.
	rotatedResponse := subscriptionPlanAdminRequest(t, a, http.MethodPost, "/private/api/fleet/payments/rotate-secret", nil, http.StatusOK)
	rotated := decodePaymentAdminData[paymentConfigResponse](t, rotatedResponse)
	if rotated.WebhookSecret == secret || len(rotated.WebhookSecret) != 64 {
		t.Fatalf("secret rotation failed: old=%s new=%s", secret, rotated.WebhookSecret)
	}
	if response := sendSignedHeartbeat(t, a, heartbeatBody, secret, time.Now()); response.Code != http.StatusUnauthorized {
		t.Fatalf("old secret heartbeat status = %d, want 401", response.Code)
	}
	secret = rotated.WebhookSecret
	if response := sendSignedHeartbeat(t, a, heartbeatBody, secret, time.Now()); response.Code != http.StatusOK {
		t.Fatalf("new secret heartbeat failed: %d %s", response.Code, response.Body.String())
	}

	// Offline is computed dynamically from HeartbeatTimeoutSec.
	configResponse := getPaymentConfigForTest(t, a)
	config = configResponse.paymentConfig
	config.HeartbeatTimeoutSec = 1
	config = updatePaymentConfigForTest(t, a, config).paymentConfig
	mutatePaymentStoreForTest(t, a, func(store *paymentStore) {
		store.Listener.LastHeartbeatAt = time.Now().Add(-2 * time.Second).Format(time.RFC3339)
		store.Listener.Online = true
	})
	if adminOrders = paymentAdminOrdersForTest(t, a); adminOrders.Listener.Online {
		t.Fatalf("expired heartbeat still reported online: %+v", adminOrders.Listener)
	}
	catalog := paymentPublicResponse(t, a, http.MethodGet, subscriptionPortalPrefix+planA.Slug+"/payment/catalog", nil)
	if catalog.Code != http.StatusOK {
		t.Fatalf("enabled catalog failed: %d %s", catalog.Code, catalog.Body.String())
	}
	var catalogView paymentCatalogResponse
	if err := json.Unmarshal(catalog.Body.Bytes(), &catalogView); err != nil {
		t.Fatal(err)
	}
	if !catalogView.Enabled || catalogView.ListenerOnline {
		t.Fatalf("catalog listener online state mismatch: %+v", catalogView)
	}
	for _, secretValue := range []string{secret, config.AlipayQRContent, config.WechatQRContent, "webhookSecret", "qrContent", "redroidTemplate"} {
		if strings.Contains(catalog.Body.String(), secretValue) {
			t.Fatalf("enabled catalog leaked %q", secretValue)
		}
	}

	// Manual claim + admin approval.
	orderA := decodePaymentPublicOrder(t, paymentPublicResponse(t, a, http.MethodPost,
		subscriptionPortalPrefix+"paid-a/payment/orders", paymentCreateOrderRequest{SKUID: "reset-current", Channel: "alipay"}))
	config = getPaymentConfigForTest(t, a).paymentConfig
	config.HeartbeatTimeoutSec = 120
	config.AllowManualClaim = false
	config = updatePaymentConfigForTest(t, a, config).paymentConfig
	claimPath := subscriptionPortalPrefix + "paid-a/payment/orders/" + orderA.ID + "/claim"
	if response := paymentPublicResponse(t, a, http.MethodPost, claimPath, paymentClaimRequest{Note: "paid 12:30 tail 1234"}); response.Code != http.StatusForbidden {
		t.Fatalf("claim was allowed while AllowManualClaim=false: %d %s", response.Code, response.Body.String())
	}
	config.AllowManualClaim = true
	config = updatePaymentConfigForTest(t, a, config).paymentConfig
	mutatePaymentStoreForTest(t, a, func(store *paymentStore) {
		index := findPaymentOrderIndex(store, orderA.ID)
		if index >= 0 {
			store.Orders[index].ExpiresAt = time.Now().Add(-time.Second).Format(time.RFC3339)
		}
	})
	claimResponse := paymentPublicResponse(t, a, http.MethodPost, claimPath, paymentClaimRequest{Note: "paid 12:30 tail 1234"})
	if claimResponse.Code != http.StatusOK {
		t.Fatalf("just-expired claim failed: %d %s", claimResponse.Code, claimResponse.Body.String())
	}
	var claimed paymentOrderResponse
	if err := json.Unmarshal(claimResponse.Body.Bytes(), &claimed); err != nil {
		t.Fatal(err)
	}
	if claimed.Status != "manual_review" || claimed.Note != "paid 12:30 tail 1234" {
		t.Fatalf("claim result mismatch: %+v", claimed)
	}
	approveResponse := subscriptionPlanAdminRequest(t, a, http.MethodPost,
		"/private/api/fleet/payments/orders/"+orderA.ID+"/approve", nil, http.StatusOK)
	approved := decodePaymentAdminData[paymentOrder](t, approveResponse)
	if approved.Status != "fulfilled" || approved.FulfillmentSummary == "" {
		t.Fatalf("manual approve did not fulfill order: %+v", approved)
	}
	plan := paymentPlanByIDForTest(t, a, planA.ID)
	if plan.Uploaded != 0 || plan.Downloaded != 0 || plan.suspended(time.Now()) {
		t.Fatalf("manual approve did not restore plan: %+v", plan)
	}
	if !strings.Contains(a.fleet.store.Node(nodeA).Desired.MihomoYAML, "port: 20000") {
		t.Fatal("manual approve did not immediately republish node")
	}
	reportPaymentNodeTraffic(t, a, nodeA, 210, 60, time.Now().Add(time.Second))
	if plan = paymentPlanByIDForTest(t, a, planA.ID); plan.Uploaded != 10 {
		t.Fatalf("post-approval traffic accounting mismatch: %+v", plan)
	}
	if response := subscriptionPlanAdminRequest(t, a, http.MethodPost,
		"/private/api/fleet/payments/orders/"+orderA.ID+"/approve", nil, http.StatusOK); response.Code != http.StatusOK {
		t.Fatalf("idempotent approve failed: %d", response.Code)
	}
	if plan = paymentPlanByIDForTest(t, a, planA.ID); plan.Uploaded != 10 || plan.Downloaded != 10 {
		t.Fatalf("idempotent approve repeated reset: %+v", plan)
	}

	// Admin test-simulate by orderId and by channel + amountFen.
	planB, nodeB := createSuspendedPaymentPlanForTest(t, a, "jp", "paid-b", now)
	orderB := decodePaymentPublicOrder(t, paymentPublicResponse(t, a, http.MethodPost,
		subscriptionPortalPrefix+"paid-b/payment/orders", paymentCreateOrderRequest{SKUID: "reset-current", Channel: "alipay"}))
	simulateResponse := subscriptionPlanAdminRequest(t, a, http.MethodPost, "/private/api/fleet/payments/test-simulate",
		paymentTestSimulateRequest{OrderID: orderB.ID}, http.StatusOK)
	simulated := decodePaymentAdminData[map[string]any](t, simulateResponse)
	if simulated["status"] != "matched" || simulated["orderId"] != orderB.ID {
		t.Fatalf("test-simulate by orderId mismatch: %+v", simulated)
	}
	if plan = paymentPlanByIDForTest(t, a, planB.ID); plan.Uploaded != 0 || plan.suspended(time.Now()) {
		t.Fatalf("test-simulate did not restore plan: %+v", plan)
	}
	if !strings.Contains(a.fleet.store.Node(nodeB).Desired.MihomoYAML, "port: 20000") {
		t.Fatal("test-simulate did not immediately republish node")
	}
	simulateAgain := subscriptionPlanAdminRequest(t, a, http.MethodPost, "/private/api/fleet/payments/test-simulate",
		paymentTestSimulateRequest{OrderID: orderB.ID}, http.StatusOK)
	if duplicated := decodePaymentAdminData[map[string]any](t, simulateAgain); duplicated["status"] != "duplicate" {
		t.Fatalf("repeated test-simulate was not idempotent: %+v", duplicated)
	}

	planC, _ := createSuspendedPaymentPlanForTest(t, a, "sg", "paid-c", now)
	orderC := decodePaymentPublicOrder(t, paymentPublicResponse(t, a, http.MethodPost,
		subscriptionPortalPrefix+"paid-c/payment/orders", paymentCreateOrderRequest{SKUID: "reset-current", Channel: "alipay"}))
	simulateByAmount := subscriptionPlanAdminRequest(t, a, http.MethodPost, "/private/api/fleet/payments/test-simulate",
		paymentTestSimulateRequest{Channel: "alipay", AmountFen: &orderC.PayableFen}, http.StatusOK)
	if result := decodePaymentAdminData[map[string]any](t, simulateByAmount); result["status"] != "matched" || result["orderId"] != orderC.ID {
		t.Fatalf("test-simulate by channel/amount mismatch: %+v", result)
	}
	if plan = paymentPlanByIDForTest(t, a, planC.ID); plan.Uploaded != 0 || plan.suspended(time.Now()) {
		t.Fatalf("channel/amount simulation did not restore plan: %+v", plan)
	}

	// Cancel lifecycle.
	cancelOrder := decodePaymentPublicOrder(t, paymentPublicResponse(t, a, http.MethodPost,
		subscriptionPortalPrefix+"paid-c/payment/orders", paymentCreateOrderRequest{SKUID: "add-100g", Channel: "alipay"}))
	cancelResponse := subscriptionPlanAdminRequest(t, a, http.MethodPost,
		"/private/api/fleet/payments/orders/"+cancelOrder.ID+"/cancel", nil, http.StatusOK)
	cancelled := decodePaymentAdminData[paymentOrder](t, cancelResponse)
	if cancelled.Status != "cancelled" {
		t.Fatalf("cancel did not mark order cancelled: %+v", cancelled)
	}
	subscriptionPlanAdminRequest(t, a, http.MethodPost,
		"/private/api/fleet/payments/orders/"+cancelOrder.ID+"/approve", nil, http.StatusConflict)

	// Admin orders view returns recent orders, dynamic listener and webhook logs.
	adminOrders = paymentAdminOrdersForTest(t, a)
	if len(adminOrders.Orders) == 0 || len(adminOrders.WebhookEvents) == 0 {
		t.Fatalf("admin orders view missing history: %+v", adminOrders)
	}

	// NAS Redroid template is generated as text only and never enables AutoStart.
	config = getPaymentConfigForTest(t, a).paymentConfig
	config.Redroid = paymentRedroidTemplate{
		NASHost:           "192.168.1.10",
		ContainerName:     "my-redroid",
		AndroidImage:      "redroid/redroid:13.0.0-latest",
		ListenerApp:       "macrodroid",
		PublicWebhookBase: "https://proxy.example.com/",
		AutoStart:         true,
	}
	updated := updatePaymentConfigForTest(t, a, config)
	if updated.Redroid.AutoStart {
		t.Fatal("Redroid AutoStart must stay false")
	}
	template := updated.RedroidTemplate
	for _, expected := range []string{
		"Generated text only", "services:", "my-redroid", "redroid/redroid:13.0.0-latest",
		"https://proxy.example.com/api/payments/webhook/personal",
		"https://proxy.example.com/api/payments/webhook/heartbeat",
		"macrodroid", `UNIFIEDPROXY_REDROID_AUTOSTART: "false"`, "192.168.1.10",
	} {
		if !strings.Contains(template, expected) {
			t.Fatalf("Redroid template missing %q:\n%s", expected, template)
		}
	}
	if strings.Contains(template, secret) || strings.Contains(template, updated.WebhookSecret) {
		t.Fatal("Redroid template must not embed the webhook secret")
	}
	if again := getPaymentConfigForTest(t, a); again.RedroidTemplate != template {
		t.Fatal("Redroid template is not deterministic")
	}
}
