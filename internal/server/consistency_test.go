package server

import (
	"strings"
	"testing"
	"time"

	"github.com/Cybecho/agentlog/internal/blocks"
	"github.com/Cybecho/agentlog/pkg/protocol"
)

// TestCrossViewAggregationAndGrokbot checks the single active-time and token
// definition: a calendar-day query, a multi-day block list bucketed by start
// day, timeline, projects, and BI daily rows agree, including across midnight
// and for an agent that has no file scanner (grokbot).
func TestCrossViewAggregationAndGrokbot(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthNone}, nil)
	pr := e.namedCollector("edge", "edge", "#112233")
	loc, err := time.LoadLocation("Asia/Seoul")
	if err != nil {
		t.Fatal(err)
	}
	at := func(day, h, m, s int) int64 {
		return time.Date(2026, 12, day, h, m, s, 0, loc).Unix()
	}
	e.ingestFrom(pr, "203.0.113.10",
		[]protocol.SessionMeta{
			{Agent: "claude", ThreadID: "night", SourceSeq: 1, Project: "agentlog", Title: "overnight"},
			{Agent: protocol.AgentGrokbot, ThreadID: "g1", SourceSeq: 1, Project: "agentlog", Title: "direct ingest"},
			{Agent: "codex", ThreadID: "blip", SourceSeq: 1, Project: "agentlog", Title: "point"},
		},
		[]protocol.UsageEvent{
			{Agent: "claude", ThreadID: "night", SourceEventID: "a", EventTS: at(9, 23, 40, 0), Tokens: protocol.TokenUsage{Input: 10, CacheWrite: 1}},
			{Agent: "claude", ThreadID: "night", SourceEventID: "b", EventTS: at(9, 23, 50, 0), Tokens: protocol.TokenUsage{Input: 100, CacheWrite: 30, Reasoning: 5}},
			{Agent: "claude", ThreadID: "night", SourceEventID: "c", EventTS: at(10, 0, 5, 0), Tokens: protocol.TokenUsage{Input: 40, CacheRead: 70, Reasoning: 1}},
			{Agent: "claude", ThreadID: "night", SourceEventID: "d", EventTS: at(10, 0, 15, 0), Tokens: protocol.TokenUsage{Input: 3}},
			{Agent: protocol.AgentGrokbot, ThreadID: "g1", SourceEventID: "e", EventTS: at(10, 10, 2, 50), Tokens: protocol.TokenUsage{Input: 1000, Output: 10, CacheRead: 5000, CacheWrite: 200, Reasoning: 50}},
			{Agent: protocol.AgentGrokbot, ThreadID: "g1", SourceEventID: "f", EventTS: at(10, 11, 41, 10), Tokens: protocol.TokenUsage{Input: 10}},
			{Agent: "codex", ThreadID: "blip", SourceEventID: "g", EventTS: at(10, 12, 0, 0), Tokens: protocol.TokenUsage{Input: 7}},
		})

	// 120 minutes keeps 10:02:50–11:41:10 one block. The midnight pair is still
	// split by local date, which is what the views must agree on.
	const gap = "idle_gap=120"
	j9 := e.blocksAt("/api/v1/journal?date=2026-12-09&" + gap)
	j10 := e.blocksAt("/api/v1/journal?date=2026-12-10&" + gap)
	all := e.blocksAt("/api/v1/blocks?from=2026-12-09&to=2026-12-10&" + gap)
	tl := e.timeline("/api/v1/views/timeline?from=2026-12-09&to=2026-12-10&" + gap)
	tl10 := e.timeline("/api/v1/views/timeline?date=2026-12-10&" + gap)
	proj := e.projects("/api/v1/views/projects?from=2026-12-09&to=2026-12-10&" + gap)
	var metrics protocol.MetricsResponse
	e.mustCode(e.do("GET", "/api/v1/metrics?from=2026-12-09&to=2026-12-10&"+gap, nil, nil), 200).decode(t, &metrics)

	dayOf := func(ts int64) string { return time.Unix(ts, 0).In(loc).Format("2006-01-02") }
	sumTok := func(bs []protocol.WorkBlock) (protocol.TokenUsage, int64) {
		var t protocol.TokenUsage
		var sec int64
		for _, b := range bs {
			if dayOf(b.StartTS) != dayOf(b.EndTS) {
				e.t.Errorf("block crosses local midnight: agent=%s %s–%s", b.Agent, dayOf(b.StartTS), dayOf(b.EndTS))
			}
			t.Add(b.Tokens)
			sec += blocks.ActiveSec(b.DurationSec)
		}
		return t, sec
	}
	tok9, sec9 := sumTok(j9.Blocks)
	tok10, sec10 := sumTok(j10.Blocks)
	if tok9.Input != 110 || tok9.CacheWrite != 31 || tok9.Reasoning != 5 || tok9.CacheRead != 0 || sec9 != 600 {
		t.Fatalf("journal 12/09 tokens=%+v sec=%d blocks=%d", tok9, sec9, len(j9.Blocks))
	}
	if tok10.Input != 40+3+1010+7 || tok10.CacheRead != 70+5000 || tok10.CacheWrite != 200 || tok10.Reasoning != 1+50 || tok10.Output != 10 || sec10 != 600+5900+60 {
		t.Fatalf("journal 12/10 tokens=%+v sec=%d", tok10, sec10)
	}
	// 일반 + 캐시 (read and write) + nothing else = total. Reasoning is inside 일반.
	if tok10.NonCacheTotal()+tok10.CacheRead+tok10.CacheWrite != tok10.Total() {
		t.Fatalf("token parts do not add up: %+v", tok10)
	}

	var rangeTok protocol.TokenUsage
	rangeTok.Add(tok9)
	rangeTok.Add(tok10)
	if all.TotalTokens != rangeTok || j9.TotalTokens != tok9 || j10.TotalTokens != tok10 {
		t.Fatalf("block totals j9=%+v j10=%+v all=%+v want=%+v", j9.TotalTokens, j10.TotalTokens, all.TotalTokens, rangeTok)
	}
	byDay := map[string]protocol.TokenUsage{}
	var byDaySec = map[string]int64{}
	for _, b := range all.Blocks {
		day := dayOf(b.StartTS)
		tok := byDay[day]
		tok.Add(b.Tokens)
		byDay[day] = tok
		byDaySec[day] += blocks.ActiveSec(b.DurationSec)
	}
	if byDay["2026-12-09"] != tok9 || byDay["2026-12-10"] != tok10 || byDaySec["2026-12-09"] != sec9 || byDaySec["2026-12-10"] != sec10 {
		t.Fatalf("range blocks bucketed by start day diverged: tok=%+v sec=%v", byDay, byDaySec)
	}
	if tl.TotalTokens != rangeTok || tl.TotalActiveSec != sec9+sec10 || tl.TotalBlocks != len(j9.Blocks)+len(j10.Blocks) {
		t.Fatalf("timeline range tokens=%+v sec=%d blocks=%d", tl.TotalTokens, tl.TotalActiveSec, tl.TotalBlocks)
	}
	if tl10.TotalTokens != tok10 || tl10.TotalActiveSec != sec10 || tl10.TotalBlocks != len(j10.Blocks) {
		t.Fatalf("timeline day tokens=%+v sec=%d blocks=%d", tl10.TotalTokens, tl10.TotalActiveSec, tl10.TotalBlocks)
	}
	if proj.TotalTokens != rangeTok || proj.TotalActiveSec != sec9+sec10 || proj.TotalBlocks != tl.TotalBlocks {
		t.Fatalf("projects tokens=%+v sec=%d blocks=%d", proj.TotalTokens, proj.TotalActiveSec, proj.TotalBlocks)
	}
	if metrics.TotalTokens != rangeTok || metrics.TotalActiveSec != sec9+sec10 || metrics.TotalBlocks != tl.TotalBlocks {
		t.Fatalf("metrics tokens=%+v sec=%d blocks=%d", metrics.TotalTokens, metrics.TotalActiveSec, metrics.TotalBlocks)
	}
	daily := map[string]protocol.DailyMetric{}
	for _, d := range metrics.DailyTrend {
		daily[d.Date] = d
	}
	if daily["2026-12-09"].TotalTokens != tok9.Total() || daily["2026-12-09"].NonCacheTokens != tok9.NonCacheTotal() || daily["2026-12-09"].ActiveSec != sec9 || daily["2026-12-09"].Blocks != len(j9.Blocks) {
		t.Fatalf("metrics 12/09=%+v", daily["2026-12-09"])
	}
	if daily["2026-12-10"].TotalTokens != tok10.Total() || daily["2026-12-10"].NonCacheTokens != tok10.NonCacheTotal() || daily["2026-12-10"].ActiveSec != sec10 {
		t.Fatalf("metrics 12/10=%+v", daily["2026-12-10"])
	}
	// Chart cache is total - non-cache, which includes cache writes the old cache-read bar dropped.
	if daily["2026-12-10"].TotalTokens-daily["2026-12-10"].NonCacheTokens != tok10.CacheRead+tok10.CacheWrite {
		t.Fatalf("daily cache parts=%+v", daily["2026-12-10"])
	}

	var grok protocol.BlocksResponse
	e.mustCode(e.do("GET", "/api/v1/blocks?from=2026-12-09&to=2026-12-10&agent=grokbot&"+gap, nil, nil), 200).decode(t, &grok)
	if len(grok.Blocks) != 1 || grok.Blocks[0].Agent != protocol.AgentGrokbot || grok.TotalTokens.Input != 1010 || grok.TotalTokens.CacheWrite != 200 || grok.TokensByAgent[protocol.AgentGrokbot].Total() != grok.TotalTokens.Total() {
		t.Fatalf("grokbot was dropped or misclassified: %+v byAgent=%+v", grok.Blocks, grok.TokensByAgent)
	}
	summary := grok.Blocks[0].RuleSummary
	if !strings.Contains(summary, "10:02~11:41") || !strings.Contains(summary, "1시간 39분") || strings.Contains(summary, "1시간 38분") {
		t.Fatalf("grokbot rule summary=%s", summary)
	}
	gMetrics := protocol.MetricsResponse{}
	e.mustCode(e.do("GET", "/api/v1/metrics?from=2026-12-10&to=2026-12-10&agent=grokbot&"+gap, nil, nil), 200).decode(t, &gMetrics)
	gTimeline := e.timeline("/api/v1/views/timeline?date=2026-12-10&agent=grokbot&" + gap)
	if gMetrics.TotalTokens != grok.TotalTokens || gTimeline.TotalTokens != grok.TotalTokens || gMetrics.TotalBlocks != 1 || len(gMetrics.AgentEfficiency) != 1 || gMetrics.AgentEfficiency[0].Agent != protocol.AgentGrokbot {
		t.Fatalf("grokbot views metrics=%+v timelineTokens=%+v agents=%+v", gMetrics.TotalTokens, gTimeline.TotalTokens, gMetrics.AgentEfficiency)
	}
}
