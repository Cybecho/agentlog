package adapters

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/klauspost/compress/zstd"

	"github.com/Cybecho/agentlog/pkg/protocol"
)

// All fixtures under testdata/ are fully synthetic (fake users, fake paths, fake keys).

const (
	claudeSID   = "11111111-1111-4111-8111-111111111111"
	codexLive   = "22222222-2222-4222-8222-222222222222"
	codexArch   = "33333333-3333-4333-8333-333333333333"
	codexLegacy = "44444444-4444-4444-8444-444444444444"
	agSID       = "55555555-5555-4555-8555-555555555555"
)

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.Create(target)
		if err != nil {
			return err
		}
		defer out.Close()
		_, err = io.Copy(out, in)
		return err
	})
	if err != nil {
		t.Fatalf("copy %s: %v", src, err)
	}
}

// fixtureHome lays the synthetic fixtures out like a real home directory.
func fixtureHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	copyTree(t, "testdata/claude/projects", filepath.Join(home, ".claude", "projects"))
	copyTree(t, "testdata/codex/sessions", filepath.Join(home, ".codex", "sessions"))
	copyTree(t, "testdata/antigravity/brain", filepath.Join(home, ".gemini", "antigravity-cli", "brain"))
	copyTree(t, "testdata/pi/sessions", filepath.Join(home, ".pi", "agent", "sessions"))
	copyTree(t, "testdata/omp/sessions", filepath.Join(home, ".omp", "agent", "sessions"))
	return home
}

func scan(t *testing.T, a Adapter, since int64) ScanResult {
	t.Helper()
	res, err := a.Scan(context.Background(), since)
	if err != nil {
		t.Fatalf("%s scan: %v", a.Name(), err)
	}
	for _, s := range res.Sessions {
		if err := s.Validate(); err != nil {
			t.Fatalf("%s invalid session %+v: %v", a.Name(), s, err)
		}
	}
	for _, e := range res.Events {
		if err := e.Validate(); err != nil {
			t.Fatalf("%s invalid event %+v: %v", a.Name(), e, err)
		}
	}
	return res
}

func sessionByID(t *testing.T, res ScanResult, id string) protocol.SessionMeta {
	t.Helper()
	for _, s := range res.Sessions {
		if s.ThreadID == id {
			return s
		}
	}
	t.Fatalf("session %s not found in %d sessions", id, len(res.Sessions))
	return protocol.SessionMeta{}
}

func eventsFor(res ScanResult, thread string) []protocol.UsageEvent {
	var out []protocol.UsageEvent
	for _, e := range res.Events {
		if e.ThreadID == thread {
			out = append(out, e)
		}
	}
	return out
}

func sumTokens(evs []protocol.UsageEvent) protocol.TokenUsage {
	var t protocol.TokenUsage
	for _, e := range evs {
		t.Add(e.Tokens)
	}
	return t
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// assertClean checks that serialized output carries no home paths or fixture secrets.
func assertClean(t *testing.T, home string, v any) {
	t.Helper()
	s := mustJSON(t, v)
	for _, bad := range []string{home, "/home/tester", "sk-test-FAKEKEY", "hunter2-fake", "ghp_FAKE", "OWNER-ACCOUNT", "OWNER-ORG", "fake-pass-123"} {
		if strings.Contains(s, bad) {
			t.Errorf("output leaks %q: %s", bad, s)
		}
	}
}

// ---------------- sanitize ----------------

func TestSanitizeMasksSecretsAndHome(t *testing.T) {
	z := NewSanitizer("/home/tester")
	jwt := "eyJhbGciOiJIUzI1NiJ9" + ".eyJzdWIiOiIxMjM0NTY3ODkwIn0" + ".c2lnbmF0dXJlLXRlc3Q"
	cases := map[string]string{
		"openai":   "key=" + "sk-" + "proj-ABCDEFGHIJKLMNOPQRST1234",
		"anthro":   "use " + "sk-" + "ant-api03-ABCDEFGHIJKLMNOPQRSTUV now",
		"github":   "ghp_" + strings.Repeat("A", 36),
		"google":   "AIza" + strings.Repeat("B", 35),
		"slack":    "xoxb-" + "123456789012-ABCDEFGHIJ",
		"jwt":      "token " + jwt,
		"bearer":   "Authorization: Bearer abcdef0123456789abcdef",
		"password": `password="s3cr3t value"` + " and passwd=abc123",
		"apikey":   "api_key: zzzzzzzzzzzz",
	}
	for name, in := range cases {
		out := z.Text(in)
		if !strings.Contains(out, Redacted) {
			t.Errorf("%s: not redacted: %q -> %q", name, in, out)
		}
	}
	for _, leak := range []string{"ABCDEFGHIJKLMNOPQRST1234", strings.Repeat("A", 36), "s3cr3t", "abc123", "abcdef0123456789abcdef", "zzzzzzzzzzzz", "c2lnbmF0dXJlLXRlc3Q"} {
		for _, in := range cases {
			if strings.Contains(z.Text(in), leak) {
				t.Errorf("leak %q survives in %q", leak, z.Text(in))
			}
		}
	}
	// Words that merely contain "sk-" must survive.
	if got := z.Text("run task-runner and desk-lamp"); got != "run task-runner and desk-lamp" {
		t.Errorf("false positive: %q", got)
	}
	if got := z.Text("open /home/tester/work/app/main.go and /home/other/x"); got != "open ~/work/app/main.go and ~/x" {
		t.Errorf("home not anonymized: %q", got)
	}
	if got := z.Path("/home/testerish/file"); strings.Contains(got, "/home/") {
		t.Errorf("generic home not anonymized: %q", got)
	}
	if got := z.Path(`C:\Users\Tester\proj\a.go`); !strings.HasPrefix(got, `~`) {
		t.Errorf("windows home not anonymized: %q", got)
	}
}

func TestSanitizeLengthLimitsRuneSafe(t *testing.T) {
	z := NewSanitizer("")
	long := strings.Repeat("가나다라마", 200) // 1000 multi-byte runes
	fr := z.FirstRequest(long)
	if n := utf8.RuneCountInString(fr); n != MaxFirstRequestRunes || !utf8.ValidString(fr) {
		t.Fatalf("first_request runes=%d valid=%v", n, utf8.ValidString(fr))
	}
	tail := z.LastReplyTail(long + "끝")
	if n := utf8.RuneCountInString(tail); n != MaxLastReplyTailRunes || !strings.HasSuffix(tail, "끝") {
		t.Fatalf("tail runes=%d suffix ok=%v", n, strings.HasSuffix(tail, "끝"))
	}
	if n := utf8.RuneCountInString(z.Snippet(long)); n != MaxSnippetRunes {
		t.Fatalf("snippet runes=%d", n)
	}
	var files []string
	for i := 0; i < 50; i++ {
		files = append(files, fmt.Sprintf("/tmp/f%d.go", i), fmt.Sprintf("/tmp/f%d.go", i))
	}
	got := z.Files(files)
	if len(got) != MaxFilesTouched || got[0] != "/tmp/f0.go" || got[1] != "/tmp/f1.go" {
		t.Fatalf("files dedupe/cap wrong: %d %v", len(got), got[:3])
	}
	// Truncation never splits a secret into an unmasked prefix.
	secret := strings.Repeat("x", 290) + " sk-" + "ant-ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	if strings.Contains(z.FirstRequest(secret), "sk-ant-ABC") {
		t.Fatalf("secret survived truncation")
	}
}

// ---------------- claude ----------------

func TestClaudeDedupOwnerAndSubagents(t *testing.T) {
	home := fixtureHome(t)
	a := NewClaude(Options{Home: home, IncludeSnippets: true})
	res := scan(t, a, 0)

	if len(res.Sessions) != 2 {
		t.Fatalf("want 2 sessions (main + subagent), got %d", len(res.Sessions))
	}
	main := sessionByID(t, res, claudeSID)
	if main.Title != "Fix login bug" || main.Project != "demo-app" || main.Evidence.GitBranch != "feature/login" {
		t.Errorf("main meta wrong: %+v", main)
	}
	if main.ParserVersion != ParserClaude || main.Schema != protocol.SchemaVersion {
		t.Errorf("versions wrong: %+v", main)
	}
	if main.Evidence.Errors != 1 || main.Evidence.Tools["Edit"] != 1 {
		t.Errorf("evidence wrong: %+v", main.Evidence)
	}
	if !strings.Contains(main.Evidence.FirstRequest, "fix the login bug") || !strings.Contains(main.Evidence.FirstRequest, Redacted) {
		t.Errorf("first request not sanitized: %q", main.Evidence.FirstRequest)
	}
	if main.Evidence.LastReplyTail != "Done. All tests pass." {
		t.Errorf("last reply: %q", main.Evidence.LastReplyTail)
	}
	wantFiles := []string{"~/work/demo-app/src/login.go", "~/work/demo-app/README.md"}
	if strings.Join(main.Evidence.FilesTouched, ",") != strings.Join(wantFiles, ",") {
		t.Errorf("files: %v", main.Evidence.FilesTouched)
	}

	// message.id dedup: msg_A appears on 3 lines; must count once with the final (max) usage.
	evs := eventsFor(res, claudeSID)
	if len(evs) != 2 {
		t.Fatalf("want 2 main events, got %d: %+v", len(evs), evs)
	}
	got := sumTokens(evs)
	want := protocol.TokenUsage{Input: 13, Output: 57, CacheRead: 300, CacheWrite: 20}
	if got != want {
		t.Errorf("main tokens = %+v, want %+v (no double counting)", got, want)
	}
	for _, e := range evs {
		if e.SourceEventID == "msg_A" && e.Tokens.Output != 50 {
			t.Errorf("msg_A should keep final usage, got %+v", e.Tokens)
		}
		if e.Model != "claude-test-model" {
			t.Errorf("model = %q", e.Model)
		}
	}

	// Subagent: ParentRef = parent uuid; copied parent msg_B must not be counted again.
	subID := claudeSID + "/agent-a0001"
	sub := sessionByID(t, res, subID)
	if sub.ParentRef != claudeSID || sub.Title != "Find login handler" {
		t.Errorf("subagent meta wrong: %+v", sub)
	}
	sevs := eventsFor(res, subID)
	if len(sevs) != 1 || sevs[0].SourceEventID != "msg_C" || sevs[0].Tokens.Total() != 10 {
		t.Errorf("subagent events wrong: %+v", sevs)
	}

	if res.Health.ParseErrors != 1 || !res.Health.Installed || res.Health.SessionCount != 2 {
		t.Errorf("health: %+v", res.Health)
	}
	assertClean(t, home, res.Sessions)
	assertClean(t, home, res.Events)
	if strings.Contains(mustJSON(t, res), "session-owner") {
		t.Error("session-owner content leaked")
	}
}

func TestClaudeSinceSkipsUnchanged(t *testing.T) {
	home := fixtureHome(t)
	res := scan(t, NewClaude(Options{Home: home}), 1<<40)
	if len(res.Sessions) != 0 || len(res.Events) != 0 || res.Health.SessionCount != 2 {
		t.Fatalf("future since should skip parsing: %+v", res)
	}
}

// ---------------- codex ----------------

func setupCodex(t *testing.T, home string) {
	t.Helper()
	// Archived session: zstd-compressed copy (same UUID) + a stale partial live copy.
	src := filepath.Join("testdata", "codex", "archive_src", "rollout-2026-01-01T09-00-00-"+codexArch+".jsonl")
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	archDir := filepath.Join(home, ".codex", "archived_sessions")
	if err := os.MkdirAll(archDir, 0o755); err != nil {
		t.Fatal(err)
	}
	enc, _ := zstd.NewWriter(nil)
	if err := os.WriteFile(filepath.Join(archDir, filepath.Base(src)+".zst"), enc.EncodeAll(raw, nil), 0o644); err != nil {
		t.Fatal(err)
	}
	enc.Close()
	lines := strings.SplitAfterN(string(raw), "\n", 3)
	partial := filepath.Join(home, ".codex", "sessions", "2026", "01", "01", filepath.Base(src))
	_ = os.MkdirAll(filepath.Dir(partial), 0o755)
	if err := os.WriteFile(partial, []byte(lines[0]+lines[1]), 0o644); err != nil {
		t.Fatal(err)
	}

	// state_5.sqlite with a deliberately reduced schema (defensive column handling).
	db, err := sql.Open("sqlite", filepath.Join(home, ".codex", "state_5.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE threads (id TEXT PRIMARY KEY, title TEXT NOT NULL DEFAULT '', git_branch TEXT, cwd TEXT)`,
		`CREATE TABLE thread_spawn_edges (parent_thread_id TEXT NOT NULL, child_thread_id TEXT NOT NULL PRIMARY KEY, status TEXT NOT NULL)`,
		`INSERT INTO threads VALUES ('` + codexLive + `', 'Pagination work', 'feat/pagination', '/home/tester/work/api-server')`,
		`INSERT INTO threads VALUES ('` + codexArch + `', 'Archived refactor', NULL, '/home/tester/work/api-server')`,
		`INSERT INTO thread_spawn_edges VALUES ('` + codexLive + `', '` + codexArch + `', 'completed')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCodexJSONLZstdAndState(t *testing.T) {
	home := fixtureHome(t)
	setupCodex(t, home)
	res := scan(t, NewCodex(Options{Home: home}), 0)

	if len(res.Sessions) != 3 {
		t.Fatalf("want 3 unique sessions (live, archived, legacy), got %d", len(res.Sessions))
	}
	if res.Health.SessionCount != 3 || res.Health.ParseErrors != 0 || res.Health.Mode != "files+sqlite" {
		t.Errorf("health: %+v", res.Health)
	}

	live := sessionByID(t, res, codexLive)
	if live.Title != "Pagination work" || live.Evidence.GitBranch != "feat/pagination" || live.Project != "api-server" {
		t.Errorf("live meta (state db enrichment) wrong: %+v", live)
	}
	if !strings.HasPrefix(live.Evidence.FirstRequest, "Add pagination") || !strings.Contains(live.Evidence.FirstRequest, Redacted) {
		t.Errorf("first request: %q", live.Evidence.FirstRequest)
	}
	if live.Evidence.LastReplyTail != "Pagination added." || live.Evidence.Tools["apply_patch"] != 1 || live.Evidence.Tools["shell"] != 1 {
		t.Errorf("evidence: %+v", live.Evidence)
	}
	if len(live.Evidence.FilesTouched) != 1 || live.Evidence.FilesTouched[0] != "~/work/api-server/list.go" {
		t.Errorf("files: %v", live.Evidence.FilesTouched)
	}
	// Single token source: token_usage_record of this thread only (inherited record and
	// inflated cumulative token_count are ignored).
	evs := eventsFor(res, codexLive)
	if len(evs) != 2 {
		t.Fatalf("live events: %+v", evs)
	}
	got := sumTokens(evs)
	want := protocol.TokenUsage{Input: 800, CacheRead: 700, Output: 250, Reasoning: 50}
	if got != want || got.Total() != 1800 {
		t.Errorf("live tokens = %+v (total %d), want %+v (1800)", got, got.Total(), want)
	}
	if evs[0].SourceEventID != "resp_1" || evs[0].Model != "gpt-test-1" {
		t.Errorf("event ids/model: %+v", evs[0])
	}

	// Archived (.jsonl.zst) wins over the partial live copy; same UUID, parent from spawn edges.
	arch := sessionByID(t, res, codexArch)
	if arch.ParentRef != codexLive || arch.Title != "Archived refactor" || arch.Evidence.LastReplyTail != "Archive module refactored." {
		t.Errorf("archived meta: %+v", arch)
	}
	if aevs := eventsFor(res, codexArch); len(aevs) != 2 || sumTokens(aevs).Total() != 165 {
		t.Errorf("archived events: %+v", aevs)
	}

	// Legacy schema without token_usage_record: cumulative token_count differences.
	lev := eventsFor(res, codexLegacy)
	if len(lev) != 2 || lev[0].Tokens.Total() != 100 || lev[1].Tokens.Total() != 150 || lev[1].Model != "gpt-old" {
		t.Errorf("legacy events: %+v", lev)
	}
	assertClean(t, home, res.Sessions)
}

func TestCodexWithoutStateDB(t *testing.T) {
	home := fixtureHome(t)
	res := scan(t, NewCodex(Options{Home: home}), 0)
	if len(res.Sessions) != 2 || res.Health.Mode != ModeFiles {
		t.Fatalf("jsonl-only mode: %d sessions, %+v", len(res.Sessions), res.Health)
	}
	live := sessionByID(t, res, codexLive)
	if live.Evidence.GitBranch != "main" || live.Title != "" {
		t.Errorf("jsonl-only meta: %+v", live)
	}
}

// ---------------- hermes ----------------

const hermesSchema = `
CREATE TABLE sessions (
	id TEXT PRIMARY KEY, source TEXT NOT NULL, model TEXT, parent_session_id TEXT,
	started_at REAL NOT NULL, ended_at REAL, last_activity_at REAL, title TEXT, cwd TEXT, git_branch TEXT,
	input_tokens INTEGER DEFAULT 0, output_tokens INTEGER DEFAULT 0, cache_read_tokens INTEGER DEFAULT 0,
	cache_write_tokens INTEGER DEFAULT 0, reasoning_tokens INTEGER DEFAULT 0);
CREATE TABLE messages (
	id INTEGER PRIMARY KEY AUTOINCREMENT, session_id TEXT NOT NULL, role TEXT NOT NULL, content TEXT,
	tool_calls TEXT, tool_name TEXT, timestamp REAL NOT NULL, token_count INTEGER);
CREATE TABLE session_model_usage (
	session_id TEXT NOT NULL, model TEXT NOT NULL, input_tokens INTEGER NOT NULL DEFAULT 0,
	last_seen REAL, PRIMARY KEY (session_id, model));
`

// openWALWriter creates a WAL-mode Hermes DB and keeps the writer open (no checkpoint),
// so readers must see data that lives only in the -wal file.
func openWALWriter(t *testing.T, path string) *sql.DB {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=wal_autocheckpoint(0)&_pragma=busy_timeout(3000)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(hermesSchema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func mustExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func TestHermesWALProfilesCumulativeAndGateway(t *testing.T) {
	home := t.TempDir()
	mainDB := openWALWriter(t, filepath.Join(home, ".hermes", "state.db"))
	profDB := openWALWriter(t, filepath.Join(home, ".hermes", "profiles", "work", "state.db"))
	// Duplicate registration through a symlink + targets.json must be de-duplicated by realpath.
	if err := os.Symlink(filepath.Join(home, ".hermes"), filepath.Join(home, "hermes-link")); err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Join(home, ".omh"), 0o755)
	targets := fmt.Sprintf(`{"schema_version":"omh_target_registry/v1","targets":{"t1":{"hermes_home":%q}}}`, filepath.Join(home, "hermes-link"))
	if err := os.WriteFile(filepath.Join(home, ".omh", "targets.json"), []byte(targets), 0o644); err != nil {
		t.Fatal(err)
	}

	const t0 = 1767348000.0
	mustExec(t, mainDB, `INSERT INTO sessions(id, source, model, parent_session_id, started_at, last_activity_at, title, cwd, input_tokens, output_tokens, cache_read_tokens)
		VALUES ('s-tg-1','telegram','hermes-model',NULL,?,?,'Daily brief','/home/tester/work/ops',1000,200,500)`, t0, t0+60)
	mustExec(t, mainDB, `INSERT INTO sessions(id, source, model, parent_session_id, started_at, last_activity_at, input_tokens, output_tokens)
		VALUES ('s-child','subagent','hermes-model','s-tg-1',?,?,100,10)`, t0+10, t0+50)
	mustExec(t, mainDB, `INSERT INTO messages(session_id, role, content, timestamp) VALUES
		('s-tg-1','user','check server status password=fake-pass-123',?),
		('s-tg-1','assistant','All services are healthy.',?)`, t0+1, t0+55)
	mustExec(t, mainDB, `INSERT INTO messages(session_id, role, content, tool_name, timestamp) VALUES ('s-tg-1','tool','ok','terminal',?)`, t0+30)
	mustExec(t, mainDB, `INSERT INTO messages(session_id, role, content, tool_calls, timestamp) VALUES ('s-tg-1','assistant','', ?, ?)`,
		`[{"id":"c1","function":{"name":"write_file","arguments":"{\"path\":\"/home/tester/work/ops/report.md\"}"}}]`, t0+31)
	mustExec(t, mainDB, `INSERT INTO session_model_usage(session_id, model, input_tokens, last_seen) VALUES ('s-tg-1','routed-model',1000,?)`, t0+60)
	mustExec(t, profDB, `INSERT INTO sessions(id, source, model, started_at, last_activity_at, input_tokens, output_tokens)
		VALUES ('s-desk','desktop','desk-model',?,?,300,30)`, t0, t0+20)

	if _, err := os.Stat(filepath.Join(home, ".hermes", "state.db-wal")); err != nil {
		t.Fatalf("expected live WAL file: %v", err)
	}

	snaps := NewMemorySnapshots()
	a := NewHermes(Options{Home: home, Snapshots: snaps})
	if dbs := a.DBPaths(); len(dbs) != 2 {
		t.Fatalf("want 2 unique dbs, got %v", dbs)
	}
	res := scan(t, a, 0)
	if res.Health.SessionCount != 3 || res.Health.Mode != "sqlite+cumulative" || res.Health.ParseErrors != 0 {
		t.Fatalf("health: %+v", res.Health)
	}
	tg := sessionByID(t, res, "s-tg-1")
	if tg.Gateway != "telegram" || tg.Title != "Daily brief" || tg.Project != "ops" {
		t.Errorf("telegram session: %+v", tg)
	}
	if tg.Evidence.Tools["terminal"] != 1 || len(tg.Evidence.FilesTouched) != 1 || tg.Evidence.FilesTouched[0] != "~/work/ops/report.md" {
		t.Errorf("evidence: %+v", tg.Evidence)
	}
	if !strings.Contains(tg.Evidence.FirstRequest, "password="+Redacted) || tg.Evidence.LastReplyTail != "All services are healthy." {
		t.Errorf("first/last: %+v", tg.Evidence)
	}
	if child := sessionByID(t, res, "s-child"); child.ParentRef != "s-tg-1" || child.Gateway != "subagent" {
		t.Errorf("child: %+v", child)
	}
	if desk := sessionByID(t, res, "s-desk"); desk.Gateway != "desktop" {
		t.Errorf("desktop gateway: %+v", desk)
	}
	if got := sumTokens(res.Events).Total(); got != 1700+110+330 || len(res.Events) != 3 {
		t.Fatalf("first scan tokens = %d (%d events)", got, len(res.Events))
	}
	tgEv := eventsFor(res, "s-tg-1")[0]
	if tgEv.Model != "routed-model" || tgEv.EventTS != int64(t0+55) {
		t.Errorf("tg event: %+v", tgEv)
	}
	if len(res.Snapshots) != 3 {
		t.Fatalf("snapshots: %+v", res.Snapshots)
	}
	snaps.Commit(res.Snapshots)
	assertClean(t, home, res.Sessions)

	// Unchanged totals: no new usage.
	if again := scan(t, a, int64(t0+3600)); len(again.Events) != 0 || len(again.Snapshots) != 0 {
		t.Fatalf("unchanged scan produced %+v", again.Events)
	}

	// Totals grow: only the difference is emitted, at the latest activity time.
	mustExec(t, mainDB, `UPDATE sessions SET input_tokens = 1500, output_tokens = 260, last_activity_at = ? WHERE id = 's-tg-1'`, t0+600)
	res2 := scan(t, a, int64(t0+300))
	if len(res2.Events) != 1 {
		t.Fatalf("second scan events: %+v", res2.Events)
	}
	d := res2.Events[0]
	if d.Tokens != (protocol.TokenUsage{Input: 500, Output: 60}) || d.EventTS != int64(t0+600) {
		t.Errorf("delta event: %+v", d)
	}
	// Replaying an uncommitted snapshot is idempotent (same source_event_id).
	res3 := scan(t, a, int64(t0+300))
	if len(res3.Events) != 1 || res3.Events[0].SourceEventID != d.SourceEventID {
		t.Errorf("replay not idempotent: %+v vs %+v", res3.Events, d)
	}
	if res2.Snapshots[0].Seq != 2 {
		t.Errorf("snapshot seq = %d", res2.Snapshots[0].Seq)
	}
}

func TestHermesMissingIsNotInstalled(t *testing.T) {
	res := scan(t, NewHermes(Options{Home: t.TempDir()}), 0)
	if res.Health.Installed || len(res.Sessions) != 0 {
		t.Fatalf("%+v", res)
	}
}

// ---------------- antigravity ----------------

func TestAntigravityIgnoresTranscriptFull(t *testing.T) {
	home := fixtureHome(t)
	res := scan(t, NewAntigravity(Options{Home: home, IncludeSnippets: true}), 0)
	if len(res.Sessions) != 1 || res.Health.SessionCount != 1 {
		t.Fatalf("want only the transcript.jsonl session, got %d / %+v", len(res.Sessions), res.Health)
	}
	out := mustJSON(t, res)
	for _, poison := range []string{"POISON", "999999"} {
		if strings.Contains(out, poison) {
			t.Fatalf("transcript_full.jsonl was read (%s)", poison)
		}
	}
	s := sessionByID(t, res, agSID)
	if !strings.HasPrefix(s.Evidence.FirstRequest, "Build a CLI tool") || !strings.Contains(s.Evidence.FirstRequest, Redacted) {
		t.Errorf("first request: %q", s.Evidence.FirstRequest)
	}
	if s.Project != "cli" || s.Evidence.Errors != 1 || s.Evidence.LastReplyTail != "Finished the CLI." {
		t.Errorf("meta: %+v", s)
	}
	if s.Evidence.Tools["write_to_file"] != 1 || s.Evidence.Tools["run_command"] != 1 || s.Evidence.Tools["view_file"] != 1 {
		t.Errorf("tools: %+v", s.Evidence.Tools)
	}
	if len(s.Evidence.FilesTouched) != 1 || s.Evidence.FilesTouched[0] != "~/proj/cli/main.go" {
		t.Errorf("files (view_file must not count): %v", s.Evidence.FilesTouched)
	}
	evs := eventsFor(res, agSID)
	if len(evs) != 3 {
		t.Fatalf("events: %+v", evs)
	}
	got := sumTokens(evs)
	if got != (protocol.TokenUsage{Input: 130, CacheRead: 350, Output: 35}) {
		t.Errorf("tokens: %+v", got)
	}
	for _, e := range evs {
		if e.Model != "gemini-test" {
			t.Errorf("model not carried forward: %+v", e)
		}
	}
	assertClean(t, home, res)
}

// ---------------- pi / omp ----------------

func TestPIAndOMPTreeBranchesAndCompaction(t *testing.T) {
	home := fixtureHome(t)
	for _, tc := range []struct {
		agent, id, title, model string
	}{
		{protocol.AgentPI, "pi-sess-1", "Notes summary", "pi-model-a"},
		{protocol.AgentOMP, "omp-sess-1", "OMP labelled", "omp-model-b"},
	} {
		t.Run(tc.agent, func(t *testing.T) {
			res := scan(t, NewPI(Options{Home: home}, tc.agent), 0)
			if len(res.Sessions) != 1 || res.Health.ParseErrors != 0 {
				t.Fatalf("sessions=%d health=%+v", len(res.Sessions), res.Health)
			}
			s := res.Sessions[0]
			if s.Agent != tc.agent || s.ThreadID != tc.id || s.Title != tc.title || s.Project != "notes" || s.ParserVersion != ParserPI {
				t.Errorf("meta: %+v", s)
			}
			if s.Evidence.Errors != 1 || s.Evidence.Tools["edit"] != 1 || len(s.Evidence.FilesTouched) != 1 {
				t.Errorf("evidence: %+v", s.Evidence)
			}
			// All branches counted (e2 + abandoned e3 + e4), compaction tokensBefore and
			// stand-alone usage rows excluded, duplicated e4 counted once.
			if len(res.Events) != 3 {
				t.Fatalf("events: %+v", res.Events)
			}
			got := sumTokens(res.Events)
			if got != (protocol.TokenUsage{Input: 170, Output: 17, CacheRead: 80}) || got.Total() != 267 {
				t.Errorf("tokens %+v total %d, want 267", got, got.Total())
			}
			for _, e := range res.Events {
				if e.Agent != tc.agent || e.Model != tc.model {
					t.Errorf("event agent/model: %+v", e)
				}
			}
			assertClean(t, home, res)
		})
	}
}

// ---------------- registry ----------------

func TestAllAdaptersDetectAndRuntimePathOverride(t *testing.T) {
	home := fixtureHome(t)
	all := All(Options{Home: home})
	names := map[string]bool{}
	for _, a := range all {
		names[a.Name()] = true
	}
	for _, n := range []string{protocol.AgentClaude, protocol.AgentCodex, protocol.AgentHermes, protocol.AgentAntigravity, protocol.AgentPI, protocol.AgentOMP, protocol.AgentCopilot} {
		if !names[n] {
			t.Errorf("missing adapter %s", n)
		}
	}
	// Override: point claude at an empty dir -> not installed.
	empty := t.TempDir()
	c := NewClaude(Options{Home: home, RuntimePaths: map[string][]string{protocol.AgentClaude: {empty + "/nope"}}})
	if ok, _, _ := c.Detect(context.Background()); ok {
		t.Error("override should make claude undetected")
	}
}

func TestHermesBackfillAcrossDays(t *testing.T) {
	home := t.TempDir()
	db := openWALWriter(t, filepath.Join(home, ".hermes", "state.db"))
	const start = 1767312000
	mustExec(t, db, `INSERT INTO sessions(id, source, started_at, last_activity_at, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens) VALUES ('history', 'desktop', ?, ?, 101, 17, 11, 7, 5)`, start, start+2*86400)
	for _, ts := range []int64{start, start + 30, start + 86400, start + 2*86400} {
		mustExec(t, db, `INSERT INTO messages(session_id, role, timestamp) VALUES ('history','user',?)`, ts)
	}
	snaps := NewMemorySnapshots()
	a := NewHermes(Options{Home: home, Snapshots: snaps})
	first := scan(t, a, 0)
	if len(first.Events) != 3 || sumTokens(first.Events) != (protocol.TokenUsage{Input: 101, Output: 17, CacheRead: 11, CacheWrite: 7, Reasoning: 5}) {
		t.Fatalf("bad allocation: %+v", first.Events)
	}
	snaps.Commit(first.Snapshots)
	again, err := a.ScanBackfill(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Events) != 3 {
		t.Fatalf("replay: %+v", again.Events)
	}
	for i := range first.Events {
		if first.Events[i].SourceEventID != again.Events[i].SourceEventID || first.Events[i].Tokens != again.Events[i].Tokens {
			t.Fatalf("replay mismatch: %+v %+v", first.Events, again.Events)
		}
	}
}
