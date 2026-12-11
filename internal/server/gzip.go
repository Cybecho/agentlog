package server

import (
	"compress/gzip"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// gzipMinSize is the smallest body worth compressing; smaller responses are
// buffered and sent as-is (gzip framing would make them larger).
const gzipMinSize = 1024

var gzipPool = sync.Pool{New: func() any {
	w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
	return w
}}

var gzipTypes = map[string]bool{
	"application/json":       true,
	"text/html":              true,
	"text/css":               true,
	"application/javascript": true,
	"text/javascript":        true,
	"text/plain":             true,
	"text/csv":               true,
	"image/svg+xml":          true,
}

// acceptsGzip reports whether the Accept-Encoding header allows gzip.
func acceptsGzip(h string) bool {
	for _, part := range strings.Split(h, ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
			continue
		}
		for _, p := range strings.Split(params, ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(p), "=")
			if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
				if q, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil && q <= 0 {
					return false
				}
			}
		}
		return true
	}
	return false
}

func compressibleType(ct string) bool {
	if ct == "" {
		return false
	}
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	return gzipTypes[strings.ToLower(mt)]
}

// gzipMiddleware compresses compressible responses for clients that accept
// gzip. Binary types (xlsx, zip, octet-stream, ...), already-encoded bodies,
// bodyless statuses and partial content pass through untouched.
func gzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Accept-Encoding")
		if r.Method == http.MethodHead || !acceptsGzip(r.Header.Get("Accept-Encoding")) {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipResponseWriter{ResponseWriter: w}
		defer gw.finish()
		next.ServeHTTP(gw, r)
	})
}

type gzipResponseWriter struct {
	http.ResponseWriter
	status   int  // status requested by the handler (0 = not yet)
	decided  bool // headers committed to the underlying writer
	compress bool
	buf      []byte
	gz       *gzip.Writer
}

func (g *gzipResponseWriter) Unwrap() http.ResponseWriter { return g.ResponseWriter }

func (g *gzipResponseWriter) WriteHeader(code int) {
	if g.decided || g.status != 0 {
		return
	}
	if code < 200 { // informational: forward, the final header comes later
		g.ResponseWriter.WriteHeader(code)
		return
	}
	g.status = code
	if !g.eligible() {
		g.commit(false)
	}
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	if g.status == 0 {
		g.WriteHeader(http.StatusOK)
	}
	if g.decided {
		if g.compress {
			return g.gz.Write(p)
		}
		return g.ResponseWriter.Write(p)
	}
	g.buf = append(g.buf, p...)
	if len(g.buf) >= gzipMinSize {
		if err := g.commit(g.eligible()); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// Flush commits the response (compressing if eligible, regardless of size)
// and flushes all buffered data to the client.
func (g *gzipResponseWriter) Flush() {
	if g.status == 0 {
		g.WriteHeader(http.StatusOK)
	}
	if !g.decided {
		_ = g.commit(g.eligible())
	}
	if g.compress {
		_ = g.gz.Flush()
	}
	_ = http.NewResponseController(g.ResponseWriter).Flush()
}

// eligible reports whether the response, as currently described by its
// status and headers, may be compressed.
func (g *gzipResponseWriter) eligible() bool {
	switch g.status {
	case http.StatusNoContent, http.StatusNotModified, http.StatusPartialContent:
		return false
	}
	h := g.Header()
	if h.Get("Content-Encoding") != "" || h.Get("Content-Range") != "" {
		return false
	}
	ct := h.Get("Content-Type")
	if ct == "" && len(g.buf) > 0 {
		ct = http.DetectContentType(g.buf)
	}
	return compressibleType(ct)
}

// commit writes the final status line and headers, then any buffered bytes.
func (g *gzipResponseWriter) commit(compress bool) error {
	g.decided = true
	h := g.Header()
	if h.Get("Content-Type") == "" && len(g.buf) > 0 {
		h.Set("Content-Type", http.DetectContentType(g.buf))
	}
	if compress {
		g.compress = true
		h.Del("Content-Length")
		h.Set("Content-Encoding", "gzip")
		g.gz = gzipPool.Get().(*gzip.Writer)
		g.gz.Reset(g.ResponseWriter)
	}
	g.ResponseWriter.WriteHeader(g.status)
	if len(g.buf) == 0 {
		return nil
	}
	buf := g.buf
	g.buf = nil
	var err error
	if compress {
		_, err = g.gz.Write(buf)
	} else {
		_, err = g.ResponseWriter.Write(buf)
	}
	return err
}

// finish commits small/empty responses uncompressed and closes the gzip stream.
func (g *gzipResponseWriter) finish() {
	if !g.decided {
		if g.status == 0 {
			// Handler wrote nothing; let net/http send its implicit 200.
			if len(g.buf) == 0 {
				return
			}
			g.status = http.StatusOK
		}
		_ = g.commit(false)
	}
	if g.gz != nil {
		_ = g.gz.Close()
		g.gz.Reset(io.Discard)
		gzipPool.Put(g.gz)
		g.gz = nil
	}
}
