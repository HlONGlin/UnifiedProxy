package app

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

type panelAsset struct {
	data     []byte
	gzipData []byte
	version  string
}

var panelAssets sync.Map

func precompressAsset(data []byte) []byte {
	if len(data) < minGzipBytes {
		return nil
	}
	var buf bytes.Buffer
	gw, err := gzip.NewWriterLevel(&buf, gzip.DefaultCompression)
	if err != nil {
		return nil
	}
	if _, err := gw.Write(data); err != nil {
		return nil
	}
	if err := gw.Close(); err != nil {
		return nil
	}
	if buf.Len() >= len(data) {
		return nil
	}
	return buf.Bytes()
}

func embeddedPanelAsset(name string) (*panelAsset, bool) {
	if cached, ok := panelAssets.Load(name); ok {
		return cached.(*panelAsset), true
	}
	data, err := webFS.ReadFile(name)
	if err != nil {
		return nil, false
	}
	asset, _ := panelAssets.LoadOrStore(name, &panelAsset{
		data:     data,
		gzipData: precompressAsset(data),
		version:  panelAssetVersion(data),
	})
	return asset.(*panelAsset), true
}

func panelAssetVersion(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

var panelAssetAttribute = regexp.MustCompile(`(?:src|href)="(?:static|media)/[a-zA-Z0-9/._-]+(?:[?]v=[a-zA-Z0-9._-]+)?"`)

var panelPageSources sync.Map

func panelPageSource(name string) (string, bool) {
	if cached, ok := panelPageSources.Load(name); ok {
		return cached.(string), true
	}
	data, err := webFS.ReadFile(name)
	if err != nil {
		return "", false
	}
	page := panelAssetAttribute.ReplaceAllStringFunc(string(data), func(attribute string) string {
		prefix, link, _ := strings.Cut(strings.TrimSuffix(attribute, `"`), `"`)
		path, _, _ := strings.Cut(link, "?")
		asset, ok := embeddedPanelAsset("web/" + strings.TrimPrefix(path, "static/"))
		if !ok {
			return attribute
		}
		return prefix + `"` + path + "?v=" + asset.version + `"`
	})
	if strings.Contains(page, " data-i18n-page") {
		if catalog, ok := embeddedPanelAsset("web/i18n-locales.js"); ok {
			page = strings.Replace(page, " data-i18n-page", ` data-i18n-page data-locale-version="`+catalog.version+`"`, 1)
		}
	}
	panelPageSources.Store(name, page)
	return page, true
}

// The generated JS catalog remains the source for all non-base languages.
// Split its JSON once so each browser transfers only the language it selected.
var panelLocales = sync.OnceValue(func() map[string]json.RawMessage {
	asset, ok := embeddedPanelAsset("web/i18n-locales.js")
	if !ok {
		return nil
	}
	_, entries, ok := bytes.Cut(asset.data, []byte("window.UNIFIEDPROXY_LOCALES = "))
	if !ok {
		return nil
	}
	var locales map[string]json.RawMessage
	if err := json.NewDecoder(bytes.NewReader(entries)).Decode(&locales); err != nil {
		return nil
	}
	for language, entry := range locales {
		var compact bytes.Buffer
		if err := json.Compact(&compact, entry); err != nil {
			return nil
		}
		locales[language] = compact.Bytes()
	}
	return locales
})

func (a *App) servePanelAsset(w http.ResponseWriter, r *http.Request, name, contentType string) {
	asset, ok := embeddedPanelAsset(name)
	if !ok {
		a.serveEmbedded(w, name, contentType)
		return
	}
	data, gzData, etag := asset.data, asset.gzipData, asset.version
	if language := r.URL.Query().Get("lang"); name == "web/i18n-locales.js" && language != "" {
		data, ok = panelLocales()[language]
		if !ok {
			http.NotFound(w, r)
			return
		}
		gzData = nil
		contentType = "application/json; charset=utf-8"
		etag += "-" + language
	}
	w.Header().Set("Content-Type", contentType)
	if r.URL.Query().Get("v") == asset.version {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	if len(gzData) > 0 || name == "web/i18n-locales.js" {
		addVaryHeader(w.Header(), "Accept-Encoding")
	}
	if len(gzData) > 0 && acceptsGzip(r) && isCompressibleContentType(contentType) {
		w.Header().Set("Content-Encoding", "gzip")
		addVaryHeader(w.Header(), "Accept-Encoding")
		w.Header().Set("ETag", `W/"`+etag+`-gz"`)
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(gzData))
		return
	}
	w.Header().Set("ETag", `W/"`+etag+`"`)
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
}
