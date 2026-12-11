package edge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Cybecho/agentlog/internal/adapters"
	"github.com/Cybecho/agentlog/pkg/protocol"
)

// ---------- config ----------

func TestConfigLoadSaveDefaults(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "config.json")
	cfg, err := LoadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Paired() || cfg.ScanInterval() != 300 || cfg.HeartbeatInterval() != 60 {
		t.Fatalf("defaults: %+v", cfg)
	}
	cfg.ServerURL, cfg.Token, cfg.CollectorID = "https://example.test", "tok", "col-1"
	cfg.ExcludedProjects = []string{"secret-*", "Private"}
	cfg.RuntimePaths = map[string][]string{"claude": {"~/x"}}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("config perms = %v", st.Mode().Perm())
	}
	again, err := LoadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if !again.Paired() || again.CollectorID != "col-1" || again.RuntimePaths["claude"][0] != "~/x" {
		t.Fatalf("reloaded: %+v", again)
	}
	for proj, want := range map[string]bool{"secret-app": true, "private": true, "public": false, "": false} {
		if got := again.IsExcluded(proj); got != want {
			t.Errorf("IsExcluded(%q) = %v", proj, got)
		}
	}
	entries, _ := os.ReadDir(filepath.Dir(p))
	if len(entries) != 1 {
		t.Errorf("temp files left behind: %v", entries)
	}
}

// ---------- client ----------

func TestValidateServerURLPolicy(t *testing.T) {
	cases := []struct {
		url   string
		allow bool
		ok    bool
	}{
		{"https://agentlog.example.com", false, true},
		{"http://agentlog.example.com", false, false},
		{"http://agentlog.example.com", true, true},
		{"http://localhost:8080", false, true},
		{"http://127.0.0.5:8080", false, true},
		{"http://[::1]:8080", false, true},
		{"http://10.1.2.3", false, true},
		{"http://172.16.0.1", false, true},
		{"http://172.31.255.255", false, true},
		{"http://172.32.0.1", false, false},
		{"http://192.168.1.10", false, true},
		{"http://100.64.0.1", false, true},
		{"http://100.127.255.254", false, true},
		{"http://100.128.0.1", false, false},
		{"http://8.8.8.8", false, false},
		{"ftp://10.0.0.1", true, false},
		{"https://user:pw@example.com", false, false},
		{"not a url", false, false},
	}
	for _, c := range cases {
		_, err := ValidateServerURL(c.url, c.allow)
		if (err == nil) != c.ok {
			t.Errorf("ValidateServerURL(%q, %v) err=%v, want ok=%v", c.url, c.allow, err, c.ok)
		}
	}
}

// fakeServer records ingest requests and can be switched offline.
type fakeServer struct {
	mu       sync.Mutex
	offline  bool
	requests []protocol.IngestRequest
	auth     []string
	srv      *httptest.Server
}

func newFakeServer(t *testing.T) *fakeServer {
	f := &fakeServer{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+PathPairRegister, func(w http.ResponseWriter, r *http.Request) {
		var req protocol.PairRegisterRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Code != "123456" {
			http.Error(w, `{"error":"bad code"}`, http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(protocol.PairRegisterResponse{CollectorID: "col-1", Token: "secret-token", Status: "pending"})
	})
	mux.HandleFunc("POST "+PathIngest, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.offline {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		var req protocol.IngestRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.requests = append(f.requests, req)
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		_ = json.NewEncoder(w).Encode(protocol.IngestResponse{OK: true, AcceptedSessions: len(req.Sessions), AcceptedEvents: len(req.Events), ServerTime: time.Now().Unix()})
	})
	f.srv = httptest.NewServer(mux) // 127.0.0.1 -> plain http allowed (loopback)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeServer) setOffline(v bool) {
	f.mu.Lock()
	f.offline = v
	f.mu.Unlock()
}

func (f *fakeServer) snapshot() ([]protocol.IngestRequest, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]protocol.IngestRequest(nil), f.requests...), append([]string(nil), f.auth...)
}

func TestClientPairAndIngest(t *testing.T) {
	fs := newFakeServer(t)
	c := &Client{Version: "test"}
	resp, err := c.Pair(context.Background(), fs.srv.URL, "123456")
	if err != nil || resp.CollectorID != "col-1" || resp.Token != "secret-token" {
		t.Fatalf("pair: %+v %v", resp, err)
	}
	if _, err := c.Pair(context.Background(), fs.srv.URL, "000000"); err == nil {
		t.Fatal("bad code should fail")
	} else {
		var he *HTTPError
		if !errors.As(err, &he) || he.Status != http.StatusUnauthorized {
			t.Fatalf("want HTTPError 401, got %v", err)
		}
	}
	c.BaseURL, c.Token = fs.srv.URL, resp.Token
	out, err := c.SendIngest(context.Background(), protocol.IngestRequest{Events: []protocol.UsageEvent{{Agent: "claude", ThreadID: "t", SourceEventID: "e", EventTS: 1}}})
	if err != nil || !out.OK || out.AcceptedEvents != 1 {
		t.Fatalf("ingest: %+v %v", out, err)
	}
	reqs, auth := fs.snapshot()
	if reqs[0].Schema != protocol.SchemaVersion || auth[0] != "Bearer secret-token" {
		t.Fatalf("schema/auth: %+v %v", reqs[0].Schema, auth)
	}
	// Plain http to a public host is refused before any network I/O.
	pub := &Client{BaseURL: "http://8.8.8.8", Token: "x"}
	if _, err := pub.SendIngest(context.Background(), protocol.IngestRequest{}); err == nil || !strings.Contains(err.Error(), "refusing plain http") {
		t.Fatalf("expected https enforcement, got %v", err)
	}
}

// ---------- outbox ----------

func TestOutboxAckOnlyDeletesAcked(t *testing.T) {
	st, err := OpenStore(filepath.Join(t.TempDir(), "edge.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	snap := adapters.HermesSnapshot{DBPath: "/x/state.db", SessionID: "s1", Tokens: protocol.TokenUsage{Input: 5}, Seq: 1}
	if err := st.Commit(ctx, [][]byte{[]byte(`{"a":1}`), []byte(`{"a":2}`)}, map[string]any{"since:claude": sinceCheckpoint{SinceTS: 42}}, []adapters.HermesSnapshot{snap}); err != nil {
		t.Fatal(err)
	}
	rows, _ := st.Pending(ctx, 10)
	if len(rows) != 2 {
		t.Fatalf("pending = %d", len(rows))
	}
	if err := st.MarkFailed(ctx, rows[0].ID, errors.New("boom Bearer abcdefghijkl")); err != nil {
		t.Fatal(err)
	}
	if err := st.Ack(ctx, rows[1].ID); err != nil {
		t.Fatal(err)
	}
	rows, _ = st.Pending(ctx, 10)
	if len(rows) != 1 || rows[0].Attempts != 1 || strings.Contains(rows[0].LastError, "abcdefghijkl") {
		t.Fatalf("after ack/fail: %+v", rows)
	}
	var cp sinceCheckpoint
	if ok, err := st.GetCheckpoint(ctx, "since:claude", &cp); !ok || err != nil || cp.SinceTS != 42 {
		t.Fatalf("checkpoint: %v %v %+v", ok, err, cp)
	}
	tok, seq, ok, err := st.GetSnapshot(ctx, "/x/state.db", "s1")
	if !ok || err != nil || seq != 1 || tok.Input != 5 {
		t.Fatalf("snapshot: %+v %d %v %v", tok, seq, ok, err)
	}
	if _, _, ok, _ := st.GetSnapshot(ctx, "/x/state.db", "nope"); ok {
		t.Fatal("unexpected snapshot")
	}
}

// ---------- scanner ----------

// fakeAdapter returns canned results and counts calls/since values.
type fakeAdapter struct {
	name   string
	res    adapters.ScanResult
	err    error
	sinces []int64
	mu     sync.Mutex
}

func (f *fakeAdapter) Name() string { return f.name }
func (f *fakeAdapter) Detect(context.Context) (bool, []string, string) {
	return true, []string{"/fake"}, "files"
}
func (f *fakeAdapter) Scan(_ context.Context, since int64) (adapters.ScanResult, error) {
	f.mu.Lock()
	f.sinces = append(f.sinces, since)
	f.mu.Unlock()
	r := f.res
	r.Health = protocol.RuntimeHealth{Installed: true, SessionCount: len(r.Sessions), Mode: "files"}
	return r, f.err
}

func sess(agent, id, parent, project string) protocol.SessionMeta {
	return protocol.SessionMeta{Schema: protocol.SchemaVersion, Agent: agent, ThreadID: id, ParentRef: parent, Project: project, SourceSeq: 1, StartedAt: 100, LastActivityAt: 200}
}

func ev(agent, thread, id string, in int64) protocol.UsageEvent {
	return protocol.UsageEvent{Agent: agent, ThreadID: thread, SourceEventID: id, EventTS: 150, Tokens: protocol.TokenUsage{Input: in}}
}

func newTestScanner(t *testing.T, url string, fa ...adapters.Adapter) (*Scanner, *Store) {
	t.Helper()
	st, err := OpenStore(filepath.Join(t.TempDir(), "edge.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := &Config{ServerURL: url, Token: "secret-token", CollectorID: "col-1", ExcludedProjects: []string{"private-*"}}
	sc := &Scanner{Cfg: cfg, Store: st, Client: NewClient(cfg, "test"), Adapters: fa, Version: "test", Now: func() time.Time { return time.Unix(10_000, 0) }}
	return sc, st
}

func TestScannerOfflineRetainsThenDelivers(t *testing.T) {
	fs := newFakeServer(t)
	fa := &fakeAdapter{name: "claude", res: adapters.ScanResult{
		Sessions: []protocol.SessionMeta{sess("claude", "t1", "", "demo"), sess("claude", "t2", "", "private-x"), sess("claude", "t3", "t2", "")},
		Events:   []protocol.UsageEvent{ev("claude", "t1", "e1", 10), ev("claude", "t2", "e2", 20), ev("claude", "t3", "e3", 30)},
	}}
	hm := &fakeAdapter{name: "hermes", res: adapters.ScanResult{
		Sessions:  []protocol.SessionMeta{sess("hermes", "h1", "", "ops")},
		Events:    []protocol.UsageEvent{ev("hermes", "h1", "snap:1", 5)},
		Snapshots: []adapters.HermesSnapshot{{DBPath: "/db", SessionID: "h1", Tokens: protocol.TokenUsage{Input: 5}, Seq: 1}},
	}}
	sc, st := newTestScanner(t, fs.srv.URL, fa, hm)
	ctx := context.Background()

	// Offline: everything stays in the outbox, checkpoints and snapshots are committed.
	fs.setOffline(true)
	rep, err := sc.ScanOnce(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Sent != 0 || rep.Pending != 1 || rep.SendError == "" || rep.Excluded != 2 || rep.Sessions != 2 || rep.Events != 2 {
		t.Fatalf("offline report: %+v", rep)
	}
	if _, _, ok, _ := st.GetSnapshot(ctx, "/db", "h1"); !ok {
		t.Fatal("hermes snapshot not committed with outbox rows")
	}
	var cp sinceCheckpoint
	if ok, _ := st.GetCheckpoint(ctx, "since:claude", &cp); !ok || cp.SinceTS != 10_000-checkpointOverlapSec {
		t.Fatalf("checkpoint: %+v", cp)
	}
	rows, _ := st.Pending(ctx, 10)
	if rows[0].Attempts != 1 {
		t.Fatalf("attempts: %+v", rows[0])
	}

	// Online: the retained row is re-sent (with heartbeat) and only then deleted.
	fs.setOffline(false)
	fa.res = adapters.ScanResult{} // nothing new
	hm.res = adapters.ScanResult{}
	rep, err = sc.ScanOnce(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Pending != 0 || rep.SendError != "" || rep.Sent != 1 {
		t.Fatalf("online report: %+v", rep)
	}
	if got := fa.sinces; len(got) != 2 || got[0] != 0 || got[1] != 10_000-checkpointOverlapSec {
		t.Fatalf("incremental since values: %v", got)
	}
	reqs, _ := fs.snapshot()
	if len(reqs) != 1 {
		t.Fatalf("requests: %d", len(reqs))
	}
	r := reqs[0]
	if r.Heartbeat == nil || r.Heartbeat.CollectorVersion != "test" || r.Heartbeat.Runtimes["claude"].Installed != true {
		t.Fatalf("heartbeat missing/incomplete: %+v", r.Heartbeat)
	}
	threads := map[string]bool{}
	for _, s := range r.Sessions {
		threads[s.ThreadID] = true
		if s.CollectorID != "col-1" {
			t.Errorf("collector id not set: %+v", s)
		}
	}
	for _, e := range r.Events {
		threads[e.ThreadID] = true
	}
	if threads["t2"] || threads["t3"] || !threads["t1"] || !threads["h1"] {
		t.Fatalf("exclusion (incl. child of excluded) failed: %v", threads)
	}

	// Empty outbox: heartbeat-only request.
	if _, err := sc.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	reqs, _ = fs.snapshot()
	if last := reqs[len(reqs)-1]; last.Heartbeat == nil || len(last.Sessions)+len(last.Events) != 0 {
		t.Fatalf("heartbeat-only request: %+v", last)
	}
	if s := sc.LoadStatus(ctx); s.LastAckAt == 0 || s.LastSendError != "" {
		t.Fatalf("status: %+v", s)
	}
}

func TestScannerPausedAndDryRun(t *testing.T) {
	fs := newFakeServer(t)
	fa := &fakeAdapter{name: "claude", res: adapters.ScanResult{Sessions: []protocol.SessionMeta{sess("claude", "t1", "", "demo")}}}
	sc, st := newTestScanner(t, fs.srv.URL, fa)
	ctx := context.Background()

	sc.Cfg.Paused = true
	rep, err := sc.ScanOnce(ctx, false)
	if err != nil || !rep.Paused || len(fa.sinces) != 0 {
		t.Fatalf("paused: %+v %v (scans=%d)", rep, err, len(fa.sinces))
	}
	reqs, _ := fs.snapshot()
	if len(reqs) != 1 || reqs[0].Heartbeat == nil || !reqs[0].Heartbeat.Paused {
		t.Fatalf("paused heartbeat: %+v", reqs)
	}

	sc.Cfg.Paused = false
	rep, err = sc.ScanOnce(ctx, true)
	if err != nil || !rep.DryRun || rep.Sessions != 1 {
		t.Fatalf("dry run: %+v %v", rep, err)
	}
	if n, _ := st.PendingCount(ctx); n != 0 {
		t.Fatalf("dry run enqueued %d rows", n)
	}
	if ok, _ := st.GetCheckpoint(ctx, "since:claude", &sinceCheckpoint{}); ok {
		t.Fatal("dry run advanced checkpoint")
	}
}

func TestScannerAdapterErrorKeepsCheckpoint(t *testing.T) {
	fs := newFakeServer(t)
	fa := &fakeAdapter{name: "codex", err: errors.New("disk on fire")}
	sc, st := newTestScanner(t, fs.srv.URL, fa)
	rep, err := sc.ScanOnce(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Errors) != 1 || rep.Health["codex"].ParseErrors != 1 {
		t.Fatalf("report: %+v", rep)
	}
	if ok, _ := st.GetCheckpoint(context.Background(), "since:codex", &sinceCheckpoint{}); ok {
		t.Fatal("checkpoint advanced despite adapter error")
	}
}

func TestBuildPayloadsKeepsThreadsTogether(t *testing.T) {
	var sessions []protocol.SessionMeta
	var events []protocol.UsageEvent
	for i := 0; i < 5; i++ {
		id := string(rune('a' + i))
		sessions = append(sessions, sess("claude", id, "", ""))
		for j := 0; j < 3; j++ {
			events = append(events, ev("claude", id, id+string(rune('0'+j)), 1))
		}
	}
	reqs := BuildPayloads(sessions, events, 8)
	total := 0
	for _, r := range reqs {
		if n := len(r.Sessions) + len(r.Events); n > 8 {
			t.Fatalf("payload too big: %d", n)
		}
		if r.Schema != protocol.SchemaVersion {
			t.Fatal("schema missing")
		}
		total += len(r.Sessions) + len(r.Events)
		// A thread's session must be in the request that carries its first event.
		have := map[string]bool{}
		for _, s := range r.Sessions {
			have[s.ThreadID] = true
		}
		for _, e := range r.Events {
			if !have[e.ThreadID] && e.SourceEventID[1] == '0' {
				t.Fatalf("event %s without its session", e.SourceEventID)
			}
		}
	}
	if total != 20 {
		t.Fatalf("lost items: %d", total)
	}
}

// End-to-end with real adapters on an empty home: nothing installed, heartbeat still flows.
func TestNewScannerRealAdaptersEmptyHome(t *testing.T) {
	fs := newFakeServer(t)
	cfg := &Config{ServerURL: fs.srv.URL, Token: "t", CollectorID: "c"}
	st, err := OpenStore(filepath.Join(t.TempDir(), "edge.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sc := NewScanner(cfg, st, NewClient(cfg, "test"), "test", t.TempDir())
	if len(sc.Adapters) != 6 {
		t.Fatalf("adapters: %d", len(sc.Adapters))
	}
	rep, err := sc.ScanOnce(context.Background(), false)
	if err != nil || rep.SendError != "" || rep.Sessions != 0 {
		t.Fatalf("%+v %v", rep, err)
	}
	reqs, _ := fs.snapshot()
	if len(reqs) != 1 || reqs[0].Heartbeat == nil || len(reqs[0].Heartbeat.Runtimes) != 6 {
		t.Fatalf("heartbeat: %+v", reqs)
	}
}

func TestForcedScanOptions(t *testing.T) {
	fa := &fakeAdapter{name: "claude"}
	sc, st := newTestScanner(t, "", fa)
	ctx := context.Background()
	if err := st.SetCheckpoint(ctx, "since:claude", sinceCheckpoint{SinceTS: 1234}); err != nil {
		t.Fatal(err)
	}
	for _, opt := range []ScanOptions{{}, {Full: true}, {SinceTS: 5678}} {
		if _, err := sc.Collect(ctx, true, opt); err != nil {
			t.Fatal(err)
		}
	}
	if len(fa.sinces) != 3 || fa.sinces[0] != 1234 || fa.sinces[1] != 0 || fa.sinces[2] != 5678 {
		t.Fatalf("since values: %v", fa.sinces)
	}
}

func TestScanProgress(t *testing.T) {
	fs := newFakeServer(t)
	fa := &fakeAdapter{name: "claude", res: adapters.ScanResult{Events: []protocol.UsageEvent{ev("claude", "t1", "e1", 1)}}}
	sc, _ := newTestScanner(t, fs.srv.URL, fa)
	var progress bytes.Buffer
	rep, err := sc.ScanOnce(context.Background(), false, ScanOptions{Progress: &progress})
	if err != nil || rep.SendError != "" || !strings.Contains(progress.String(), "batch 1/1 (events sent: 1/1)") {
		t.Fatalf("report=%+v progress=%q err=%v", rep, progress.String(), err)
	}
}
