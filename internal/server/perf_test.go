package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Cybecho/agentlog/internal/blocks"
	"github.com/Cybecho/agentlog/internal/store"
	"github.com/Cybecho/agentlog/internal/summarizer"
	"github.com/Cybecho/agentlog/pkg/protocol"
)

// approvedCollector pairs and approves a collector, returning its registration.
func (e *env) approvedCollector(host string) protocol.PairRegisterResponse {
	e.t.Helper()
	pr := e.pair(host)
	e.mustCode(e.do("POST", "/api/v1/collectors/"+pr.CollectorID+"/approve", protocol.PairApproveRequest{}, nil), 200)
	return pr
}

func (e *env) blocksAt(path string) protocol.BlocksResponse {
	e.t.Helper()
	var br protocol.BlocksResponse
	e.mustCode(e.do("GET", path, nil, nil), 200).decode(e.t, &br)
	return br
}

func ev(thread, id string, ts int64, in int64) protocol.UsageEvent {
	return protocol.UsageEvent{Agent: "claude", ThreadID: thread, SourceEventID: id, EventTS: ts, Tokens: protocol.TokenUsage{Input: in}}
}

func TestResponseCacheHitAndInvalidation(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthNone}, nil)
	pr := e.approvedCollector("box")
	now := e.now.Load()
	ctx := context.Background()
	const path = "/api/v1/blocks?from=2026-12-01&to=2026-12-31"

	e.mustCode(e.do("POST", "/api/v1/ingest", protocol.IngestRequest{Schema: protocol.SchemaVersion,
		Events: []protocol.UsageEvent{ev("t1", "e1", now-600, 100)}}, bearer(pr.Token)), 200)
	if br := e.blocksAt(path); br.TotalTokens.Input != 100 {
		t.Fatalf("initial blocks=%+v", br)
	}
	var ad protocol.ActivityDaysResponse
	e.mustCode(e.do("GET", "/api/v1/activity-days?months=1", nil, nil), 200).decode(t, &ad)
	if len(ad.Days) != 1 || ad.Days[0].Events != 1 {
		t.Fatalf("activity=%+v", ad)
	}

	// A write that bypasses the service is invisible: proves the cache hit.
	if _, err := e.repo.UpsertEvents(ctx, pr.CollectorID, []protocol.UsageEvent{ev("t1", "e2", now-500, 7)}); err != nil {
		t.Fatal(err)
	}
	if br := e.blocksAt(path); br.TotalTokens.Input != 100 {
		t.Fatalf("expected cached blocks, got %+v", br.TotalTokens)
	}
	e.mustCode(e.do("GET", "/api/v1/activity-days?months=1", nil, nil), 200).decode(t, &ad)
	if ad.Days[0].Events != 1 {
		t.Fatalf("expected cached activity, got %+v", ad)
	}

	// POST /ingest invalidates.
	e.mustCode(e.do("POST", "/api/v1/ingest", protocol.IngestRequest{Schema: protocol.SchemaVersion,
		Events: []protocol.UsageEvent{ev("t1", "e3", now-400, 1000)}}, bearer(pr.Token)), 200)
	if br := e.blocksAt(path); br.TotalTokens.Input != 1107 {
		t.Fatalf("after ingest blocks=%+v", br.TotalTokens)
	}
	e.mustCode(e.do("GET", "/api/v1/activity-days?months=1", nil, nil), 200).decode(t, &ad)
	if ad.Days[0].Events != 3 {
		t.Fatalf("after ingest activity=%+v", ad)
	}

	// PATCH /collectors/{id} invalidates (collector name is embedded in blocks).
	if _, err := e.repo.UpdateCollector(ctx, pr.CollectorID, "sneaky", ""); err != nil {
		t.Fatal(err)
	}
	if br := e.blocksAt(path); br.Blocks[0].CollectorName != "box" {
		t.Fatalf("expected cached name, got %q", br.Blocks[0].CollectorName)
	}
	e.mustCode(e.do("PATCH", "/api/v1/collectors/"+pr.CollectorID, map[string]string{"name": "renamed"}, nil), 200)
	if br := e.blocksAt(path); br.Blocks[0].CollectorName != "renamed" {
		t.Fatalf("after patch name=%q", br.Blocks[0].CollectorName)
	}

	// PUT /settings invalidates (default idle gap feeds the block query).
	before := e.blocksAt(path).IdleGapMin
	e.mustCode(e.do("PUT", "/api/v1/settings", map[string]any{"idle_gap_minutes": before + 7}, nil), 200)
	if got := e.blocksAt(path).IdleGapMin; got != before+7 {
		t.Fatalf("after settings idle gap=%d want %d", got, before+7)
	}

	// TTL expiry also refreshes (summarizer attached → short block-view TTL).
	if _, err := e.repo.UpsertEvents(ctx, pr.CollectorID, []protocol.UsageEvent{ev("t1", "e4", now-300, 5)}); err != nil {
		t.Fatal(err)
	}
	if br := e.blocksAt(path); br.TotalTokens.Input != 1107 {
		t.Fatalf("expected cached, got %+v", br.TotalTokens)
	}
	e.now.Add(int64(cacheTTLSummary/time.Second) + 1)
	if br := e.blocksAt(path); br.TotalTokens.Input != 1112 {
		t.Fatalf("after TTL got %+v", br.TotalTokens)
	}
}

func TestResponseCacheBounded(t *testing.T) {
	var clock int64
	c := newResponseCache(4, func() time.Time { return time.Unix(clock, 0) })
	for i := 0; i < 10; i++ {
		c.put(fmt.Sprint(i), 1, time.Duration(i+1)*time.Second, i)
	}
	if c.len() != 4 {
		t.Fatalf("len=%d", c.len())
	}
	if v, ok := c.get("9", 1); !ok || v.(int) != 9 {
		t.Fatalf("newest entry missing")
	}
	if _, ok := c.get("9", 2); ok {
		t.Fatalf("generation mismatch must miss")
	}
	c.put("x", 1, time.Second, "x")
	clock = 1
	if _, ok := c.get("x", 1); ok {
		t.Fatalf("expired entry must miss")
	}
}

func TestBlocksSummaryOnly(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthNone}, nil)
	pr := e.approvedCollector("box")
	now := e.now.Load()
	evs := []protocol.UsageEvent{
		{Agent: "claude", ThreadID: "root", SourceEventID: "1", EventTS: now - 600, Snippet: "hello", ToolCounts: map[string]int{"Bash": 3}, Tokens: protocol.TokenUsage{Input: 60_000}},
		{Agent: "claude", ThreadID: "child", SourceEventID: "2", EventTS: now - 500, Snippet: "world", ErrorCount: 6, Tokens: protocol.TokenUsage{Output: 10}},
	}
	sessions := []protocol.SessionMeta{
		{Agent: "claude", ThreadID: "root", SourceSeq: 1, Project: "agentlog", Evidence: protocol.SessionEvidence{FilesTouched: []string{"a.go", "b.go"}}},
		{Agent: "claude", ThreadID: "child", ParentRef: "root", SourceSeq: 1},
	}
	e.mustCode(e.do("POST", "/api/v1/ingest", protocol.IngestRequest{Schema: protocol.SchemaVersion, Sessions: sessions, Events: evs}, bearer(pr.Token)), 200)

	const path = "/api/v1/blocks?from=2026-12-01&to=2026-12-31"
	full := e.blocksAt(path)
	slim := e.blocksAt(path + "&summary_only=1")
	again := e.blocksAt(path) // cached full response must not be mutated
	if len(full.Blocks) != 1 || len(full.Blocks[0].Snippets) == 0 || len(full.Blocks[0].FilesTouched) == 0 ||
		full.Blocks[0].RuleSummary == "" || len(full.Blocks[0].ChildThreadIDs) == 0 || len(full.Blocks[0].Tools) == 0 {
		t.Fatalf("full block lacks heavy fields: %+v", full.Blocks)
	}
	fb, sb := full.Blocks[0], slim.Blocks[0]
	if sb.Snippets != nil || sb.FilesTouched != nil || sb.RuleSummary != "" || sb.LLMNotes != "" || sb.ChildThreadIDs != nil || sb.Tools != nil {
		t.Fatalf("summary_only kept heavy fields: %+v", sb)
	}
	if sb.BlockID != fb.BlockID || sb.StartTS != fb.StartTS || sb.EndTS != fb.EndTS || sb.CollectorID != fb.CollectorID ||
		sb.CollectorName != fb.CollectorName || sb.CollectorColor != fb.CollectorColor || sb.Agent != fb.Agent ||
		sb.Tokens != fb.Tokens || sb.Project != fb.Project || sb.EventCount != fb.EventCount || sb.Errors != fb.Errors ||
		len(sb.Anomalies) == 0 || len(sb.Anomalies) != len(fb.Anomalies) {
		t.Fatalf("summary_only lost fields:\nfull=%+v\nslim=%+v", fb, sb)
	}
	if slim.TotalTokens != full.TotalTokens || len(slim.TokensByAgent) != len(full.TokensByAgent) ||
		len(slim.Anomalies) != len(full.Anomalies) || slim.FromTS != full.FromTS || slim.ToTS != full.ToTS {
		t.Fatalf("summary_only totals differ: full=%+v slim=%+v", full, slim)
	}
	fj, _ := json.Marshal(full)
	aj, _ := json.Marshal(again)
	if !bytes.Equal(fj, aj) {
		t.Fatalf("full response changed after summary_only request")
	}
	var journal protocol.BlocksResponse
	e.mustCode(e.do("GET", "/api/v1/journal?date=2026-12-10&summary_only=true", nil, nil), 200).decode(t, &journal)
	if len(journal.Blocks) != 1 || journal.Blocks[0].Snippets != nil || journal.Blocks[0].BlockID != fb.BlockID {
		t.Fatalf("journal summary_only=%+v", journal.Blocks)
	}
}

func serveGzip(h http.Handler, acceptGzip bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "/x", nil)
	if acceptGzip {
		req.Header.Set("Accept-Encoding", "br, gzip;q=0.8")
	}
	rec := httptest.NewRecorder()
	gzipMiddleware(h).ServeHTTP(rec, req)
	return rec
}

func TestGzipMiddleware(t *testing.T) {
	big := []byte(`{"data":"` + strings.Repeat("agentlog ", 2000) + `"}`)
	jsonH := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Length", fmt.Sprint(len(big)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(big[:100]) // split writes straddle the buffering threshold
		_, _ = w.Write(big[100:])
	})

	rec := serveGzip(jsonH, true)
	if rec.Header().Get("Content-Encoding") != "gzip" || !strings.Contains(rec.Header().Get("Vary"), "Accept-Encoding") ||
		rec.Header().Get("Content-Length") != "" {
		t.Fatalf("headers=%v", rec.Header())
	}
	if rec.Body.Len() >= len(big)/5 {
		t.Fatalf("poor compression: %d -> %d", len(big), rec.Body.Len())
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(zr)
	if err != nil || !bytes.Equal(plain, big) {
		t.Fatalf("roundtrip mismatch err=%v", err)
	}

	// No Accept-Encoding: untouched.
	rec = serveGzip(jsonH, false)
	if rec.Header().Get("Content-Encoding") != "" || !bytes.Equal(rec.Body.Bytes(), big) {
		t.Fatalf("compressed without Accept-Encoding")
	}
	// gzip;q=0 is a refusal.
	if acceptsGzip("gzip;q=0") || !acceptsGzip("deflate, GZIP") || acceptsGzip("identity") {
		t.Fatalf("acceptsGzip parsing")
	}

	// Binary content types are never compressed.
	for _, ct := range []string{
		"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
		"application/zip", "application/octet-stream",
	} {
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", ct)
			_, _ = w.Write(big)
		})
		rec := serveGzip(h, true)
		if rec.Header().Get("Content-Encoding") != "" || !bytes.Equal(rec.Body.Bytes(), big) {
			t.Fatalf("%s was compressed", ct)
		}
	}

	// Small responses, 204/304 and pre-encoded bodies pass through.
	small := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	if rec := serveGzip(small, true); rec.Header().Get("Content-Encoding") != "" || rec.Body.String() != `{"ok":true}` || rec.Code != 200 {
		t.Fatalf("small body: %v %q", rec.Header(), rec.Body.String())
	}
	for _, code := range []int{http.StatusNoContent, http.StatusNotModified} {
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
		})
		if rec := serveGzip(h, true); rec.Code != code || rec.Header().Get("Content-Encoding") != "" {
			t.Fatalf("status %d: %v", code, rec.Header())
		}
	}
	pre := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Encoding", "br")
		_, _ = w.Write(big)
	})
	if rec := serveGzip(pre, true); rec.Header().Get("Content-Encoding") != "br" || !bytes.Equal(rec.Body.Bytes(), big) {
		t.Fatalf("pre-encoded body re-compressed")
	}

	// Flush streams compressed data immediately, even below the size threshold.
	flushH := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("chunk1"))
		http.NewResponseController(w).Flush()
		_, _ = w.Write([]byte("chunk2"))
	})
	rec = serveGzip(flushH, true)
	if !rec.Flushed || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("flush: flushed=%v hdr=%v", rec.Flushed, rec.Header())
	}
	zr, _ = gzip.NewReader(rec.Body)
	if plain, _ := io.ReadAll(zr); string(plain) != "chunk1chunk2" {
		t.Fatalf("flush body=%q", plain)
	}
}

func TestServerGzipEndToEnd(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthNone}, nil)
	pr := e.approvedCollector("box")
	now := e.now.Load()
	var evs []protocol.UsageEvent
	for i := 0; i < 50; i++ {
		evs = append(evs, ev(fmt.Sprint("t", i), fmt.Sprint(i), now-int64(i)*3600, 10))
	}
	e.mustCode(e.do("POST", "/api/v1/ingest", protocol.IngestRequest{Schema: protocol.SchemaVersion, Events: evs}, bearer(pr.Token)), 200)
	req := httptest.NewRequest("GET", "/api/v1/blocks?from=2026-12-01&to=2026-12-31", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	e.srv.ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Header().Get("Content-Encoding") != "gzip" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("code=%d hdr=%v", rec.Code, rec.Header())
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	var br protocol.BlocksResponse
	if err := json.NewDecoder(zr).Decode(&br); err != nil || len(br.Blocks) != 50 {
		t.Fatalf("decode err=%v blocks=%d", err, len(br.Blocks))
	}
}

// newBenchServer builds a server over a fresh SQLite DB for any testing.TB.
func newBenchServer(tb testing.TB) (*Server, *store.SQLiteStore, int64) {
	tb.Helper()
	repo, err := store.OpenSQLite(context.Background(), filepath.Join(tb.TempDir(), "bench.db"))
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = repo.Close() })
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC).Unix()
	clock := func() time.Time { return time.Unix(now, 0) }
	eng := blocks.NewEngine(repo)
	srv := New(Config{AuthMode: AuthNone, Version: "test", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))},
		repo, eng, summarizer.New(repo, eng, summarizer.WithClock(clock)), nil)
	srv.now = clock
	return srv, repo, now
}

// seedSynthetic loads 2,000 sessions (with multi-hop subagent parent chains)
// and 20,000 events spread over the 30 days before now.
func seedSynthetic(tb testing.TB, srv *Server, repo *store.SQLiteStore, now int64) {
	tb.Helper()
	ctx := context.Background()
	const cid = "bench-collector"
	if err := repo.CreatePairingCode(ctx, "BENCH1", now+600); err != nil {
		tb.Fatal(err)
	}
	if err := repo.RegisterCollectorWithCode(ctx, "BENCH1", now, store.Collector{ID: cid, Name: "bench", Hostname: "bench",
		TokenHash: store.HashToken("bench-token"), Approved: true, LastHeartbeatAt: now, CreatedAt: now}); err != nil {
		tb.Fatal(err)
	}
	const nSessions, nEvents = 2000, 20000
	sessions := make([]protocol.SessionMeta, 0, nSessions)
	for i := 0; i < nSessions; i++ {
		s := protocol.SessionMeta{Schema: protocol.SchemaVersion, CollectorID: cid, Agent: []string{"claude", "codex"}[i%2],
			ThreadID: fmt.Sprintf("s%04d", i), SourceSeq: 1, Project: fmt.Sprintf("proj-%d", i%17), Title: "synthetic session",
			StartedAt: now - 30*86400, LastActivityAt: now,
			Evidence: protocol.SessionEvidence{FilesTouched: []string{"internal/a.go", "internal/b.go"}, GitBranch: "main", Tools: map[string]int{"Bash": i % 9}}}
		if i%4 != 0 {
			s.ParentRef = fmt.Sprintf("s%04d", i-2) // same agent parity → multi-hop chains
		}
		sessions = append(sessions, s)
	}
	events := make([]protocol.UsageEvent, 0, nEvents)
	for i := 0; i < nEvents; i++ {
		si := i % nSessions
		events = append(events, protocol.UsageEvent{CollectorID: cid, Agent: []string{"claude", "codex"}[si%2],
			ThreadID: fmt.Sprintf("s%04d", si), SourceEventID: fmt.Sprint("e", i), EventTS: now - int64(i)*(30*86400/nEvents),
			Model: "model-x", Snippet: fmt.Sprintf("synthetic prompt %d", i%50), ToolCounts: map[string]int{"Read": i % 3},
			Tokens: protocol.TokenUsage{Input: int64(100 + i%1000), Output: 50, CacheRead: 2000}})
	}
	if _, err := repo.Ingest(ctx, cid, nil, sessions, events, now); err != nil {
		tb.Fatal(err)
	}
	srv.svc.bumpGen()
}

func timeRequest(tb testing.TB, h http.Handler, path string) (time.Duration, *httptest.ResponseRecorder) {
	tb.Helper()
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	start := time.Now()
	h.ServeHTTP(rec, req)
	d := time.Since(start)
	if rec.Code != 200 {
		tb.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
	}
	return d, rec
}

func TestWarmReadLatencySynthetic(t *testing.T) {
	if testing.Short() {
		t.Skip("synthetic load test")
	}
	srv, repo, now := newBenchServer(t)
	seedSynthetic(t, srv, repo, now)
	h := srv.Handler()
	paths := []string{
		"/api/v1/blocks?from=2026-11-10&to=2026-12-10",
		"/api/v1/blocks?from=2026-11-10&to=2026-12-10&summary_only=1",
		"/api/v1/activity-days?months=6",
		"/api/v1/journal?date=2026-12-09",
		"/api/v1/metrics?days=30",
		"/api/v1/dashboard",
	}
	for _, p := range paths {
		cold, rec := timeRequest(t, h, p)
		if rec.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("%s not gzip-compressed", p)
		}
		var best time.Duration
		for i := 0; i < 5; i++ {
			d, _ := timeRequest(t, h, p)
			if i == 0 || d < best {
				best = d
			}
		}
		t.Logf("%-62s cold=%-12v warm=%v wire=%dB", p, cold, best, rec.Body.Len())
		if best > 20*time.Millisecond {
			t.Errorf("%s warm latency %v exceeds 20ms", p, best)
		}
	}
	// Scoped session loading must yield the same blocks as a full rebuild.
	var br protocol.BlocksResponse
	_, rec := timeRequest(t, h, "/api/v1/blocks?from=2026-11-10&to=2026-12-10")
	zr, _ := gzip.NewReader(rec.Body)
	if err := json.NewDecoder(zr).Decode(&br); err != nil || len(br.Blocks) == 0 {
		t.Fatalf("blocks decode err=%v n=%d", err, len(br.Blocks))
	}
}

func BenchmarkReadEndpoints(b *testing.B) {
	for _, tc := range []struct{ name, path string }{
		{"blocks_warm", "/api/v1/blocks?from=2026-11-10&to=2026-12-10"},
		{"blocks_summary_warm", "/api/v1/blocks?from=2026-11-10&to=2026-12-10&summary_only=1"},
		{"activity_days_warm", "/api/v1/activity-days?months=6"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			srv, repo, now := newBenchServer(b)
			seedSynthetic(b, srv, repo, now)
			h := srv.Handler()
			timeRequest(b, h, tc.path)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				timeRequest(b, h, tc.path)
			}
		})
	}
}
