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

func TestPasswordChangeSection(t *testing.T) {
	h := NewHandler()
	body := do(t, h, http.MethodGet, "/settings").Body.String()
	for _, want := range []string{
		`id="password-card"`,
		`보안 · 관리자 비밀번호 변경`,
		`id="pw-source"`,
		`id="pw-disabled"`,
		`id="password-form"`,
		`id="pw-current"`,
		`name="current_password"`,
		`autocomplete="current-password"`,
		`id="pw-new"`,
		`name="new_password"`,
		`minlength="8"`,
		`id="pw-confirm"`,
		`id="pw-error"`,
		`id="pw-success"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("settings view missing %q", want)
		}
	}
	// The password form must sit inside the settings view, not the generic settings form.
	settings := body[strings.Index(body, `id="view-settings"`):]
	if !strings.Contains(settings, `id="password-form"`) {
		t.Errorf("password form is not inside the settings view")
	}

	js := do(t, h, http.MethodGet, "/app.js").Body.String()
	for _, want := range []string{
		`'/auth/password'`,
		`current_password:`,
		`new_password:`,
		`password_source`,
		`proxy_header`,
		`비밀번호가 변경되었습니다. 다른 기기의 세션은 만료되었습니다.`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js missing %q", want)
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

func TestPairingAndHistoryNavigationAssets(t *testing.T) {
	h := NewHandler()
	index := do(t, h, http.MethodGet, "/").Body.String()
	for _, want := range []string{`id="pair-form"`, `id="pair-name"`, `id="pair-color"`, `id="pair-auto-approve" type="checkbox" checked`, `id="pair-countdown"`, `id="cal-history"`, `id="journal-history"`} {
		if !strings.Contains(index, want) {
			t.Errorf("index missing %q", want)
		}
	}
	js := do(t, h, http.MethodGet, "/app.js").Body.String()
	for _, want := range []string{`'/activity-days?months=6'`, `auto_approve:`, `'/install.sh | sh -s -- '`, `'/install.ps1 | iex'`, `$('#j-date').value = date`} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js missing %q", want)
		}
	}
}

func TestStitchViewsAndBindings(t *testing.T) {
	h := NewHandler()
	index := do(t, h, http.MethodGet, "/").Body.String()
	for _, want := range []string{`data-view="month"`, `data-view="week"`, `data-view="day"`, `BI 매트릭스`, `실시간 서버 LOG`, `id="metric-infra"`, `id="log-auto"`, `id="pair-form"`, `id="password-form"`, `id="login-modal"`} {
		if !strings.Contains(index, want) {
			t.Errorf("index missing %q", want)
		}
	}
	js := do(t, h, http.MethodGet, "/app.js").Body.String()
	for _, want := range []string{`'/metrics'`, `'/logs'`, `'/auth/status'`, `'/auth/password'`, `'/pairing/codes'`, `'/install.sh | sh -s -- '`, `'/install.ps1 | iex'`, `createTextNode`, `api('PATCH', '/collectors/'`, `collector_ip`, `last_ip`, `infraPill`} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js missing %q", want)
		}
	}
	if strings.Contains(js, ".innerHTML") {
		t.Error("server data must use safe DOM rendering")
	}
}

func TestExportUIAndSpeedOptimizations(t *testing.T) {
	h := NewHandler()
	index := do(t, h, http.MethodGet, "/").Body.String()
	for _, want := range []string{
		`id="export-modal"`,
		`id="exp-from"`,
		`id="exp-to"`,
		`id="exp-collector"`,
		`id="exp-agent"`,
		`id="exp-project"`,
		`id="exp-q"`,
		`id="exp-btn-xlsx"`,
		`id="exp-btn-csv"`,
		`data-action="open-export"`,
		`data-action="open-export-cal"`,
		`data-action="open-export-journal"`,
		`data-action="open-export-bi"`,
		`data-action="journal-export-csv"`,
		`data-action="journal-export-xlsx"`,
		`data-action="refresh-calendar"`,
		`data-action="refresh-journal"`,
		`data-action="refresh-analytics"`,
	} {
		if !strings.Contains(index, want) {
			t.Errorf("index.html missing %q", want)
		}
	}

	js := do(t, h, http.MethodGet, "/app.js").Body.String()
	for _, want := range []string{
		`'/export'`,
		`format: 'xlsx'`,
		`format: 'csv'`,
		`summary_only`,
		`apiCache`,
		`cachedGet`,
		`invalidateCache`,
		`Content-Disposition`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js missing %q", want)
		}
	}
	if strings.Contains(js, ".innerHTML") {
		t.Error("app.js must never use .innerHTML")
	}
}
