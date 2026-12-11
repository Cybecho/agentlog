package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cybecho/agentlog/internal/edge"
	"github.com/Cybecho/agentlog/pkg/protocol"
)

// testEnv isolates config, outbox and runtime home inside t.TempDir().
func testEnv(t *testing.T) (cfgPath string) {
	t.Helper()
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	old := homeOverride
	homeOverride = home
	t.Cleanup(func() { homeOverride = old })
	cfgPath = filepath.Join(dir, "config.json")
	cfg, _ := edge.LoadConfig(cfgPath)
	cfg.DBPath = filepath.Join(dir, "edge.db")
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	return cfgPath
}

func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(context.Background(), args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestVersionAndUsage(t *testing.T) {
	code, out, _ := runCLI(t, "version")
	if code != 0 || !strings.Contains(out, version) || !strings.Contains(out, protocol.SchemaVersion) {
		t.Fatalf("version: %d %q", code, out)
	}
	if code, _, errOut := runCLI(t, "bogus"); code != 2 || !strings.Contains(errOut, "unknown command") {
		t.Fatalf("unknown: %d %q", code, errOut)
	}
	if code, _, _ := runCLI(t); code != 2 {
		t.Fatalf("no args: %d", code)
	}
	if code, _, _ := runCLI(t, "pair", "only-one-arg"); code != 2 {
		t.Fatalf("pair usage: %d", code)
	}
}

func TestPauseResume(t *testing.T) {
	cfgPath := testEnv(t)
	if code, _, e := runCLI(t, "pause", "--config", cfgPath); code != 0 {
		t.Fatalf("pause: %s", e)
	}
	cfg, _ := edge.LoadConfig(cfgPath)
	if !cfg.Paused {
		t.Fatal("not paused")
	}
	if code, _, _ := runCLI(t, "resume", "--config", cfgPath); code != 0 {
		t.Fatal("resume failed")
	}
	cfg, _ = edge.LoadConfig(cfgPath)
	if cfg.Paused {
		t.Fatal("still paused")
	}
}

func TestPairScanStatusFlow(t *testing.T) {
	cfgPath := testEnv(t)
	var ingests int
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+edge.PathPairRegister, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(protocol.PairRegisterResponse{CollectorID: "col-9", Token: "tok-9", Approved: true, Status: "online"})
	})
	mux.HandleFunc("POST "+edge.PathIngest, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-9" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		ingests++
		_ = json.NewEncoder(w).Encode(protocol.IngestResponse{OK: true})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Flags after positionals are accepted.
	code, out, errOut := runCLI(t, "pair", srv.URL, "123456", "--config", cfgPath)
	if code != 0 || !strings.Contains(out, "col-9") {
		t.Fatalf("pair: %d %q %q", code, out, errOut)
	}
	cfg, _ := edge.LoadConfig(cfgPath)
	if cfg.Token != "tok-9" || cfg.CollectorID != "col-9" {
		t.Fatalf("config after pair: %+v", cfg)
	}

	code, out, errOut = runCLI(t, "scan", "--once", "--config", cfgPath)
	if code != 0 || ingests != 1 || !strings.Contains(out, "pending=0") {
		t.Fatalf("scan: %d ingests=%d %q %q", code, ingests, out, errOut)
	}
	code, out, _ = runCLI(t, "status", "--config", cfgPath)
	if code != 0 || !strings.Contains(out, "outbox=0") || !strings.Contains(out, "col-9") || strings.Contains(out, "last_ack=-") {
		t.Fatalf("status: %q", out)
	}
	code, out, _ = runCLI(t, "scan", "--dry-run", "--config", cfgPath)
	if code != 0 || !strings.Contains(out, "dry-run") || ingests != 1 {
		t.Fatalf("dry-run: %q ingests=%d", out, ingests)
	}
}

func TestPairRefusesPublicHTTP(t *testing.T) {
	cfgPath := testEnv(t)
	code, _, errOut := runCLI(t, "pair", "http://8.8.8.8", "123456", "--config", cfgPath)
	if code == 0 || !strings.Contains(errOut, "refusing plain http") {
		t.Fatalf("expected refusal: %d %q", code, errOut)
	}
}

func TestDoctorAndPreview(t *testing.T) {
	cfgPath := testEnv(t)
	// One synthetic pi session in the isolated home.
	dir := filepath.Join(homeOverride, ".pi", "agent", "sessions", "p")
	_ = os.MkdirAll(dir, 0o755)
	lines := `{"type":"session","version":3,"id":"pi-cli-1","timestamp":"2026-01-02T10:00:00Z","cwd":"` + homeOverride + `/proj"}
{"type":"message","id":"m1","timestamp":"2026-01-02T10:00:01Z","message":{"role":"user","content":[{"type":"text","text":"hello with sk-proj-ABCDEFGHIJKLMNOPQRSTUV"}]}}
{"type":"message","id":"m2","timestamp":"2026-01-02T10:00:02Z","message":{"role":"assistant","content":[{"type":"text","text":"hi"}],"usage":{"input":5,"output":1}}}
`
	if err := os.WriteFile(filepath.Join(dir, "2026_pi-cli-1.jsonl"), []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runCLI(t, "doctor", "--config", cfgPath)
	if code != 0 || !strings.Contains(out, "RUNTIME") || !strings.Contains(out, "claude") || !strings.Contains(out, "pi") {
		t.Fatalf("doctor: %d %q %q", code, out, errOut)
	}
	if strings.Contains(out, homeOverride) {
		t.Fatalf("doctor leaks home path: %q", out)
	}
	code, out, errOut = runCLI(t, "preview", "--agent", "pi", "--limit", "1", "--config", cfgPath)
	if code != 0 {
		t.Fatalf("preview: %d %q", code, errOut)
	}
	var req protocol.IngestRequest
	if err := json.Unmarshal([]byte(out), &req); err != nil {
		t.Fatalf("preview json: %v\n%s", err, out)
	}
	if len(req.Sessions) != 1 || req.Sessions[0].ThreadID != "pi-cli-1" || len(req.Events) != 1 {
		t.Fatalf("preview content: %+v", req)
	}
	if strings.Contains(out, "ABCDEFGHIJKLMNOPQRSTUV") || strings.Contains(out, homeOverride) {
		t.Fatalf("preview not masked: %s", out)
	}
	if code, _, _ := runCLI(t, "preview", "--agent", "nope", "--config", cfgPath); code != 2 {
		t.Fatalf("unknown agent code = %d", code)
	}
}

func TestScanDateUsageErrors(t *testing.T) {
	for _, args := range [][]string{{"scan", "--since", "2026-02-30"}, {"scan", "--since", "2026-2-01"}, {"scan", "--full", "--since", "2026-01-01"}} {
		var out, errOut bytes.Buffer
		if code := run(context.Background(), args, &out, &errOut); code != 2 {
			t.Fatalf("%v: exit %d: %s", args, code, errOut.String())
		}
	}
}
