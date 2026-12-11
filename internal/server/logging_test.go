package server

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Cybecho/agentlog/internal/store"
	"github.com/Cybecho/agentlog/pkg/protocol"
)

func TestStructuredAccessAndBusinessLogging(t *testing.T) {
	ctx := t.Context()
	repo, err := store.OpenSQLite(ctx, t.TempDir()+"/log.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repo.Close() })

	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	srv := New(Config{
		AuthMode:      AuthPassword,
		AdminPassword: "super-secret-password-999",
		Version:       "test",
		Logger:        logger,
	}, repo, nil, nil, nil)

	// 1. /healthz 200 is DEBUG -> must NOT clutter INFO logs.
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("healthz status = %d", w.Code)
	}
	if strings.TrimSpace(buf.String()) != "" {
		t.Fatalf("expected /healthz 200 to be silent at INFO, got %s", buf.String())
	}

	// 2. Failed login logs WARN without leaking the password.
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"password":"wrong-attempt-xyz"}`)))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("bad login status = %d", w.Code)
	}

	// 3. Successful login + pairing code + register + ingest all produce JSON events without secrets.
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"password":"super-secret-password-999"}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("login status = %d", w.Code)
	}
	cookies := w.Result().Cookies()

	req := httptest.NewRequest(http.MethodPost, "/api/v1/pairing/codes", strings.NewReader(`{"name":"lab-box","auto_approve":true}`))
	for _, c := range cookies {
		req.AddCookie(c)
	}
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("pair code status = %d", w.Code)
	}
	var pc protocol.PairCodeResponse
	if err := json.Unmarshal(w.Body.Bytes(), &pc); err != nil {
		t.Fatal(err)
	}

	regBody, _ := json.Marshal(protocol.PairRegisterRequest{Code: pc.Code, Hostname: "lab-box", OS: "linux", Arch: "amd64"})
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/pairing/register", bytes.NewReader(regBody)))
	if w.Code != http.StatusOK {
		t.Fatalf("pair register status = %d", w.Code)
	}
	var reg protocol.PairRegisterResponse
	if err := json.Unmarshal(w.Body.Bytes(), &reg); err != nil {
		t.Fatal(err)
	}

	ingBody, _ := json.Marshal(protocol.IngestRequest{
		Schema: protocol.SchemaVersion,
		Events: []protocol.UsageEvent{{
			Agent: protocol.AgentClaude, ThreadID: "t1", SourceEventID: "e1", EventTS: 1700000000,
			Tokens: protocol.TokenUsage{Input: 100, Output: 50}, ParserVersion: "claude/v1",
		}},
	})
	ingReq := httptest.NewRequest(http.MethodPost, "/api/v1/ingest", bytes.NewReader(ingBody))
	ingReq.Header.Set("Authorization", "Bearer "+reg.Token)
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, ingReq)
	if w.Code != http.StatusOK {
		t.Fatalf("ingest status = %d: %s", w.Code, w.Body.String())
	}

	rawLogs := buf.String()
	// Ensure no secrets ever leak into logs.
	for _, forbidden := range []string{"super-secret-password-999", "wrong-attempt-xyz", pc.Code, reg.Token} {
		if strings.Contains(rawLogs, forbidden) {
			t.Fatalf("secret leaked in logs: %q\n%s", forbidden, rawLogs)
		}
	}

	// Verify all expected structured JSON log messages exist.
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(rawLogs), "\n") {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("invalid JSON log line %q: %v", line, err)
		}
		if msg, ok := entry["msg"].(string); ok {
			seen[msg] = true
		}
	}
	for _, want := range []string{"auth.login_failed", "auth.login", "pairing.code_created", "pairing.registered", "ingest.accepted", "http.request"} {
		if !seen[want] {
			t.Fatalf("missing expected log message %q; got %v\n%s", want, seen, rawLogs)
		}
	}
}
