package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Cybecho/agentlog/internal/server"
	"github.com/Cybecho/agentlog/internal/store"
)

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadConfigDefaults(t *testing.T) {
	cfg, err := loadConfig(envMap(nil))
	if err != nil {
		t.Fatal(err)
	}
	want := appConfig{ListenAddr: ":8080", DataDir: "./data", AuthMode: server.AuthPassword, ProxyUserHeader: "X-Forwarded-User", LogFormat: "text", LogLevel: "info"}
	if cfg != want {
		t.Fatalf("cfg=%+v want %+v", cfg, want)
	}
	if cfg.dbPath() != filepath.Join("data", "agentlog.db") {
		t.Fatalf("dbPath=%s", cfg.dbPath())
	}
}

func TestLoadConfigEnv(t *testing.T) {
	cfg, err := loadConfig(envMap(map[string]string{
		"AGENTLOG_LISTEN_ADDR":          "127.0.0.1:9000",
		"AGENTLOG_DATA_DIR":             "/data",
		"AGENTLOG_AUTH_MODE":            "proxy",
		"AGENTLOG_ADMIN_PASSWORD":       "pw",
		"AGENTLOG_PROXY_USER_HEADER":    "Tailscale-User-Login",
		"AGENTLOG_AUTO_APPROVE_PAIRING": "1",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AuthMode != server.AuthProxyHeader || !cfg.AutoApprovePairing || cfg.ProxyUserHeader != "Tailscale-User-Login" ||
		cfg.AdminPassword != "pw" || cfg.ListenAddr != "127.0.0.1:9000" || cfg.DataDir != "/data" {
		t.Fatalf("cfg=%+v", cfg)
	}
	sc := cfg.serverConfig(nil)
	if sc.Version != version || sc.AuthMode != server.AuthProxyHeader || !sc.AutoApprovePairing {
		t.Fatalf("server cfg=%+v", sc)
	}
}

func TestAuthModeAndBoolParsing(t *testing.T) {
	for in, want := range map[string]string{"": "password", "password": "password", "PROXY": "proxy_header",
		"proxy_header": "proxy_header", "none": "none"} {
		got, err := normalizeAuthMode(in)
		if err != nil || got != want {
			t.Errorf("%q: got %q err=%v", in, got, err)
		}
	}
	if _, err := normalizeAuthMode("oauth"); err == nil {
		t.Error("expected error for unknown mode")
	}
	for in, want := range map[string]bool{"true": true, "1": true, "TRUE": true, "false": false, "0": false, "": false, "nope": false} {
		if parseBool(in) != want {
			t.Errorf("parseBool(%q) != %v", in, want)
		}
	}
	var stderr bytes.Buffer
	if code := run(context.Background(), nil, envMap(map[string]string{"AGENTLOG_AUTH_MODE": "oauth"}), io.Discard, &stderr); code != 2 {
		t.Fatalf("code=%d", code)
	}
}

func TestHealthcheckURL(t *testing.T) {
	cases := map[string]string{
		":8080":         "http://127.0.0.1:8080/healthz",
		"0.0.0.0:9000":  "http://127.0.0.1:9000/healthz",
		"[::]:7000":     "http://127.0.0.1:7000/healthz",
		"localhost:123": "http://127.0.0.1:123/healthz",
		"":              "http://127.0.0.1:8080/healthz",
	}
	for in, want := range cases {
		got, err := healthcheckURL(in)
		if err != nil || got != want {
			t.Errorf("%q: got %q err=%v", in, got, err)
		}
	}
	for _, bad := range []string{"8080", ":0"} {
		if _, err := healthcheckURL(bad); err == nil {
			t.Errorf("%q: expected error", bad)
		}
	}
}

func TestVersionFlag(t *testing.T) {
	var out bytes.Buffer
	if code := run(context.Background(), []string{"--version"}, envMap(nil), &out, io.Discard); code != 0 {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out.String(), version) || !strings.Contains(out.String(), commit) {
		t.Fatalf("out=%q", out.String())
	}
	if code := run(context.Background(), []string{"--bogus"}, envMap(nil), io.Discard, io.Discard); code != 2 {
		t.Fatalf("bogus flag code=%d", code)
	}
}

func portOf(t *testing.T, rawURL string) string {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	return u.Port()
}

func TestHealthcheckFlag(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer ok.Close()
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer bad.Close()

	env := func(port string) func(string) string {
		return envMap(map[string]string{"AGENTLOG_LISTEN_ADDR": ":" + port})
	}
	if code := run(context.Background(), []string{"--healthcheck"}, env(portOf(t, ok.URL)), io.Discard, io.Discard); code != 0 {
		t.Fatalf("healthy code=%d", code)
	}
	if code := run(context.Background(), []string{"--healthcheck"}, env(portOf(t, bad.URL)), io.Discard, io.Discard); code != 1 {
		t.Fatalf("unhealthy code=%d", code)
	}
	// nothing listening
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	closedPort := portOf(t, "http://"+l.Addr().String())
	_ = l.Close()
	if code := run(context.Background(), []string{"--healthcheck"}, env(closedPort), io.Discard, io.Discard); code != 1 {
		t.Fatalf("closed port code=%d", code)
	}
}

func TestBackupFlag(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "nested", "data")
	dst := filepath.Join(t.TempDir(), "backups", "agentlog-backup.db")
	env := envMap(map[string]string{"AGENTLOG_DATA_DIR": dataDir})
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"--backup", dst}, env, &out, &errb); code != 0 {
		t.Fatalf("code=%d stderr=%s", code, errb.String())
	}
	if _, err := os.Stat(filepath.Join(dataDir, "agentlog.db")); err != nil {
		t.Fatalf("db not created in data dir: %v", err)
	}
	b, err := store.OpenSQLite(context.Background(), dst)
	if err != nil {
		t.Fatalf("backup not a valid db: %v", err)
	}
	_ = b.Close()
	// existing destination must fail
	if code := run(context.Background(), []string{"--backup", dst}, env, io.Discard, io.Discard); code != 1 {
		t.Fatalf("overwrite code=%d", code)
	}
}

func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return portOf(t, "http://"+l.Addr().String())
}

func TestServeEndToEndAndGracefulShutdown(t *testing.T) {
	port := freePort(t)
	dataDir := filepath.Join(t.TempDir(), "data")
	env := envMap(map[string]string{
		"AGENTLOG_LISTEN_ADDR":    "127.0.0.1:" + port,
		"AGENTLOG_DATA_DIR":       dataDir,
		"AGENTLOG_AUTH_MODE":      "password",
		"AGENTLOG_ADMIN_PASSWORD": "pw",
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan int, 1)
	go func() { done <- run(ctx, nil, env, io.Discard, io.Discard) }()

	base := "http://127.0.0.1:" + port
	deadline := time.Now().Add(10 * time.Second)
	for run(context.Background(), []string{"--healthcheck"}, env, io.Discard, io.Discard) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("server did not become healthy")
		}
		select {
		case code := <-done:
			t.Fatalf("server exited early with %d", code)
		case <-time.After(20 * time.Millisecond):
		}
	}

	get := func(path string) (int, string, string) {
		resp, err := http.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Get("Content-Type"), string(b)
	}
	if code, _, body := get("/healthz"); code != 200 || !strings.Contains(body, `"version":"`+version+`"`) {
		t.Fatalf("healthz %d %s", code, body)
	}
	if code, ct, _ := get("/"); code != 200 || !strings.Contains(ct, "text/html") {
		t.Fatalf("web root %d %s", code, ct)
	}
	if code, _, body := get("/api/v1/auth/status"); code != 200 || !strings.Contains(body, `"mode":"password"`) {
		t.Fatalf("auth status %d %s", code, body)
	}
	if code, _, _ := get("/api/v1/dashboard"); code != 401 {
		t.Fatalf("dashboard without login: %d", code)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "agentlog.db")); err != nil {
		t.Fatalf("db missing: %v", err)
	}

	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit code=%d", code)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("server did not shut down")
	}
}

func TestResetPasswordFlag(t *testing.T) {
	ctx := context.Background()
	dataDir := filepath.Join(t.TempDir(), "data")
	env := envMap(map[string]string{"AGENTLOG_DATA_DIR": dataDir, "AGENTLOG_ADMIN_PASSWORD": "env-password"})

	// nothing stored yet: still succeeds
	var out bytes.Buffer
	if code := run(ctx, []string{"--reset-password"}, env, &out, io.Discard); code != 0 {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out.String(), "already in effect") {
		t.Fatalf("out=%q", out.String())
	}

	// simulate a password changed in the Web UI
	repo, err := store.OpenSQLite(ctx, filepath.Join(dataDir, "agentlog.db"))
	if err != nil {
		t.Fatal(err)
	}
	h, _ := store.HashPassword("ui-password-1")
	if err := repo.SaveAdminAuth(ctx, store.AdminAuth{PasswordHash: h, CookieSecret: "ab"}); err != nil {
		t.Fatal(err)
	}
	cfg, _ := loadConfig(env)
	srv := server.New(cfg.serverConfig(nil), repo, nil, nil, nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	login := func(pw string) int {
		res, err := http.Post(ts.URL+"/api/v1/auth/login", "application/json", strings.NewReader(`{"password":"`+pw+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if login("env-password") != 401 || login("ui-password-1") != 200 {
		t.Fatal("DB password must be in effect before reset")
	}

	out.Reset()
	if code := run(ctx, []string{"--reset-password"}, env, &out, io.Discard); code != 0 {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out.String(), "in effect again") {
		t.Fatalf("out=%q", out.String())
	}
	if _, err := repo.GetAdminAuth(ctx); err == nil {
		t.Fatal("admin_auth must be deleted")
	}
	if login("ui-password-1") != 401 || login("env-password") != 200 {
		t.Fatal("env password must be restored after reset")
	}
	_ = repo.Close()

	// empty env password: succeeds but warns
	out.Reset()
	env2 := envMap(map[string]string{"AGENTLOG_DATA_DIR": dataDir})
	if code := run(ctx, []string{"--reset-password"}, env2, &out, io.Discard); code != 0 || !strings.Contains(out.String(), "warning") {
		t.Fatalf("code=%d out=%q", code, out.String())
	}
}

func TestLogConfigAndJSONLogger(t *testing.T) {
	cfg, err := loadConfig(envMap(map[string]string{
		"AGENTLOG_LOG_FORMAT": "json",
		"AGENTLOG_LOG_LEVEL":  "debug",
	}))
	if err != nil {
		t.Fatalf("loadConfig json/debug: %v", err)
	}
	if cfg.LogFormat != "json" || cfg.LogLevel != "debug" {
		t.Fatalf("unexpected log config: %+v", cfg)
	}
	var buf bytes.Buffer
	log, err := newLogger(&buf, cfg.LogFormat, cfg.LogLevel)
	if err != nil {
		t.Fatalf("newLogger: %v", err)
	}
	log.Debug("probe", "ok", true)
	if !strings.Contains(buf.String(), `"msg":"probe"`) {
		t.Fatalf("expected JSON debug output, got %q", buf.String())
	}
	if _, err := loadConfig(envMap(map[string]string{"AGENTLOG_LOG_FORMAT": "xml"})); err == nil {
		t.Fatal("expected invalid format error")
	}
	if _, err := loadConfig(envMap(map[string]string{"AGENTLOG_LOG_LEVEL": "trace"})); err == nil {
		t.Fatal("expected invalid level error")
	}
}
