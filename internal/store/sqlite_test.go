package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Cybecho/agentlog/pkg/protocol"
)

func openTest(t *testing.T) *SQLiteStore {
	t.Helper()
	s, err := OpenSQLite(context.Background(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	s.now = func() time.Time { return time.Unix(1000, 0) }
	return s
}

func registerTest(t *testing.T, s *SQLiteStore, id, token string) {
	t.Helper()
	ctx := context.Background()
	code := "C" + id
	if err := s.CreatePairingCode(ctx, code, 2000, PairingOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := s.RegisterCollectorWithCode(ctx, code, 1000, Collector{ID: id, Hostname: "host-" + id, TokenHash: HashToken(token)}); err != nil {
		t.Fatal(err)
	}
}

func TestPragmasAndMigrations(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	var mode string
	if err := s.db.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal_mode=%q err=%v", mode, err)
	}
	var fk, busy, sync int
	_ = s.db.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk)
	_ = s.db.QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&busy)
	_ = s.db.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&sync)
	if fk != 1 || busy != 5000 || sync != 1 {
		t.Fatalf("fk=%d busy=%d sync=%d", fk, busy, sync)
	}
	v, err := s.SchemaVersion(ctx)
	if err != nil || v != len(migrations) {
		t.Fatalf("version=%d err=%v", v, err)
	}
	// re-running migrations is a no-op
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestPairingCodeLifecycle(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	if err := s.CreatePairingCode(ctx, "123456", 1600); err != nil {
		t.Fatal(err)
	}
	if err := s.CreatePairingCode(ctx, "123456", 1600); !errors.Is(err, ErrDuplicateKey) {
		t.Fatalf("dup: %v", err)
	}
	c := Collector{ID: "c1", TokenHash: HashToken("tok")}
	if err := s.RegisterCollectorWithCode(ctx, "000000", 1000, c); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("invalid: %v", err)
	}
	if err := s.RegisterCollectorWithCode(ctx, "123456", 1600, c); !errors.Is(err, ErrCodeExpired) {
		t.Fatalf("expired: %v", err)
	}
	if err := s.RegisterCollectorWithCode(ctx, "123456", 1000, c); err != nil {
		t.Fatal(err)
	}
	c2 := Collector{ID: "c2", TokenHash: HashToken("tok2")}
	if err := s.RegisterCollectorWithCode(ctx, "123456", 1001, c2); !errors.Is(err, ErrCodeUsed) {
		t.Fatalf("used: %v", err)
	}
	if _, err := s.GetCollector(ctx, "c2"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("c2 must not exist: %v", err)
	}
}

func TestCollectorAdminOps(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	registerTest(t, s, "c1", "tok1")

	got, err := s.GetCollectorByTokenHash(ctx, HashToken("tok1"))
	if err != nil || got.ID != "c1" || got.Approved {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	ap, err := s.ApproveCollector(ctx, "c1", "Desk", "#112233")
	if err != nil || !ap.Approved || ap.Name != "Desk" || ap.Color != "#112233" {
		t.Fatalf("approve=%+v err=%v", ap, err)
	}
	if _, err := s.ApproveCollector(ctx, "nope", "", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("approve missing: %v", err)
	}
	if err := s.RotateCollectorToken(ctx, "c1", HashToken("tok1b")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetCollectorByTokenHash(ctx, HashToken("tok1")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old token must fail: %v", err)
	}
	if err := s.RevokeCollector(ctx, "c1"); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetCollector(ctx, "c1")
	if !got.Revoked {
		t.Fatal("expected revoked")
	}

	// delete cascades sessions/events
	if _, err := s.UpsertEvents(ctx, "c1", []protocol.UsageEvent{{Agent: "claude", ThreadID: "t", SourceEventID: "e", EventTS: 10}}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteCollector(ctx, "c1"); err != nil {
		t.Fatal(err)
	}
	evs, _ := s.ListEvents(ctx, EventFilter{})
	if len(evs) != 0 {
		t.Fatalf("events not cascaded: %d", len(evs))
	}
	if err := s.DeleteCollector(ctx, "c1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
}

func TestSessionStaleProtection(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	registerTest(t, s, "c1", "tok")
	m := protocol.SessionMeta{Agent: "claude", ThreadID: "t1", SourceSeq: 5, Title: "v5",
		Evidence: protocol.SessionEvidence{FilesTouched: []string{"a.go"}}}
	acc, stale, err := s.UpsertSessions(ctx, "c1", []protocol.SessionMeta{m})
	if err != nil || acc != 1 || stale != 0 {
		t.Fatalf("acc=%d stale=%d err=%v", acc, stale, err)
	}
	old := m
	old.SourceSeq, old.Title = 3, "v3"
	same := m
	same.Title = "v5b"
	acc, stale, err = s.UpsertSessions(ctx, "c1", []protocol.SessionMeta{old, same})
	if err != nil || acc != 1 || stale != 1 {
		t.Fatalf("acc=%d stale=%d err=%v", acc, stale, err)
	}
	ss, _ := s.ListSessions(ctx, SessionFilter{CollectorID: "c1"})
	if len(ss) != 1 || ss[0].Title != "v5b" || ss[0].SourceSeq != 5 || ss[0].Evidence.FilesTouched[0] != "a.go" {
		t.Fatalf("sessions=%+v", ss)
	}
	if _, _, err := s.UpsertSessions(ctx, "c1", []protocol.SessionMeta{{Agent: "claude"}}); err == nil {
		t.Fatal("expected validation error")
	}
}

func TestEventIdempotentUpsertAndTotals(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	registerTest(t, s, "c1", "tok")
	ev := protocol.UsageEvent{Agent: "codex", ThreadID: "t", SourceEventID: "e1", EventTS: 100, Model: "m",
		Tokens: protocol.TokenUsage{Input: 10, Output: 5}, ToolCounts: map[string]int{"Bash": 2}}
	for i := 0; i < 3; i++ {
		if _, err := s.UpsertEvents(ctx, "c1", []protocol.UsageEvent{ev}); err != nil {
			t.Fatal(err)
		}
	}
	ev.Tokens.Output = 7
	ev2 := ev
	ev2.SourceEventID, ev2.EventTS = "e2", 200
	if _, err := s.UpsertEvents(ctx, "c1", []protocol.UsageEvent{ev, ev2}); err != nil {
		t.Fatal(err)
	}
	evs, _ := s.ListEvents(ctx, EventFilter{CollectorID: "c1", FromTS: 100, ToTS: 200})
	if len(evs) != 1 || evs[0].Tokens.Output != 7 || evs[0].ToolCounts["Bash"] != 2 || evs[0].CollectorID != "c1" {
		t.Fatalf("events=%+v", evs)
	}
	tt, err := s.TokenTotals(ctx, EventFilter{})
	if err != nil || len(tt) != 1 || tt[0].Tokens.Input != 20 || tt[0].EventCount != 2 {
		t.Fatalf("totals=%+v err=%v", tt, err)
	}
}

func TestIngestAtomicAndHeartbeat(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	registerTest(t, s, "c1", "tok")
	hb := &protocol.HeartbeatPayload{CollectorVersion: "1.2", OutboxPending: 4, LastError: "boom",
		Runtimes: map[string]protocol.RuntimeHealth{"claude": {Installed: true, SessionCount: 2}}}
	r, err := s.Ingest(ctx, "c1", hb,
		[]protocol.SessionMeta{{Agent: "claude", ThreadID: "t"}},
		[]protocol.UsageEvent{{Agent: "claude", ThreadID: "t", SourceEventID: "e", EventTS: 5}}, 777)
	if err != nil || r.AcceptedSessions != 1 || r.AcceptedEvents != 1 {
		t.Fatalf("r=%+v err=%v", r, err)
	}
	c, _ := s.GetCollector(ctx, "c1")
	if c.LastHeartbeatAt != 777 || c.LastIngestAt != 777 || c.OutboxPending != 4 || c.LastError != "boom" ||
		c.CollectorVersion != "1.2" || c.Hostname != "host-c1" || !c.Runtimes["claude"].Installed {
		t.Fatalf("collector=%+v", c)
	}
	// invalid event rolls back the whole batch
	_, err = s.Ingest(ctx, "c1", nil,
		[]protocol.SessionMeta{{Agent: "claude", ThreadID: "t2"}},
		[]protocol.UsageEvent{{Agent: "claude", ThreadID: "t", SourceEventID: "", EventTS: 5}}, 800)
	if err == nil {
		t.Fatal("expected error")
	}
	ss, _ := s.ListSessions(ctx, SessionFilter{})
	if len(ss) != 1 {
		t.Fatalf("rollback failed: %d sessions", len(ss))
	}
	if _, err := s.Ingest(ctx, "missing", nil, nil, nil, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing collector: %v", err)
	}
}

func TestConcurrentIngest(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	registerTest(t, s, "c1", "tok")
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := s.Ingest(ctx, "c1", nil, nil, []protocol.UsageEvent{{Agent: "claude", ThreadID: "t",
				SourceEventID: string(rune('a' + i)), EventTS: int64(i + 1)}}, 1)
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	evs, _ := s.ListEvents(ctx, EventFilter{})
	if len(evs) != 20 {
		t.Fatalf("got %d events", len(evs))
	}
}

func TestBlockSummariesAndSettings(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	if err := s.UpsertBlockSummary(ctx, BlockSummary{BlockID: "b1", EvidenceHash: "h", LLMSummary: "s", Status: protocol.LLMStatusDone}); err != nil {
		t.Fatal(err)
	}
	m, err := s.GetBlockSummaries(ctx, []string{"b1", "b2"})
	if err != nil || len(m) != 1 || m["b1"].LLMSummary != "s" {
		t.Fatalf("m=%+v err=%v", m, err)
	}
	st, err := s.GetSettings(ctx)
	if err != nil || st.IdleGapMinutes != 15 || st.Timezone != "Asia/Seoul" {
		t.Fatalf("defaults=%+v err=%v", st, err)
	}
	st.IdleGapMinutes = 30
	st.LLM.APIKey = "sk-x"
	if err := s.SaveSettings(ctx, st); err != nil {
		t.Fatal(err)
	}
	st2, _ := s.GetSettings(ctx)
	if st2.IdleGapMinutes != 30 || st2.LLM.APIKey != "sk-x" || !st2.LLM.HasAPIKey {
		t.Fatalf("settings=%+v", st2)
	}
}

func TestBackupTo(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	registerTest(t, s, "c1", "tok")
	dst := filepath.Join(t.TempDir(), "backup.db")
	if err := s.BackupTo(ctx, dst); err != nil {
		t.Fatal(err)
	}
	if err := s.BackupTo(ctx, dst); err == nil {
		t.Fatal("expected error for existing destination")
	}
	b, err := OpenSQLite(ctx, dst)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if _, err := b.GetCollector(ctx, "c1"); err != nil {
		t.Fatalf("backup missing collector: %v", err)
	}
}

func TestMigrationFromV1PreservesPairingCodes(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, `CREATE TABLE schema_migrations(version INTEGER PRIMARY KEY, applied_at INTEGER NOT NULL);`+migrations[0]+`INSERT INTO schema_migrations VALUES(1,0); INSERT INTO pairing_codes(code,expires_at) VALUES('123456',2000)`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.RegisterCollectorWithCode(ctx, "123456", 1000, Collector{ID: "legacy", TokenHash: "token"}); err != nil {
		t.Fatal(err)
	}
	c, err := s.GetCollector(ctx, "legacy")
	if err != nil || !c.Approved {
		t.Fatalf("collector=%+v err=%v", c, err)
	}
	v, err := s.SchemaVersion(ctx)
	if err != nil || v != len(migrations) {
		t.Fatalf("schema version=%d want %d err=%v", v, len(migrations), err)
	}
	if err := s.UpdateCollectorIP(ctx, "legacy", "198.51.100.10"); err != nil {
		t.Fatalf("UpdateCollectorIP: %v", err)
	}
	updated, err := s.UpdateCollector(ctx, "legacy", "Lab Node", "#10b981")
	if err != nil {
		t.Fatalf("UpdateCollector: %v", err)
	}
	if updated.Name != "Lab Node" || updated.Color != "#10b981" || updated.LastIP != "198.51.100.10" {
		t.Fatalf("updated=%+v", updated)
	}
	if _, err := s.UpdateCollector(ctx, "missing", "X", "#111111"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestMigrationV4Indexes(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	for _, name := range []string{"idx_sessions_activity", "idx_sessions_collector_activity", "idx_usage_events_ts_agg"} {
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?`, name).Scan(&n); err != nil || n != 1 {
			t.Fatalf("index %s: n=%d err=%v", name, n, err)
		}
	}
	// The bucketed ActivityDays aggregation must be served by the covering index.
	rows, err := s.db.QueryContext(ctx, `EXPLAIN QUERY PLAN SELECT (event_ts / 1800) * 1800 AS bucket_ts, agent, COUNT(*),
		COALESCE(SUM(input_tokens + output_tokens + reasoning_tokens),0),
		COALESCE(SUM(input_tokens + output_tokens + reasoning_tokens + cache_read_tokens + cache_write_tokens),0)
		FROM usage_events WHERE event_ts >= 0 AND event_ts < 10 GROUP BY bucket_ts, agent`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	plan := ""
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		plan += detail + "\n"
	}
	if !strings.Contains(plan, "COVERING INDEX idx_usage_events_ts_agg") {
		t.Fatalf("plan does not use covering index:\n%s", plan)
	}
	var mmap, temp int64
	_ = s.db.QueryRowContext(ctx, `PRAGMA temp_store`).Scan(&temp)
	_ = s.db.QueryRowContext(ctx, `PRAGMA mmap_size`).Scan(&mmap)
	if temp != 2 || mmap != 134217728 {
		t.Fatalf("temp_store=%d mmap_size=%d", temp, mmap)
	}
}

func sess(agent, thread, parent string) protocol.SessionMeta {
	return protocol.SessionMeta{Schema: protocol.SchemaVersion, Agent: agent, ThreadID: thread, ParentRef: parent,
		SourceSeq: 1, StartedAt: 1, LastActivityAt: 2, Project: "p-" + thread}
}

func threadSet(ms []protocol.SessionMeta) string {
	var parts []string
	for _, m := range ms {
		parts = append(parts, m.CollectorID+"/"+m.Agent+"/"+m.ThreadID)
	}
	return strings.Join(parts, ",")
}

func TestListSessionsByThreadsParentChainsAndCycles(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	registerTest(t, s, "c1", "tok1")
	registerTest(t, s, "c2", "tok2")
	// c1/claude: leaf -> mid -> top -> root (multi-hop chain), plus an
	// unrelated session and a 3-cycle x -> y -> z -> x.
	c1 := []protocol.SessionMeta{
		sess("claude", "leaf", "mid"), sess("claude", "mid", "top"), sess("claude", "top", "root"),
		sess("claude", "root", ""), sess("claude", "other", ""),
		sess("claude", "x", "y"), sess("claude", "y", "z"), sess("claude", "z", "x"),
		sess("claude", "self", "self"), sess("claude", "orphan", "missing-parent"),
		sess("codex", "leaf", "root"), // same thread id, different agent, own chain
		sess("codex", "root", ""),
	}
	if _, err := s.Ingest(ctx, "c1", nil, c1, nil, 1000); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Ingest(ctx, "c2", nil, []protocol.SessionMeta{sess("claude", "leaf", "")}, nil, 1000); err != nil {
		t.Fatal(err)
	}

	got, err := s.ListSessionsByThreads(ctx, "c1", "claude", []string{"leaf", "leaf", ""})
	if err != nil {
		t.Fatal(err)
	}
	if want := "c1/claude/leaf,c1/claude/mid,c1/claude/root,c1/claude/top"; threadSet(got) != want {
		t.Fatalf("chain: got %s want %s", threadSet(got), want)
	}
	if got[0].Project != "p-leaf" || got[0].Schema != protocol.SchemaVersion {
		t.Fatalf("session fields not loaded: %+v", got[0])
	}

	got, err = s.ListSessionsByThreads(ctx, "c1", "claude", []string{"x", "self", "orphan"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "c1/claude/orphan,c1/claude/self,c1/claude/x,c1/claude/y,c1/claude/z"; threadSet(got) != want {
		t.Fatalf("cycle: got %s want %s", threadSet(got), want)
	}

	// No collector/agent filter: every pair is chased independently.
	got, err = s.ListSessionsByThreads(ctx, "", "", []string{"leaf"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "c1/claude/leaf,c1/claude/mid,c1/claude/root,c1/claude/top,c1/codex/leaf,c1/codex/root,c2/claude/leaf"; threadSet(got) != want {
		t.Fatalf("unfiltered: got %s want %s", threadSet(got), want)
	}

	if got, err = s.ListSessionsByThreads(ctx, "", "", nil); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty: %v %v", got, err)
	}
}

func TestListSessionsByThreadsChunking(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	registerTest(t, s, "c1", "tok1")
	var ms []protocol.SessionMeta
	var ids []string
	for i := 0; i < 1203; i++ {
		id := fmt.Sprintf("t%05d", i)
		parent := ""
		if i > 0 {
			parent = fmt.Sprintf("t%05d", i-1) // one long 1,203-hop chain
		}
		ms = append(ms, sess("claude", id, parent))
		if i%2 == 0 {
			ids = append(ids, id)
		}
	}
	if _, err := s.Ingest(ctx, "c1", nil, ms, nil, 1000); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListSessionsByThreads(ctx, "c1", "claude", ids)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(ms) {
		t.Fatalf("got %d sessions want %d", len(got), len(ms))
	}
}

// activityDaysNaive is the reference implementation: per-event date assignment in Go.
func activityDaysNaive(t *testing.T, s *SQLiteStore, from, to int64, loc *time.Location) map[string]protocol.ActivityDay {
	t.Helper()
	rows, err := s.db.Query(`SELECT event_ts, agent, input_tokens + output_tokens + reasoning_tokens,
		input_tokens + output_tokens + reasoning_tokens + cache_read_tokens + cache_write_tokens
		FROM usage_events WHERE event_ts >= ? AND event_ts < ?`, from, to)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]protocol.ActivityDay{}
	for rows.Next() {
		var ts, non, total int64
		var agent string
		if err := rows.Scan(&ts, &agent, &non, &total); err != nil {
			t.Fatal(err)
		}
		date := time.Unix(ts, 0).In(loc).Format("2006-01-02")
		d := out[date]
		d.Date = date
		d.Events++
		d.NonCacheTokens += non
		d.TotalTokens += total
		out[date] = d
	}
	return out
}

func TestActivityDaysBucketedTimezoneExact(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	registerTest(t, s, "c1", "tok1")
	seoul, _ := time.LoadLocation("Asia/Seoul")
	// 2026-12-10 00:00 KST == 2026-12-09 15:00 UTC.
	midnight := time.Date(2026, 12, 10, 0, 0, 0, 0, seoul).Unix()
	evs := []protocol.UsageEvent{
		{Agent: "claude", ThreadID: "t", SourceEventID: "a", EventTS: midnight - 1, Tokens: protocol.TokenUsage{Input: 1}},          // 23:59:59 KST Dec 9
		{Agent: "claude", ThreadID: "t", SourceEventID: "b", EventTS: midnight, Tokens: protocol.TokenUsage{Input: 10}},             // 00:00:00 KST Dec 10
		{Agent: "codex", ThreadID: "t", SourceEventID: "c", EventTS: midnight + 1799, Tokens: protocol.TokenUsage{Output: 100}},     // same bucket
		{Agent: "codex", ThreadID: "t", SourceEventID: "d", EventTS: midnight - 1800, Tokens: protocol.TokenUsage{CacheRead: 1000}}, // 23:30 KST Dec 9
	}
	if _, err := s.UpsertEvents(ctx, "c1", evs); err != nil {
		t.Fatal(err)
	}
	from, to := midnight-86400, midnight+86400
	_, _, days, err := s.ActivityDays(ctx, from, to, seoul)
	if err != nil {
		t.Fatal(err)
	}
	if len(days) != 2 || days[0].Date != "2026-12-09" || days[0].Events != 2 || days[0].NonCacheTokens != 1 || days[0].TotalTokens != 1001 ||
		strings.Join(days[0].Agents, ",") != "claude,codex" ||
		days[1].Date != "2026-12-10" || days[1].Events != 2 || days[1].NonCacheTokens != 110 || days[1].TotalTokens != 110 {
		t.Fatalf("KST days=%+v", days)
	}
	// Same events in UTC all fall on 2026-12-09.
	_, _, days, err = s.ActivityDays(ctx, from, to, time.UTC)
	if err != nil || len(days) != 1 || days[0].Date != "2026-12-09" || days[0].Events != 4 {
		t.Fatalf("UTC days=%+v err=%v", days, err)
	}

	// Randomized parity with per-event assignment across DST and odd-offset zones.
	var more []protocol.UsageEvent
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	r := uint64(42)
	for i := 0; i < 3000; i++ {
		r = r*6364136223846793005 + 1442695040888963407
		ts := base + int64(r>>33)%(365*86400)
		more = append(more, protocol.UsageEvent{Agent: []string{"claude", "codex", "gemini"}[i%3], ThreadID: "r",
			SourceEventID: fmt.Sprint("r", i), EventTS: ts, Tokens: protocol.TokenUsage{Input: int64(i % 7), CacheWrite: int64(i % 5)}})
	}
	if _, err := s.UpsertEvents(ctx, "c1", more); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Asia/Seoul", "America/New_York", "Europe/London", "Australia/Lord_Howe", "Asia/Kathmandu", "America/St_Johns", "UTC"} {
		loc, err := time.LoadLocation(name)
		if err != nil {
			t.Fatal(err)
		}
		from, to := base-86400, base+367*86400
		_, _, days, err := s.ActivityDays(ctx, from, to, loc)
		if err != nil {
			t.Fatal(err)
		}
		want := activityDaysNaive(t, s, from, to, loc)
		if len(days) != len(want) {
			t.Fatalf("%s: %d days want %d", name, len(days), len(want))
		}
		for _, d := range days {
			w := want[d.Date]
			if d.Events != w.Events || d.NonCacheTokens != w.NonCacheTokens || d.TotalTokens != w.TotalTokens {
				t.Fatalf("%s %s: got %+v want %+v", name, d.Date, d, w)
			}
		}
	}
}
