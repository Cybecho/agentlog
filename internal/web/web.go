// Package web serves the embedded AgentLog single-page Web UI.
//
// The UI is a dependency-free vanilla JS app (index.html, app.css, app.js)
// embedded into the server binary. Calendar rendering requires no CDN.
package web

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"fmt"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"
)

//go:embed static/*
var staticFS embed.FS

// buildTime is used as Last-Modified for embedded assets.
var buildTime = time.Now()

// NewHandler returns an http.Handler serving the embedded Web UI.
//
// Behaviour:
//   - "/" and any unknown extension-less path (SPA route such as /calendar)
//     render index.html.
//   - Known static files (/app.css, /app.js, /index.html, also under /static/)
//     are served with the correct Content-Type.
//   - Paths under /api/ are never answered with HTML; they return 404 JSON so a
//     missing API route is not masked by the SPA fallback.
//   - Unknown paths with a file extension return 404.
func NewHandler() http.Handler {
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		panic("web: embedded static dir missing: " + err.Error())
	}
	index, err := fs.ReadFile(sub, "index.html")
	if err != nil {
		panic("web: embedded index.html missing: " + err.Error())
	}
	// Version the asset URLs by content. A proxy in front of the server may
	// replace our no-cache header with a long browser TTL (Cloudflare does), and
	// without this a browser would run the previous app.js against the new page.
	for _, name := range []string{"app.css", "app.js"} {
		data, err := fs.ReadFile(sub, name)
		if err != nil {
			panic("web: embedded " + name + " missing: " + err.Error())
		}
		sum := sha256.Sum256(data)
		ref := `"/` + name
		index = bytes.ReplaceAll(index, []byte(ref+`"`), []byte(fmt.Sprintf(`%s?v=%x"`, ref, sum[:6])))
	}
	return &handler{files: sub, index: index}
}

type handler struct {
	files fs.FS
	index []byte
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	p := path.Clean("/" + r.URL.Path)
	if p == "/api" || strings.HasPrefix(p, "/api/") {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"not found"}`))
		return
	}

	name := strings.TrimPrefix(p, "/")
	name = strings.TrimPrefix(name, "static/")
	if name == "" || name == "index.html" {
		h.serveIndex(w, r)
		return
	}

	if data, err := fs.ReadFile(h.files, name); err == nil {
		setSecurityHeaders(w)
		ct := mime.TypeByExtension(path.Ext(name))
		if ct == "" {
			ct = http.DetectContentType(data)
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeContent(w, r, name, buildTime, bytes.NewReader(data))
		return
	}

	// Unknown asset-like path → 404; anything else is an SPA route.
	if path.Ext(name) != "" {
		http.NotFound(w, r)
		return
	}
	h.serveIndex(w, r)
}

func (h *handler) serveIndex(w http.ResponseWriter, r *http.Request) {
	setSecurityHeaders(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, "index.html", buildTime, bytes.NewReader(h.index))
}

func setSecurityHeaders(w http.ResponseWriter) {
	hd := w.Header()
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Referrer-Policy", "same-origin")
	hd.Set("X-Frame-Options", "DENY")
}
