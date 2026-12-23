package server

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Cybecho/agentlog/internal/blocks"
	"github.com/Cybecho/agentlog/internal/store"
	"github.com/Cybecho/agentlog/pkg/protocol"
)

func kstLoc(t testing.TB) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Seoul")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// metricsWire is the /metrics JSON including the range metadata fields.
type metricsWire struct {
	protocol.MetricsResponse
	Bucket  string `json:"bucket"`
	AllTime bool   `json:"all_time"`
}

func TestRangeHelpers(t *testing.T) {
	for in, want := range map[string]struct {
		days int64
		all  bool
		bad  bool
	}{"": {14, false, false}, "7": {7, false, false}, "ALL": {0, true, false}, " all ": {0, true, false},
		"0": {bad: true}, "-3": {bad: true}, "x": {bad: true}, "36501": {bad: true}, "36500": {36500, false, false}} {
		d, all, err := parseDaysParam(in, 14)
		if (err != nil) != want.bad || (!want.bad && (d != want.days || all != want.all)) {
			t.Errorf("parseDaysParam(%q) = %d %v %v", in, d, all, err)
		}
	}
	for _, tc := range []struct {
		param string
		days  int
		want  string
		bad   bool
	}{{"", 1, "day", false}, {"auto", 180, "day", false}, {"", 181, "week", false}, {"", 1096, "week", false},
		{"", 1097, "month", false}, {"day", 4000, "day", false}, {"day", 4001, "", true}, {"week", 20000, "week", false},
		{"week", 28000, "", true}, {"month", 36500, "month", false}, {"year", 10, "", true}} {
		got, err := resolveBucket(tc.param, tc.days)
		if (err != nil) != tc.bad || got != tc.want {
			t.Errorf("resolveBucket(%q,%d) = %q %v", tc.param, tc.days, got, err)
		}
	}
	loc := kstLoc(t)
	wed := time.Date(2026, 12, 9, 0, 0, 0, 0, loc)
	if got := bucketStart(wed, bucketWeek).Format("2006-01-02"); got != "2026-12-07" {
		t.Errorf("week start=%s", got)
	}
	if got := bucketStart(time.Date(2026, 12, 6, 0, 0, 0, 0, loc), bucketWeek).Format("2006-01-02"); got != "2026-11-30" {
		t.Errorf("sunday week start=%s", got)
	}
	if got := bucketStart(wed, bucketMonth).Format("2006-01-02"); got != "2026-12-01" {
		t.Errorf("month start=%s", got)
	}
	if n := calendarDays(wed.Unix(), wed.AddDate(0, 0, 3).Unix(), loc); n != 3 {
		t.Errorf("calendarDays=%d", n)
	}
	// from=all in the LLM range parser, with and without an explicit end.
	allFrom := func() (int64, error) { return wed.AddDate(-2, 0, 0).Unix(), nil }
	s, e, err := rangeFromRequest("", "all", "", loc, wed.Add(5*time.Hour), allFrom)
	if err != nil || s.Unix() != wed.AddDate(-2, 0, 0).Unix() || e.Unix() != wed.AddDate(0, 0, 1).Unix() {
		t.Fatalf("rangeFromRequest all: %v %v %v", s, e, err)
	}
	if _, e, err = rangeFromRequest("", "all", "2026-01-01", loc, wed, allFrom); err != nil || e.Format("2006-01-02") != "2026-01-02" {
		t.Fatalf("rangeFromRequest all+to: %v %v", e, err)
	}
	if _, _, err = rangeFromRequest("", "2020-01-01", "2026-12-01", loc, wed, allFrom); err != nil {
		t.Fatalf("multi-year range must be allowed: %v", err)
	}
}

// seedHistory ingests one short block on each given day offset (days before
// "now") and returns the collector ID.
func seedHistory(t *testing.T, e *env, offsets []int) string {
	t.Helper()
	pr := e.pair("history")
	e.mustCode(e.do("POST", "/api/v1/collectors/"+pr.CollectorID+"/approve", protocol.PairApproveRequest{Name: "history", Color: "#123456"}, nil), 200)
	now := e.now.Load()
	var events []protocol.UsageEvent
	for i, off := range offsets {
		ts := now - int64(off)*86400
		agent := []string{"claude", "codex"}[i%2]
		for j := 0; j < 3; j++ {
			events = append(events, protocol.UsageEvent{Agent: agent, ThreadID: fmt.Sprintf("t%d", i), SourceEventID: fmt.Sprintf("e%d-%d", i, j),
				EventTS: ts + int64(j)*60, Snippet: fmt.Sprintf("needle-%d", off), Tokens: protocol.TokenUsage{Input: 100, Output: 10, CacheRead: 50}})
		}
	}
	if _, err := e.repo.UpsertEvents(context.Background(), pr.CollectorID, events); err != nil {
		t.Fatal(err)
	}
	e.srv.svc.bumpGen()
	return pr.CollectorID
}

func TestMetricsAllTimeAndBuckets(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthNone}, nil)
	loc := kstLoc(t)

	// No data yet: days=all is just today.
	var m metricsWire
	e.mustCode(e.do("GET", "/api/v1/metrics?days=all", nil, nil), 200).decode(t, &m)
	today := localMidnight(time.Unix(e.now.Load(), 0), loc)
	if !m.AllTime || m.Days != 1 || m.FromTS != today.Unix() || m.Bucket != "day" || len(m.DailyTrend) != 1 {
		t.Fatalf("empty all-time: %+v", m)
	}

	seedHistory(t, e, []int{1, 10, 400, 1000})
	earliest := localMidnight(time.Unix(e.now.Load()-1000*86400, 0), loc)

	m = metricsWire{}
	e.mustCode(e.do("GET", "/api/v1/metrics?days=all", nil, nil), 200).decode(t, &m)
	if !m.AllTime || m.FromTS != earliest.Unix() || m.ToTS != today.AddDate(0, 0, 1).Unix() || m.TotalBlocks != 4 || m.Bucket != "week" {
		t.Fatalf("all-time: from=%d want %d to=%d blocks=%d bucket=%s", m.FromTS, earliest.Unix(), m.ToTS, m.TotalBlocks, m.Bucket)
	}
	if m.Days != calendarDays(m.FromTS, m.ToTS, loc) || len(m.DailyTrend) > 160 || m.DailyTrend[0].Date != earliest.Format("2006-01-02") {
		t.Fatalf("all-time trend: days=%d points=%d first=%s", m.Days, len(m.DailyTrend), m.DailyTrend[0].Date)
	}
	sum := 0
	for i, d := range m.DailyTrend {
		sum += d.Blocks
		if i > 0 {
			day, _ := time.ParseInLocation("2006-01-02", d.Date, loc)
			if day.Weekday() != time.Monday {
				t.Fatalf("week bucket %s is not a Monday", d.Date)
			}
		}
	}
	if sum != 4 || m.TotalTokens.Input != 1200 {
		t.Fatalf("bucket sums blocks=%d input=%d", sum, m.TotalTokens.Input)
	}

	// Explicit monthly buckets over a multi-year from/to range.
	m = metricsWire{}
	e.mustCode(e.do("GET", "/api/v1/metrics?from=2023-01-01&to=2026-12-31&bucket=month", nil, nil), 200).decode(t, &m)
	if m.AllTime || m.Bucket != "month" || len(m.DailyTrend) != 48 || m.DailyTrend[5].Date != "2023-06-01" || m.TotalBlocks != 4 {
		t.Fatalf("monthly: bucket=%s points=%d blocks=%d", m.Bucket, len(m.DailyTrend), m.TotalBlocks)
	}
	// from=all with an explicit end is all-time too.
	m = metricsWire{}
	e.mustCode(e.do("GET", "/api/v1/metrics?from=all&to=2026-12-31", nil, nil), 200).decode(t, &m)
	if !m.AllTime || m.FromTS != earliest.Unix() || m.TotalBlocks != 4 {
		t.Fatalf("from=all: %+v", m.MetricsResponse)
	}
	// Short ranges keep daily buckets and the old shape.
	m = metricsWire{}
	e.mustCode(e.do("GET", "/api/v1/metrics?days=30", nil, nil), 200).decode(t, &m)
	if m.AllTime || m.Bucket != "day" || len(m.DailyTrend) != 30 || m.Days != 30 || m.TotalBlocks != 2 {
		t.Fatalf("days=30: bucket=%s points=%d blocks=%d", m.Bucket, len(m.DailyTrend), m.TotalBlocks)
	}
	// bucket is part of the cache key.
	m = metricsWire{}
	e.mustCode(e.do("GET", "/api/v1/metrics?days=30&bucket=week", nil, nil), 200).decode(t, &m)
	if m.Bucket != "week" || len(m.DailyTrend) > 6 {
		t.Fatalf("days=30 week: bucket=%s points=%d", m.Bucket, len(m.DailyTrend))
	}
}

// Chunked computation (ranges > 180 days) must match a single engine pass,
// except anomaly baselines, which are per chunk for long ranges.
func TestChunkedMetricsMatchSinglePass(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthNone}, nil)
	loc := kstLoc(t)
	var offsets []int
	for d := 0; d < 400; d += 3 {
		offsets = append(offsets, d)
	}
	seedHistory(t, e, offsets)
	ctx := context.Background()
	got, err := e.srv.svc.metrics(ctx, blocksParams{}, "400", "")
	if err != nil {
		t.Fatal(err)
	}
	st, _, _ := e.srv.svc.settings(ctx)
	q := blocks.Query{FromTS: got.FromTS, ToTS: got.ToTS, IdleGapMin: st.IdleGapMinutes, Timezone: st.Timezone}
	single, err := e.srv.svc.queryBlocks(ctx, q, false)
	if err != nil {
		t.Fatal(err)
	}
	cols, _ := e.srv.svc.repo.ListCollectors(ctx)
	infos := []protocol.CollectorInfo{}
	for _, c := range cols {
		infos = append(infos, protocol.CollectorInfo{ID: c.ID, Name: c.Name, Color: c.Color, LastIP: c.LastIP, Status: collectorStatus(c, st, e.now.Load())})
	}
	acc := newMetricsAccumulator(got.FromTS, got.ToTS, st.Timezone, loc, got.Bucket, infos)
	acc.add(single.Blocks)
	want := acc.finish()
	got.AnomalyCount, want.AnomalyCount = 0, 0
	if got.TotalBlocks != len(offsets) || !reflect.DeepEqual(got.MetricsResponse, want) {
		t.Fatalf("chunked metrics differ from single pass:\n got=%+v\nwant=%+v", got.MetricsResponse, want)
	}
}

func TestReadAPIsAcceptAnyRange(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthNone}, nil)
	seedHistory(t, e, []int{2, 500})

	var br protocol.BlocksResponse
	e.mustCode(e.do("GET", "/api/v1/blocks?from=all&summary_only=1", nil, nil), 200).decode(t, &br)
	if len(br.Blocks) != 2 {
		t.Fatalf("blocks from=all: %d", len(br.Blocks))
	}
	br = protocol.BlocksResponse{}
	e.mustCode(e.do("GET", "/api/v1/blocks?from=2020-01-01&to=2026-12-31", nil, nil), 200).decode(t, &br)
	if len(br.Blocks) != 2 {
		t.Fatalf("blocks multi-year: %d", len(br.Blocks))
	}

	var pv struct {
		ProjectBlocksLimit *int `json:"project_blocks_limit"`
	}
	e.mustCode(e.do("GET", "/api/v1/views/projects?days=30", nil, nil), 200).decode(t, &pv)
	if pv.ProjectBlocksLimit == nil || *pv.ProjectBlocksLimit != 0 {
		t.Fatalf("short-range project_blocks_limit=%v", pv.ProjectBlocksLimit)
	}

	search := func(q string) []protocol.SearchHit {
		var out struct {
			Hits []protocol.SearchHit `json:"hits"`
		}
		e.mustCode(e.do("GET", "/api/v1/search?"+q, nil, nil), 200).decode(t, &out)
		return out.Hits
	}
	if h := search("q=needle-500"); len(h) != 0 {
		t.Fatalf("default 90-day search found old block: %+v", h)
	}
	if h := search("q=needle-500&days=all"); len(h) != 1 {
		t.Fatalf("days=all search: %+v", h)
	}
	if h := search("q=needle-500&days=600"); len(h) != 1 {
		t.Fatalf("days=600 search: %+v", h)
	}
	if h := search("q=needle&days=all"); len(h) != 2 || h[0].StartTS < h[1].StartTS {
		t.Fatalf("newest-first all-history search: %+v", h)
	}
}

// seedMultiYear loads ~3 years of activity ending at now: 1,500 sessions with
// parent chains and 109,500 events (100 per day, in ~10 bursts per day).
func seedMultiYear(tb testing.TB, srv *Server, repo *store.SQLiteStore, now int64) {
	tb.Helper()
	ctx := context.Background()
	const cid, days, perDay, nSessions = "multi-year", 1095, 100, 1500
	if err := repo.CreatePairingCode(ctx, "MULTI1", now+600); err != nil {
		tb.Fatal(err)
	}
	if err := repo.RegisterCollectorWithCode(ctx, "MULTI1", now, store.Collector{ID: cid, Name: "multi", Hostname: "multi",
		TokenHash: store.HashToken("multi-token"), Approved: true, LastHeartbeatAt: now, CreatedAt: now}); err != nil {
		tb.Fatal(err)
	}
	sessions := make([]protocol.SessionMeta, 0, nSessions)
	for i := 0; i < nSessions; i++ {
		s := protocol.SessionMeta{Schema: protocol.SchemaVersion, CollectorID: cid, Agent: []string{"claude", "codex"}[i%2],
			ThreadID: fmt.Sprintf("s%05d", i), SourceSeq: 1, Project: fmt.Sprintf("proj-%d", i%23), Title: "multi-year session",
			Evidence: protocol.SessionEvidence{FilesTouched: []string{fmt.Sprintf("/home/u/repo%d/a.go", i%23)}, GitBranch: "main"}}
		if i%4 != 0 {
			s.ParentRef = fmt.Sprintf("s%05d", i-2)
		}
		sessions = append(sessions, s)
	}
	if _, err := repo.Ingest(ctx, cid, nil, sessions, nil, now); err != nil {
		tb.Fatal(err)
	}
	batch := make([]protocol.UsageEvent, 0, 10000)
	n := 0
	for d := 0; d < days; d++ {
		dayStart := now - int64(d+1)*86400
		for k := 0; k < perDay; k++ {
			si := (d*7 + k/10) % nSessions
			batch = append(batch, protocol.UsageEvent{CollectorID: cid, Agent: []string{"claude", "codex"}[si%2],
				ThreadID: fmt.Sprintf("s%05d", si), SourceEventID: fmt.Sprint("m", n), EventTS: dayStart + int64(k/10)*7200 + int64(k%10)*90,
				Model: "model-x", Snippet: fmt.Sprintf("multi-year prompt %d", n%97), ToolCounts: map[string]int{"Read": k % 3},
				Tokens: protocol.TokenUsage{Input: int64(100 + n%1000), Output: 50, CacheRead: 2000}})
			n++
			if len(batch) == cap(batch) {
				if _, err := repo.Ingest(ctx, cid, nil, nil, batch, now); err != nil {
					tb.Fatal(err)
				}
				batch = batch[:0]
			}
		}
	}
	if _, err := repo.Ingest(ctx, cid, nil, nil, batch, now); err != nil {
		tb.Fatal(err)
	}
	srv.svc.bumpGen()
}

// All-time reads over ~3 years must stay bounded in size and fast once warm.
func TestAllTimeReadsMultiYear(t *testing.T) {
	if testing.Short() || raceEnabled {
		t.Skip("multi-year synthetic load test (skipped with -short or -race; run without -race for timings)")
	}
	srv, repo, now := newBenchServer(t)
	seedMultiYear(t, srv, repo, now)
	h := srv.Handler()
	for _, tc := range []struct {
		path     string
		maxBytes int
	}{
		{"/api/v1/metrics?days=all", 64 << 10},
		{"/api/v1/metrics?days=730&bucket=month", 64 << 10},
		{"/api/v1/views/projects?days=all", 256 << 10},
		{"/api/v1/activity-days?months=all", 128 << 10},
		{"/api/v1/search?q=prompt+13&days=all", 32 << 10},
	} {
		cold, rec := timeRequest(t, h, tc.path)
		var best time.Duration
		for i := 0; i < 3; i++ {
			d, _ := timeRequest(t, h, tc.path)
			if i == 0 || d < best {
				best = d
			}
		}
		t.Logf("%-45s cold=%-12v warm=%-10v wire=%dB", tc.path, cold, best, rec.Body.Len())
		if rec.Body.Len() > tc.maxBytes {
			t.Errorf("%s: response %dB exceeds %dB", tc.path, rec.Body.Len(), tc.maxBytes)
		}
		if !strings.HasPrefix(tc.path, "/api/v1/search") && best > 20*time.Millisecond {
			t.Errorf("%s warm latency %v exceeds 20ms", tc.path, best)
		}
	}
	// Long-range project lists are capped and flagged; totals stay exact.
	_, rec := timeRequest(t, h, "/api/v1/views/projects?days=all")
	zr, _ := gzip.NewReader(rec.Body)
	var pr struct {
		protocol.ProjectsExplorerResponse
		ProjectBlocksLimit int `json:"project_blocks_limit"`
	}
	if err := json.NewDecoder(zr).Decode(&pr); err != nil {
		t.Fatal(err)
	}
	truncated, total := false, 0
	for _, p := range pr.Projects {
		total += p.BlockCount
		if len(p.Blocks) > longRangeProjectBlocks {
			t.Fatalf("project %s has %d blocks", p.Project, len(p.Blocks))
		}
		truncated = truncated || len(p.Blocks) < p.BlockCount
	}
	if pr.ProjectBlocksLimit != longRangeProjectBlocks || !truncated || total != pr.TotalBlocks {
		t.Fatalf("projects limit=%d truncated=%v total=%d/%d", pr.ProjectBlocksLimit, truncated, total, pr.TotalBlocks)
	}
	// days=all trend is bucketed (monthly beyond ~3 years, weekly here).
	_, rec = timeRequest(t, h, "/api/v1/metrics?days=all")
	zr, _ = gzip.NewReader(rec.Body)
	var m metricsWire
	if err := json.NewDecoder(zr).Decode(&m); err != nil {
		t.Fatal(err)
	}
	if !m.AllTime || m.Bucket != "week" || len(m.DailyTrend) > 160 || m.TotalBlocks == 0 {
		t.Fatalf("all-time metrics: all=%v bucket=%s points=%d blocks=%d", m.AllTime, m.Bucket, len(m.DailyTrend), m.TotalBlocks)
	}
}

// /blocks and /anomalies over long (all-history) ranges are computed in
// chunks, are not cached, and match a single engine pass.
func TestLongRangeBlocksChunkedUncached(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthNone}, nil)
	var offsets []int
	for d := 0; d < 400; d += 3 {
		offsets = append(offsets, d)
	}
	seedHistory(t, e, offsets)
	ctx := context.Background()
	cacheLen := func() int { return e.srv.svc.cache.len() }

	before := cacheLen()
	var got protocol.BlocksResponse
	e.mustCode(e.do("GET", "/api/v1/blocks?from=all", nil, nil), 200).decode(t, &got)
	var sum protocol.BlocksResponse
	e.mustCode(e.do("GET", "/api/v1/blocks?from=all&summary_only=1", nil, nil), 200).decode(t, &sum)
	var groups struct {
		Groups []protocol.AnomalyGroup `json:"groups"`
	}
	e.mustCode(e.do("GET", "/api/v1/anomalies?from=all", nil, nil), 200).decode(t, &groups)
	if groups.Groups == nil {
		t.Fatal("anomalies from=all: missing groups")
	}
	if after := cacheLen(); after != before {
		t.Fatalf("long-range responses were cached: %d -> %d entries", before, after)
	}
	if len(got.Blocks) != len(offsets) || len(sum.Blocks) != len(offsets) {
		t.Fatalf("blocks=%d summary=%d want %d", len(got.Blocks), len(sum.Blocks), len(offsets))
	}

	// Same blocks and totals as one engine pass over the same range.
	st, _, _ := e.srv.svc.settings(ctx)
	single, err := e.srv.svc.queryBlocks(ctx, blocks.Query{FromTS: got.FromTS, ToTS: got.ToTS, IdleGapMin: st.IdleGapMinutes, Timezone: st.Timezone}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(single.Blocks) != len(got.Blocks) || !reflect.DeepEqual(single.TotalTokens, got.TotalTokens) || !reflect.DeepEqual(single.TokensByAgent, got.TokensByAgent) {
		t.Fatalf("chunked totals differ: got %+v/%+v want %+v/%+v", got.TotalTokens, got.TokensByAgent, single.TotalTokens, single.TokensByAgent)
	}
	for i := range single.Blocks {
		g, w := got.Blocks[i], single.Blocks[i]
		if g.BlockID != w.BlockID || g.EvidenceHash != w.EvidenceHash || g.Tokens != w.Tokens || g.Outcome != w.Outcome {
			t.Fatalf("block %d differs: got %s want %s", i, g.BlockID, w.BlockID)
		}
	}
	if got.FromTS != localMidnight(time.Unix(e.now.Load()-399*86400, 0), kstLoc(t)).Unix() || got.Timezone != st.Timezone || got.IdleGapMin != st.IdleGapMinutes {
		t.Fatalf("response range metadata: %+v", got)
	}
	nAnom := 0
	for _, b := range got.Blocks {
		if len(b.Anomalies) > 0 {
			nAnom++
		}
	}
	if len(got.Anomalies) != nAnom {
		t.Fatalf("anomalies=%d, blocks with anomalies=%d", len(got.Anomalies), nAnom)
	}

	// Short ranges keep using the cache.
	e.mustCode(e.do("GET", "/api/v1/blocks?from=2026-12-01&to=2026-12-10", nil, nil), 200)
	if cacheLen() <= before {
		t.Fatalf("short-range /blocks not cached: %d -> %d", before, cacheLen())
	}
}
