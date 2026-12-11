package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func do(t *testing.T, h http.Handler, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestStaticAssets(t *testing.T) {
	h := NewHandler()
	cases := []struct {
		path     string
		ctPrefix string
		contains string
	}{
		{"/", "text/html", "<!DOCTYPE html>"},
		{"/index.html", "text/html", "app.js"},
		{"/app.css", "text/css", "--bg"},
		{"/app.js", "javascript", "/auth/status"},
		{"/static/app.js", "javascript", "'/api/v1'"},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			rec := do(t, h, http.MethodGet, tc.path)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			ct := rec.Header().Get("Content-Type")
			if !strings.Contains(ct, tc.ctPrefix) {
				t.Fatalf("Content-Type = %q, want containing %q", ct, tc.ctPrefix)
			}
			if !strings.Contains(rec.Body.String(), tc.contains) {
				t.Fatalf("body does not contain %q", tc.contains)
			}
			if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Fatalf("missing nosniff header")
			}
		})
	}
}

func TestIndexRendersShell(t *testing.T) {
	rec := do(t, NewHandler(), http.MethodGet, "/")
	body := rec.Body.String()
	for _, want := range []string{
		`<title>AgentLog</title>`,
		`href="app.css"`,
		`src="app.js"`,
		`data-tab="dashboard"`,
		`data-tab="calendar"`,
		`data-tab="journal"`,
		`data-tab="devices"`,
		`data-tab="settings"`,
		`id="login-modal"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("index.html missing %q", want)
		}
	}
}

func TestSPAFallback(t *testing.T) {
	h := NewHandler()
	for _, p := range []string{"/calendar", "/journal", "/devices/abc"} {
		rec := do(t, h, http.MethodGet, p)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200", p, rec.Code)
		}
		if !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
			t.Fatalf("%s: want html fallback, got %q", p, rec.Header().Get("Content-Type"))
		}
	}
}

func TestNotFoundCases(t *testing.T) {
	h := NewHandler()
	if rec := do(t, h, http.MethodGet, "/missing.js"); rec.Code != http.StatusNotFound {
		t.Fatalf("missing asset: status = %d, want 404", rec.Code)
	}
	rec := do(t, h, http.MethodGet, "/api/v1/unknown")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("api path: status = %d, want 404", rec.Code)
	}
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("api path must not fall back to HTML, got %q", rec.Header().Get("Content-Type"))
	}
}

func TestMethodNotAllowed(t *testing.T) {
	if rec := do(t, NewHandler(), http.MethodPost, "/"); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func TestHead(t *testing.T) {
	rec := do(t, NewHandler(), http.MethodHead, "/app.css")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

func TestPathTraversalStaysInEmbed(t *testing.T) {
	rec := do(t, NewHandler(), http.MethodGet, "/../../web.go")
	if strings.Contains(rec.Body.String(), "package web") {
		t.Fatalf("source file leaked via traversal")
	}
}
