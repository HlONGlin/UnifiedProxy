package app

import (
	"bufio"
	"compress/gzip"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

const minGzipBytes = 512

var gzipWriterPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		return w
	},
}

func acceptsGzip(r *http.Request) bool {
	if r == nil || r.Method == http.MethodHead {
		return false
	}
	if r.Header.Get("Upgrade") != "" || r.Header.Get("Range") != "" {
		return false
	}
	for _, entry := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		parts := strings.Split(strings.TrimSpace(entry), ";")
		if len(parts) == 0 {
			continue
		}
		coding := strings.ToLower(strings.TrimSpace(parts[0]))
		if coding != "gzip" && coding != "x-gzip" {
			continue
		}
		allowed := true
		for _, parameter := range parts[1:] {
			key, value, ok := strings.Cut(strings.TrimSpace(parameter), "=")
			if !ok || !strings.EqualFold(strings.TrimSpace(key), "q") {
				continue
			}
			quality, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
			if err != nil || quality <= 0 {
				allowed = false
			}
		}
		if allowed {
			return true
		}
	}
	return false
}

func addVaryHeader(header http.Header, token string) {
	for _, value := range header.Values("Vary") {
		for _, existing := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(existing), token) {
				return
			}
		}
	}
	header.Add("Vary", token)
}

func isCompressibleContentType(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(ct))
	if semi := strings.IndexByte(ct, ';'); semi >= 0 {
		ct = strings.TrimSpace(ct[:semi])
	}
	if ct == "" {
		return true
	}
	if strings.HasPrefix(ct, "text/") && ct != "text/event-stream" {
		return true
	}
	switch ct {
	case "application/json", "application/javascript", "application/x-javascript",
		"application/xml", "application/yaml", "application/x-yaml",
		"image/svg+xml":
		return true
	}
	return strings.HasSuffix(ct, "+json") || strings.HasSuffix(ct, "+xml")
}

type gzipResponseWriter struct {
	http.ResponseWriter
	gz          *gzip.Writer
	buf         []byte
	statusCode  int
	decided     bool
	useGzip     bool
	wroteHeader bool
}

func (w *gzipResponseWriter) WriteHeader(code int) {
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	if w.wroteHeader {
		return
	}
	w.statusCode = code
	if code == http.StatusNoContent || code == http.StatusNotModified || code == http.StatusSwitchingProtocols {
		w.decided = true
		w.useGzip = false
		w.wroteHeader = true
		w.ResponseWriter.WriteHeader(code)
	}
}

func (w *gzipResponseWriter) start(compress bool) error {
	if w.decided {
		return nil
	}
	w.decided = true
	hdr := w.Header()
	if hdr.Get("Content-Type") == "" && len(w.buf) > 0 {
		hdr.Set("Content-Type", http.DetectContentType(w.buf))
	}
	if compress && hdr.Get("Content-Encoding") == "" && isCompressibleContentType(hdr.Get("Content-Type")) {
		w.useGzip = true
		hdr.Del("Content-Length")
		hdr.Set("Content-Encoding", "gzip")
		addVaryHeader(hdr, "Accept-Encoding")
		w.gz = gzipWriterPool.Get().(*gzip.Writer)
		w.gz.Reset(w.ResponseWriter)
	}
	if !w.wroteHeader {
		w.wroteHeader = true
		code := w.statusCode
		if code == 0 {
			code = http.StatusOK
		}
		w.ResponseWriter.WriteHeader(code)
	}
	if len(w.buf) > 0 {
		var err error
		if w.useGzip {
			_, err = w.gz.Write(w.buf)
		} else {
			_, err = w.ResponseWriter.Write(w.buf)
		}
		w.buf = nil
		return err
	}
	return nil
}

func (w *gzipResponseWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if w.decided {
		if w.useGzip {
			return w.gz.Write(p)
		}
		return w.ResponseWriter.Write(p)
	}
	if w.Header().Get("Content-Encoding") != "" || !isCompressibleContentType(w.Header().Get("Content-Type")) {
		if err := w.start(false); err != nil {
			return 0, err
		}
		return w.ResponseWriter.Write(p)
	}
	if len(w.buf)+len(p) < minGzipBytes {
		w.buf = append(w.buf, p...)
		return len(p), nil
	}
	w.buf = append(w.buf, p...)
	if err := w.start(true); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (w *gzipResponseWriter) Flush() {
	if !w.decided {
		_ = w.start(len(w.buf) >= minGzipBytes)
	}
	if w.useGzip && w.gz != nil {
		_ = w.gz.Flush()
	}
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *gzipResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := w.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, http.ErrNotSupported
}

func (w *gzipResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *gzipResponseWriter) close() {
	if !w.decided {
		if w.statusCode != 0 || len(w.buf) > 0 {
			_ = w.start(len(w.buf) >= minGzipBytes)
		}
	}
	if w.useGzip && w.gz != nil {
		_ = w.gz.Close()
		w.gz.Reset(io.Discard)
		gzipWriterPool.Put(w.gz)
		w.gz = nil
	}
}

func withGzip(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !acceptsGzip(r) {
			next.ServeHTTP(w, r)
			return
		}
		gzw := &gzipResponseWriter{ResponseWriter: w}
		defer gzw.close()
		next.ServeHTTP(gzw, r)
	})
}
