package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cybecho/agentlog/internal/adapters"
	"github.com/Cybecho/agentlog/pkg/protocol"
)

const reconcileHermesSchema = `
CREATE TABLE sessions (
	id TEXT PRIMARY KEY, source TEXT NOT NULL, model TEXT, parent_session_id TEXT,
	started_at REAL NOT NULL, ended_at REAL, last_activity_at REAL, title TEXT, cwd TEXT, git_branch TEXT,
	input_tokens INTEGER DEFAULT 0, output_tokens INTEGER DEFAULT 0, cache_read_tokens INTEGER DEFAULT 0,
	cache_write_tokens INTEGER DEFAULT 0, reasoning_tokens INTEGER DEFAULT 0);
CREATE TABLE messages (
	id INTEGER PRIMARY KEY AUTOINCREMENT, session_id TEXT NOT NULL, role TEXT NOT NULL, content TEXT,
	tool_calls TEXT, tool_name TEXT, timestamp REAL NOT NULL, token_count INTEGER);
`

func hermesTotal(t *testing.T, s *SQLiteStore, collector string) protocol.TokenUsage {
	t.Helper()
	tt, err := s.TokenTotals(context.Background(), EventFilter{CollectorID: collector, Agent: protocol.AgentHermes})
	if err != nil {
		t.Fatal(err)
	}
	var sum protocol.TokenUsage
	for _, x := range tt {
		sum.Add(x.Tokens)
	}
	return sum
}

func ingestScan(t *testing.T, s *SQLiteStore, collector string, res adapters.ScanResult) {
	t.Helper()
	if _, err := s.Ingest(context.Background(), collector, nil, res.Sessions, res.Events, 1000); err != nil {
		t.Fatal(err)
	}
}

// TestHermesRescanDoesNotDoubleCount reproduces the production double count: a
// collector reports deltas (snap:*), then a full / --since rescan or a lost
// snapshot re-reports the whole cumulative total (hermes-backfill:* buckets,
// or a full snap:* for sessions without message timestamps). The stored
// Hermes total must equal the source sessions table, not ~2x.
func TestHermesRescanDoesNotDoubleCount(t *testing.T) {
	for _, mode := range []string{"rescan-backfill", "lost-snapshot"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s := openTest(t)
			registerTest(t, s, "c1", "tok1")

			home := t.TempDir()
			dbPath := filepath.Join(home, ".hermes", "state.db")
			if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
				t.Fatal(err)
			}
			src, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=journal_mode(WAL)")
			if err != nil {
				t.Fatal(err)
			}
			defer src.Close()
			src.SetMaxOpenConns(1)
			exec := func(q string, args ...any) {
				t.Helper()
				if _, err := src.Exec(q, args...); err != nil {
					t.Fatalf("%s: %v", q, err)
				}
			}
			exec(reconcileHermesSchema)
			const t0 = 1767348000.0
			// s1 has message timestamps (backfill buckets); s2 has none (full snap events).
			exec(`INSERT INTO sessions(id, source, started_at, last_activity_at, input_tokens, output_tokens) VALUES ('s1','cli',?,?,1000,100)`, t0, t0+60)
			exec(`INSERT INTO sessions(id, source, started_at, last_activity_at, input_tokens) VALUES ('s2','telegram',?,?,500)`, t0, t0+60)
			exec(`INSERT INTO messages(session_id, role, content, timestamp) VALUES ('s1','user','hi',?),('s1','assistant','ok',?)`, t0+1, t0+60)

			snaps := adapters.NewMemorySnapshots()
			h := adapters.NewHermes(adapters.Options{Home: home, Snapshots: snaps})

			// 1) first scan: full totals (backfill buckets for s1, snap:500 for s2)
			r1, err := h.Scan(ctx, 0)
			if err != nil {
				t.Fatal(err)
			}
			snaps.Commit(r1.Snapshots)
			ingestScan(t, s, "c1", r1)

			// 2) usage grows; incremental scan reports deltas
			exec(`UPDATE sessions SET input_tokens=1600, output_tokens=160, last_activity_at=? WHERE id='s1'`, t0+7200)
			exec(`UPDATE sessions SET input_tokens=800, last_activity_at=? WHERE id='s2'`, t0+7200)
			exec(`INSERT INTO messages(session_id, role, content, timestamp) VALUES ('s1','assistant','more',?)`, t0+7200)
			r2, err := h.Scan(ctx, int64(t0+3600))
			if err != nil {
				t.Fatal(err)
			}
			snaps.Commit(r2.Snapshots)
			ingestScan(t, s, "c1", r2)
			want := protocol.TokenUsage{Input: 1600 + 800, Output: 160}
			if got := hermesTotal(t, s, "c1"); got != want {
				t.Fatalf("after incremental scans: %+v, want %+v", got, want)
			}

			// 3) rescan: either an explicit backfill or a collector that lost its snapshots
			var r3 adapters.ScanResult
			if mode == "rescan-backfill" {
				r3, err = h.ScanBackfill(ctx, 0)
			} else {
				r3, err = adapters.NewHermes(adapters.Options{Home: home, Snapshots: adapters.NewMemorySnapshots()}).Scan(ctx, 0)
			}
			if err != nil {
				t.Fatal(err)
			}
			ingestScan(t, s, "c1", r3)
			// Re-delivery of the same batch (outbox retry) must be a no-op.
			ingestScan(t, s, "c1", r3)
			if got := hermesTotal(t, s, "c1"); got != want {
				t.Fatalf("after %s: hermes total %+v, want %+v (source sessions table)", mode, got, want)
			}

			// 4) usage keeps growing after the rescan: the next delta still counts.
			exec(`UPDATE sessions SET input_tokens=1700 WHERE id='s1'`)
			r4, err := h.Scan(ctx, 0)
			if err != nil {
				t.Fatal(err)
			}
			ingestScan(t, s, "c1", r4)
			want.Input += 100
			if mode == "lost-snapshot" {
				// h's own snapshot store still has the step-2 state: delta 100 for s1, nothing for s2.
				want = protocol.TokenUsage{Input: 1700 + 800, Output: 160}
			}
			if got := hermesTotal(t, s, "c1"); got != want {
				t.Fatalf("after growth post-%s: %+v, want %+v", mode, got, want)
			}
		})
	}
}

func tu(in, out int64) protocol.TokenUsage { return protocol.TokenUsage{Input: in, Output: out} }

func sumEff(m map[string]protocol.TokenUsage) protocol.TokenUsage {
	var t protocol.TokenUsage
	for _, v := range m {
		t.Add(v)
	}
	return t
}

func TestEffectiveHermesRule(t *testing.T) {
	cases := []struct {
		name string
		rows []hermesRow
		want protocol.TokenUsage
	}{
		{"deltas only", []hermesRow{{"snap:500:0:0:0:0", tu(500, 0)}, {"snap:800:0:0:0:0", tu(300, 0)}}, tu(800, 0)},
		{"two full snaps (no timestamps)", []hermesRow{{"snap:500:0:0:0:0", tu(500, 0)}, {"snap:800:0:0:0:0", tu(800, 0)}}, tu(800, 0)},
		{"backfill then deltas", []hermesRow{{"hermes-backfill:s:1", tu(600, 60)}, {"hermes-backfill:s:2", tu(400, 40)}, {"snap:1600:160:0:0:0", tu(600, 60)}}, tu(1600, 160)},
		{"rescan backfill over deltas", []hermesRow{{"hermes-backfill:s:1", tu(1000, 100)}, {"snap:1200:100:0:0:0", tu(200, 0)}, {"snap:1600:160:0:0:0", tu(400, 60)}, {"hermes-backfill:s:2", tu(600, 60)}}, tu(1600, 160)},
		{"growth after rescan", []hermesRow{{"hermes-backfill:s:1", tu(1600, 160)}, {"snap:1600:160:0:0:0", tu(600, 60)}, {"snap:1700:160:0:0:0", tu(100, 0)}}, tu(1700, 160)},
		{"gap is not invented", []hermesRow{{"snap:500:0:0:0:0", tu(500, 0)}, {"snap:900:0:0:0:0", tu(100, 0)}}, tu(600, 0)},
		{"other ids untouched", []hermesRow{{"msg:1", tu(7, 0)}, {"snap:bad", tu(5, 0)}, {"snap:10:0:0:0:0", tu(10, 0)}}, tu(22, 0)},
		// Known limitation: counters going down (rewind) are under-counted (900, not 1200 reported).
		{"reset undercounts", []hermesRow{{"snap:1000:0:0:0:0", tu(1000, 0)}, {"snap:100:0:0:0:0", tu(0, 0)}, {"snap:300:0:0:0:0", tu(200, 0)}}, tu(900, 0)},
	}
	for _, c := range cases {
		got := sumEff(effectiveHermes(c.rows))
		if got != c.want {
			t.Errorf("%s: got %+v want %+v", c.name, got, c.want)
		}
		// Order of rows never matters.
		rev := append([]hermesRow(nil), c.rows...)
		for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
			rev[i], rev[j] = rev[j], rev[i]
		}
		if g := sumEff(effectiveHermes(rev)); g != got {
			t.Errorf("%s: order dependent %+v vs %+v", c.name, g, got)
		}
	}
}

// Existing (pre-v6) data: double-counted rows already in usage_events are fixed
// once at startup, originals are kept, nothing is deleted, the pass is idempotent
// and reversible.
func TestHermesReconcileExistingDataOnStartup(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "agentlog.db")
	s, err := OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	registerTest(t, s, "c1", "tok1")
	ins := func(agent, thread, id string, in, out int64) {
		t.Helper()
		if _, err := s.db.Exec(`INSERT INTO usage_events(collector_id, agent, thread_id, source_event_id, event_ts, input_tokens, output_tokens)
			VALUES ('c1',?,?,?,100,?,?)`, agent, thread, id, in, out); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate a v5 database written by the old ingest path.
	for _, q := range []string{`DROP TABLE hermes_reported_events`, `DELETE FROM schema_migrations WHERE version = 6`} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	ins("hermes", "s1", "hermes-backfill:s1:1", 1600, 160)
	ins("hermes", "s1", "snap:1600:160:0:0:0", 600, 60)
	ins("hermes", "s2", "snap:500:0:0:0:0", 500, 0)
	ins("hermes", "s2", "snap:800:0:0:0:0", 800, 0)
	ins("hermes", "s3", "msg:1", 9, 0)
	ins("claude", "c", "msg_A", 70, 7)
	_ = s.Close()

	s, err = OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got := hermesTotal(t, s, "c1"); got != tu(1600+800+9, 160) {
		t.Fatalf("hermes after startup reconcile: %+v", got)
	}
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM usage_events`).Scan(&n)
	if n != 6 {
		t.Fatalf("rows deleted: %d", n)
	}
	var rin, rout int64
	_ = s.db.QueryRow(`SELECT SUM(input_tokens), SUM(output_tokens) FROM hermes_reported_events`).Scan(&rin, &rout)
	if rin != 1600+600+500+800+9 || rout != 220 {
		t.Fatalf("reported values not preserved: %d/%d", rin, rout)
	}
	if ev, _ := s.ListEvents(ctx, EventFilter{Agent: "claude"}); len(ev) != 1 || ev[0].Tokens != tu(70, 7) {
		t.Fatalf("non-hermes touched: %+v", ev)
	}
	st, err := s.ReconcileHermesUsage(ctx)
	if err != nil || st.RowsChanged != 0 || st.Threads != 3 {
		t.Fatalf("second pass not idempotent: %+v %v", st, err)
	}
	// Reversible: copying reported values back restores the original rows.
	if _, err := s.db.Exec(`UPDATE usage_events SET input_tokens = (SELECT r.input_tokens FROM hermes_reported_events r WHERE r.collector_id = usage_events.collector_id AND r.agent = usage_events.agent AND r.thread_id = usage_events.thread_id AND r.source_event_id = usage_events.source_event_id) WHERE agent = 'hermes'`); err != nil {
		t.Fatal(err)
	}
	if got := hermesTotal(t, s, "c1"); got.Input != rin {
		t.Fatalf("revert: %+v", got)
	}
}

// Reconciliation is per collector: the same thread under two collectors is not merged.
func TestHermesReconcilePerCollector(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	registerTest(t, s, "c1", "tok1")
	registerTest(t, s, "c2", "tok2")
	evs := []protocol.UsageEvent{
		{Agent: "hermes", ThreadID: "s", SourceEventID: "snap:500:0:0:0:0", EventTS: 10, Tokens: tu(500, 0)},
		{Agent: "hermes", ThreadID: "s", SourceEventID: "snap:800:0:0:0:0", EventTS: 20, Tokens: tu(800, 0)},
	}
	for _, c := range []string{"c1", "c2"} {
		if _, err := s.UpsertEvents(ctx, c, evs); err != nil {
			t.Fatal(err)
		}
		if got := hermesTotal(t, s, c); got != tu(800, 0) {
			t.Fatalf("%s: %+v", c, got)
		}
	}
}

func TestEffectiveHermesDifferentFieldSplit(t *testing.T) {
	// An old snapshot counted cache reads as input and reasoning as output.
	eff := effectiveHermes([]hermesRow{
		{id: "hermes-backfill:s:1", reported: protocol.TokenUsage{Input: 100, CacheRead: 900, Output: 40, Reasoning: 10}},
		{id: "snap:1200:60:0:0:0", reported: protocol.TokenUsage{Input: 1200, Output: 60}},
	})
	got := eff["snap:1200:60:0:0:0"]
	if got != (protocol.TokenUsage{Input: 200, Output: 10}) {
		t.Fatalf("effective = %+v, want only the uncovered 200 input and 10 output", got)
	}
}

// Rollback to a pre-v6 binary and roll-forward: rows that binary wrote straight
// into usage_events have no hermes_reported_events entry. Startup must record
// them (missing keys only, existing reported values untouched) and reconcile.
func TestHermesReconcileRecoversRowsFromOldBinary(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "agentlog.db")
	s, err := OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	registerTest(t, s, "c1", "tok1")
	// New binary: deltas reported and recorded.
	if _, err := s.UpsertEvents(ctx, "c1", []protocol.UsageEvent{
		{Agent: "hermes", ThreadID: "s1", SourceEventID: "snap:1000:100:0:0:0", EventTS: 10, Tokens: tu(1000, 100)},
		{Agent: "hermes", ThreadID: "s1", SourceEventID: "snap:1600:160:0:0:0", EventTS: 20, Tokens: tu(600, 60)},
	}); err != nil {
		t.Fatal(err)
	}
	// Old binary (rollback): a full rescan written only to usage_events.
	if _, err := s.db.Exec(`INSERT INTO usage_events(collector_id, agent, thread_id, source_event_id, event_ts, input_tokens, output_tokens)
		VALUES ('c1','hermes','s1','hermes-backfill:s1:1',30,1600,160)`); err != nil {
		t.Fatal(err)
	}
	if got := hermesTotal(t, s, "c1"); got != tu(3200, 320) {
		t.Fatalf("precondition (double count): %+v", got)
	}
	_ = s.Close()

	// Roll-forward.
	s, err = OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var n int
	var in, out int64
	_ = s.db.QueryRow(`SELECT COUNT(*), SUM(input_tokens), SUM(output_tokens) FROM hermes_reported_events WHERE collector_id='c1'`).Scan(&n, &in, &out)
	if n != 3 || in != 1000+600+1600 || out != 320 {
		t.Fatalf("reported rows after recovery: n=%d in=%d out=%d", n, in, out)
	}
	if got := hermesTotal(t, s, "c1"); got != tu(1600, 160) {
		t.Fatalf("after roll-forward: %+v, want source total", got)
	}
	// Existing reported values were not overwritten by the (effective) usage_events values.
	var rin int64
	_ = s.db.QueryRow(`SELECT input_tokens FROM hermes_reported_events WHERE source_event_id='snap:1600:160:0:0:0'`).Scan(&rin)
	if rin != 600 {
		t.Fatalf("existing reported value overwritten: %d", rin)
	}
	if st, err := s.ReconcileHermesUsage(ctx); err != nil || st.RowsChanged != 0 {
		t.Fatalf("not idempotent: %+v %v", st, err)
	}
}

// capCheck asserts the thread-cap invariant and that backfill rows are untouched.
func capCheck(t *testing.T, name string, rows []hermesRow) map[string]protocol.TokenUsage {
	t.Helper()
	eff := effectiveHermes(rows)
	var b protocol.TokenUsage
	var maxCum, total int64
	for _, r := range rows {
		if strings.HasPrefix(r.id, hermesBackfillPrefix) {
			b.Add(r.reported)
			if eff[r.id] != r.reported {
				t.Errorf("%s: backfill row %s changed: %+v", name, r.id, eff[r.id])
			}
		} else if cum, ok := parseHermesSnapID(r.id); ok {
			maxCum = max(maxCum, capMeasure(cum))
			if e := eff[r.id]; e.Input > r.reported.Input || e.Output > r.reported.Output || e.CacheRead > r.reported.CacheRead || e.CacheWrite > r.reported.CacheWrite || e.Reasoning > r.reported.Reasoning {
				t.Errorf("%s: snap %s increased: %+v > %+v", name, r.id, e, r.reported)
			}
		}
		total += capMeasure(eff[r.id])
	}
	if limit := max(capMeasure(b), maxCum); total > limit {
		t.Errorf("%s: thread total %d exceeds max(B, max cum) = %d", name, total, limit)
	}
	return eff
}

func TestHermesThreadCapCategoryMoves(t *testing.T) {
	// Example 1 (rehearsal): full snapshot, then a backfill that moved tokens into cache_read.
	ex1 := []hermesRow{
		{"snap:4023078:29154:0:0:0", protocol.TokenUsage{Input: 4023078, Output: 29154}},
		{"hermes-backfill:s:1", protocol.TokenUsage{Input: 241661, Output: 20768, CacheRead: 3199488}},
	}
	eff := capCheck(t, "example 1", ex1)
	if total := capMeasure(sumEff(eff)); total != 4023078+29154 {
		t.Errorf("example 1 total = %d, want max cum %d", total, 4023078+29154)
	}

	// Example 2 (rehearsal): 24.7M backfill, then a smaller snapshot in other categories.
	ex2 := []hermesRow{
		{"hermes-backfill:s:1", protocol.TokenUsage{Input: 24_000_000, Output: 700_000}},
		{"snap:257538:15926:3529216:0:0", protocol.TokenUsage{Input: 257538, Output: 15926, CacheRead: 3529216}},
	}
	eff = capCheck(t, "example 2", ex2)
	if got := eff["snap:257538:15926:3529216:0:0"]; capMeasure(got) != 0 {
		t.Errorf("example 2 snap keeps %+v, want 0 (covered by the 24.7M backfill)", got)
	}

	// Tokens moved across groups (prompt <-> output): the group rule alone keeps
	// the snap prompt as uncovered; the cap removes it.
	cross := []hermesRow{
		{"hermes-backfill:s:1", protocol.TokenUsage{Input: 100, Output: 24_700_000}},
		{"snap:257538:15926:3529216:0:0", protocol.TokenUsage{Input: 257538, Output: 15926, CacheRead: 3529216}},
	}
	eff = capCheck(t, "cross-group", cross)
	if total := capMeasure(sumEff(eff)); total != 24_700_100 {
		t.Errorf("cross-group total = %d, want B = 24700100", total)
	}

	// Growth after a backfill is still counted (cap = max snapshot cumulative).
	growth := []hermesRow{
		{"hermes-backfill:s:1", protocol.TokenUsage{Input: 1000, Output: 100}},
		{"snap:1500:150:0:0:0", protocol.TokenUsage{Input: 500, Output: 50}},
	}
	if total := capMeasure(sumEff(capCheck(t, "growth", growth))); total != 1650 {
		t.Errorf("growth total = %d, want 1650", total)
	}

	// No backfill: the cap does not apply (normal case unchanged), even if
	// category moves make deltas exceed the largest cumulative.
	noBackfill := []hermesRow{
		{"snap:1000:0:0:0:0", tu(1000, 0)},
		{"snap:0:1500:0:0:0", tu(0, 1500)},
	}
	if total := capMeasure(sumEff(effectiveHermes(noBackfill))); total != 2500 {
		t.Errorf("no-backfill total = %d, want unchanged 2500 (a cap would give 1500)", total)
	}
}

// The cap runs through the store path too: idempotent, originals preserved, no deletes.
func TestHermesThreadCapInStore(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	registerTest(t, s, "c1", "tok1")
	evs := []protocol.UsageEvent{
		{Agent: "hermes", ThreadID: "s", SourceEventID: "snap:4023078:29154:0:0:0", EventTS: 10, Tokens: protocol.TokenUsage{Input: 4023078, Output: 29154}},
		{Agent: "hermes", ThreadID: "s", SourceEventID: "hermes-backfill:s:1", EventTS: 20, Tokens: protocol.TokenUsage{Input: 241661, Output: 20768, CacheRead: 3199488}},
	}
	for i := 0; i < 2; i++ {
		if _, err := s.UpsertEvents(ctx, "c1", evs); err != nil {
			t.Fatal(err)
		}
		if got := capMeasure(hermesTotal(t, s, "c1")); got != 4023078+29154 {
			t.Fatalf("pass %d: stored total %d", i, got)
		}
	}
	if st, err := s.ReconcileHermesUsage(ctx); err != nil || st.RowsChanged != 0 {
		t.Fatalf("not idempotent: %+v %v", st, err)
	}
	var n int
	var in int64
	_ = s.db.QueryRow(`SELECT COUNT(*), SUM(input_tokens) FROM hermes_reported_events`).Scan(&n, &in)
	if n != 2 || in != 4023078+241661 {
		t.Fatalf("originals: n=%d input=%d", n, in)
	}
	if ev, _ := s.ListEvents(ctx, EventFilter{Agent: "hermes"}); len(ev) != 2 {
		t.Fatalf("rows: %d", len(ev))
	}
}
