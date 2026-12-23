package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Cybecho/agentlog/pkg/protocol"
)

func TestAggregateMetrics(t *testing.T) {
	loc := time.FixedZone("KST", 9*3600)
	start := time.Date(2026, 12, 10, 9, 30, 0, 0, loc).Unix()
	bs := []protocol.WorkBlock{
		{CollectorID: "a", Agent: "codex", Project: "proj", StartTS: start, EndTS: start + 3600, DurationSec: 3600, EventCount: 2, Tokens: protocol.TokenUsage{Input: 100, CacheRead: 50, CacheWrite: 50}, Tools: map[string]int{"read": 3}, Errors: 1, Anomalies: []protocol.AnomalyFlag{{Code: "x"}}},
		{CollectorID: "b", Agent: "claude", StartTS: start + 1800, EndTS: start + 1800, EventCount: 1, Tokens: protocol.TokenUsage{Input: 100}},
		{CollectorID: "a", Agent: "codex", Project: "proj", StartTS: start + 3600, EndTS: start + 3660, DurationSec: 60},
	}
	from := time.Date(2026, 12, 9, 0, 0, 0, 0, loc).Unix()
	to := time.Date(2026, 12, 12, 0, 0, 0, 0, loc).Unix()
	m := aggregateMetrics(from, to, "KST", loc, bs, []protocol.CollectorInfo{{ID: "a", Status: "online"}, {ID: "empty"}})
	if m.TotalBlocks != 3 || m.TotalActiveSec != 3720 || m.AvgBlockDurationSec != 1240 || m.CacheHitRate != 16.7 || m.CacheSavedTokens != 50 || m.ParallelismPeak != 2 || m.ActiveCollectors != 2 || m.AnomalyCount != 1 || m.TotalToolCalls != 3 || m.TotalErrors != 1 {
		t.Fatalf("totals: %+v", m)
	}
	if m.ToolSuccessRate < 66.6 || m.ToolSuccessRate > 66.7 {
		t.Fatalf("success: %v", m.ToolSuccessRate)
	}
	if len(m.DailyTrend) != 3 || m.DailyTrend[0].Blocks != 0 || m.DailyTrend[1].Blocks != 3 || m.DailyTrend[2].Blocks != 0 || m.DailyTrend[1].ByAgent["codex"] != 200 {
		t.Fatalf("days: %+v", m.DailyTrend)
	}
	if len(m.InfraHourly) != 3 || m.InfraHourly[0].HourlyMinutes[9] != 30 || m.InfraHourly[0].HourlyMinutes[10] != 31 || m.InfraHourly[0].HourlyEvents[9] != 2 {
		t.Fatalf("infra: %+v", m.InfraHourly)
	}
	if len(m.ProjectMetrics) != 2 || m.ProjectMetrics[0].Project != "proj" || len(m.AgentEfficiency) != 2 || m.AgentEfficiency[0].CacheHitRate != 25 {
		t.Fatalf("groups: %+v %+v", m.ProjectMetrics, m.AgentEfficiency)
	}
}
func TestLogBufferAndPolling(t *testing.T) {
	buf := NewLogBuffer(3)
	logger := slog.New(NewTeeHandler(slog.NewTextHandler(io.Discard, nil), buf))
	logger.With("request", "alpha").WithGroup("nested").Warn("ingest.failed", "reason", "BROKEN")
	logger.Info("auth.login", "user", "sam")
	logger.Error("pairing.error", "err", "bad")
	logger.Info("summarizer.done")
	got := buf.Query("warn", "ingest", "broken", 0)
	if got.TotalBuffered != 3 || len(got.Entries) != 0 || got.Counts["INFO"] != 2 {
		t.Fatalf("ring: %+v", got)
	}
	logger.With("id", "HELLO").WithGroup("inner").Warn("ingest.failed", "reason", "broken")
	got = buf.Query("wArN", "GEST", "HELLO", 1)
	if len(got.Entries) != 1 || got.Entries[0].Seq != 5 || got.Entries[0].Attrs["inner"].(map[string]any)["reason"] != "broken" {
		t.Fatalf("filter: %+v", got)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				logger.Info("parallel")
				_ = buf.Query("", "", "", 10)
			}
		}()
	}
	wg.Wait()
	e := newEnv(t, Config{AuthMode: AuthNone, Logger: logger, LogBuffer: buf}, nil)
	before := buf.Query("", "", "", 10).Entries[0].Seq
	for i := 0; i < 5; i++ {
		e.mustCode(e.do(http.MethodGet, "/api/v1/logs", nil, nil), 200)
	}
	after := buf.Query("", "", "", 10).Entries[0].Seq
	if before != after {
		t.Fatalf("poll generated log: %d to %d", before, after)
	}
}
func TestMetricsAPI(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthNone}, nil)
	pr := e.pair("test")
	e.mustCode(e.do("POST", "/api/v1/collectors/"+pr.CollectorID+"/approve", protocol.PairApproveRequest{Name: "test", Color: "#ffffff"}, nil), 200)
	now := e.now.Load()
	req := protocol.IngestRequest{Sessions: []protocol.SessionMeta{{Agent: "codex", ThreadID: "root", SourceSeq: 1}, {Agent: "codex", ThreadID: "child", ParentRef: "root", SourceSeq: 1}}, Events: []protocol.UsageEvent{{Agent: "codex", ThreadID: "root", SourceEventID: "1", EventTS: now - 100, Tokens: protocol.TokenUsage{Input: 100}}, {Agent: "codex", ThreadID: "child", SourceEventID: "2", EventTS: now - 50, Tokens: protocol.TokenUsage{CacheRead: 100}}}}
	e.mustCode(e.do("POST", "/api/v1/ingest", req, bearer(pr.Token)), 200)
	var m protocol.MetricsResponse
	e.mustCode(e.do("GET", "/api/v1/metrics?days=2", nil, nil), 200).decode(t, &m)
	if m.TotalBlocks != 1 || m.TotalTokens.Input != 100 || m.TotalTokens.CacheRead != 100 || m.CacheHitRate != 50 || len(m.DailyTrend) != 2 {
		t.Fatalf("metrics: %+v", m)
	}
	for _, bad := range []string{"days=0", "days=abc", "days=36501", "bucket=year", "days=all&bucket=day&from=1900-01-01"} {
		e.mustCode(e.do("GET", "/api/v1/metrics?"+bad, nil, nil), 400)
	}
	protected := New(Config{AuthMode: AuthPassword, AdminPassword: "secret"}, e.repo, nil, nil, nil)
	for _, path := range []string{"/api/v1/metrics", "/api/v1/logs"} {
		r, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		protected.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s status %d", path, w.Code)
		}
	}
}
