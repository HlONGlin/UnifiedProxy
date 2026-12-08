package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestPanelAssetsFingerprintAndLocaleCaching(t *testing.T) {
	a := &App{}
	page, ok := panelPageSource("web/fleet.html")
	if !ok || strings.Contains(page, "static/i18n-locales.js") {
		t.Fatal("fleet portal must load a single locale on demand")
	}
	version := regexp.MustCompile(`data-locale-version="([a-f0-9]{64})"`).FindStringSubmatch(page)
	if len(version) != 2 || !regexp.MustCompile(`static/i18n[.]js[?]v=[a-f0-9]{64}`).MatchString(page) {
		t.Fatal("fleet portal must fingerprint its scripts")
	}
	request := func(path, etag string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("If-None-Match", etag)
		w := httptest.NewRecorder()
		a.handleStatic(w, r)
		return w
	}
	base := "/static/i18n-locales.js?lang=zh-TW"
	response := request(base+"&v="+version[1], "")
	var locale map[string]string
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &locale) != nil || locale["common.save"] != "儲存" || len(locale) < 700 {
		t.Fatal("response must contain the requested locale's complete catalog")
	}
	etag := response.Header().Get("ETag")
	if !strings.Contains(response.Header().Get("Cache-Control"), "immutable") || etag == "" {
		t.Fatal("versioned locale must be cacheable")
	}
	if cached := request(base, etag); cached.Code != 304 || cached.Body.Len() != 0 || cached.Header().Get("Cache-Control") != "no-cache" {
		t.Fatal("unversioned locale must revalidate")
	}
	if request("/static/i18n-locales.js?lang=unsupported", "").Code != 404 || request("/static/i18n-locales.js?lang=ja", etag).Code != 200 {
		t.Fatal("locale selection must validate codes and use distinct validators")
	}
}
