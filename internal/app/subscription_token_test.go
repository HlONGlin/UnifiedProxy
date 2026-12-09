package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSubscriptionTokenUnknownUserKeepsPanelAvailable(t *testing.T) {
	state := defaultState()
	state.Settings.Language = "en"
	a := &App{manager: &CoreManager{state: state}, session: "test-session"}
	handler := a.routes()
	request := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: a.session})
		w := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			handler.ServeHTTP(w, r)
		}()
		select {
		case <-done:
			return w
		case <-time.After(2 * time.Second):
			t.Fatalf("%s %s blocked", method, path)
			return nil
		}
	}

	w := request(http.MethodPost, "/api/subscriptions/token", `{"username":"nobody"}`)
	var result apiResponse
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusNotFound || result.Message != "Username does not exist" {
		t.Fatalf("token response = %d %s, want localized 404", w.Code, w.Body)
	}
	if w := request(http.MethodGet, "/api/inbounds", ""); w.Code != http.StatusOK {
		t.Fatalf("panel response after token request = %d %s", w.Code, w.Body)
	}
}

func TestEmptySurgeFamilySubscriptions(t *testing.T) {
	state := defaultState()
	state.Settings.Language = "en"
	const token = "testsubscription"
	state.SubscriptionTokens = map[string]string{"alice": token}
	state.Inbounds = []Inbound{{
		ID: "disabled", Type: "socks", Port: 1080, Enabled: false,
		Clients: []Client{{Username: "alice", Enabled: true}},
	}}
	a := &App{manager: &CoreManager{state: state}}
	for _, suffix := range []string{"/surge", "/surgemac", "/surfboard"} {
		t.Run(suffix, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, subscriptionRelativePath(state.Settings, token)+suffix, nil)
			w := httptest.NewRecorder()
			a.subscriptionRoutes().ServeHTTP(w, r)
			if w.Code != http.StatusBadRequest || strings.TrimSpace(w.Body.String()) != "This user has no available nodes" {
				t.Fatalf("subscription response = %d %q", w.Code, w.Body.String())
			}
		})
	}
}
