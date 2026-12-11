package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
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
}
