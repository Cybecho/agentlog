package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Cybecho/agentlog/internal/store"
	"github.com/Cybecho/agentlog/internal/summarizer"
	"github.com/Cybecho/agentlog/pkg/protocol"
)

func TestGrokbotFleetZeroTelemetry(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthNone}, nil)
	pr := e.namedCollector("edge", "edge", "#112233")
	bots := []string{"grokbot/Grok Bot", "grokbot/빌더 봇", "grokbot/SOS House", "grokbot/재무 봇", "grokbot/커리어 봇", "grokbot/콘텐츠 발행 봇", "grokbot/시스템선생"}
	now := e.now.Load()
	var sessions []protocol.SessionMeta
	var events []protocol.UsageEvent
	for i, name := range bots {
		id := fmt.Sprintf("bot-%d", i)
		sessions = append(sessions, protocol.SessionMeta{
			Agent: protocol.AgentGrokbot, ThreadID: id, SourceSeq: 1, Project: name,
			Title: name + " 활동", Outcome: protocol.OutcomeCompleted,
		})
		ev := protocol.UsageEvent{
			Agent: protocol.AgentGrokbot, ThreadID: id, SourceEventID: "e" + id,
			EventTS: now - 7200 - int64(i)*60, Model: "grok",
		}
		if name == "grokbot/빌더 봇" {
			sessions[i].Evidence.FilesTouched = []string{"${w}/THIRD_PARTY_NOTICES.md", "${wd}/src/main.go", "\"~/repo/a.go"}
		}
		events = append(events, ev)
	}
	e.ingestFrom(pr, "203.0.113.10", sessions, events)

	var blocks protocol.BlocksResponse
	e.mustCode(e.do("GET", "/api/v1/blocks?from=2026-12-01&to=2026-12-31&agent=grokbot", nil, nil), 200).decode(t, &blocks)
	if len(blocks.Blocks) != 7 {
		t.Fatalf("blocks=%d %+v", len(blocks.Blocks), blocks.Blocks)
	}
	seen := map[string]protocol.WorkBlock{}
	for _, b := range blocks.Blocks {
		if b.Agent != protocol.AgentGrokbot || b.TokensKnown || b.Tokens.Total() != 0 || len(b.Tools) != 0 {
			t.Fatalf("telemetry %+v", b)
		}
		if b.Outcome != protocol.OutcomeCompleted || b.OutcomeSource != "explicit" {
			t.Fatalf("outcome %+v", b)
		}
		if !strings.Contains(b.RuleSummary, "토큰 미집계") || strings.Contains(b.RuleSummary, "토큰 0") {
			t.Fatalf("summary %s", b.RuleSummary)
		}
		seen[b.Project] = b
	}
	for _, name := range bots {
		if _, ok := seen[name]; !ok {
			t.Fatalf("missing project %q in %+v", name, seen)
		}
	}
	builder := seen["grokbot/빌더 봇"]
	if builder.FileCount != 3 {
		t.Fatalf("file_count=%d files=%v", builder.FileCount, builder.FilesTouched)
	}
	for _, f := range builder.FilesTouched {
		if strings.Contains(f, "${") || strings.HasPrefix(f, "\"") {
			t.Fatalf("unsanitized path %q", f)
		}
	}

	var view protocol.ProjectsExplorerResponse
	e.mustCode(e.do("GET", "/api/v1/views/projects?from=2026-12-01&to=2026-12-31&agent=grokbot", nil, nil), 200).decode(t, &view)
	if len(view.Projects) != 7 {
		t.Fatalf("projects=%d", len(view.Projects))
	}
	var metrics protocol.MetricsResponse
	e.mustCode(e.do("GET", "/api/v1/metrics?from=2026-12-01&to=2026-12-31&agent=grokbot", nil, nil), 200).decode(t, &metrics)
	if metrics.TotalBlocks != 7 || metrics.CacheHitRate != -1 || metrics.ToolSuccessRate != -1 {
		t.Fatalf("metrics blocks=%d cache=%v tools=%v", metrics.TotalBlocks, metrics.CacheHitRate, metrics.ToolSuccessRate)
	}
	if len(metrics.ProjectMetrics) != 7 || len(metrics.AgentEfficiency) != 1 || metrics.AgentEfficiency[0].Agent != protocol.AgentGrokbot {
		t.Fatalf("metric groups projects=%d agents=%+v", len(metrics.ProjectMetrics), metrics.AgentEfficiency)
	}

	var hits struct {
		Hits []protocol.SearchHit `json:"hits"`
	}
	e.mustCode(e.do("GET", "/api/v1/search?q="+url.QueryEscape("grokbot/재무 봇"), nil, nil), 200).decode(t, &hits)
	if len(hits.Hits) != 1 || hits.Hits[0].Project != "grokbot/재무 봇" {
		t.Fatalf("search %+v", hits.Hits)
	}
}

func TestOutcomeTriageAndRepeatedErrors(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthNone}, nil)
	pr := e.namedCollector("edge", "edge", "#445566")
	base := e.now.Load() - 6*3600
	e.ingestFrom(pr, "203.0.113.20",
		[]protocol.SessionMeta{
			{Agent: "antigravity", ThreadID: "poll", SourceSeq: 1, Project: "agentlog", Title: "poll"},
			{Agent: "codex", ThreadID: "ok", SourceSeq: 1, Project: "agentlog", Title: "done"},
			{Agent: "claude", ThreadID: "bad", SourceSeq: 1, Project: "agentlog", Title: "bad", Outcome: protocol.OutcomeFailed},
		},
		[]protocol.UsageEvent{
			{Agent: "antigravity", ThreadID: "poll", SourceEventID: "1", EventTS: base, ErrorCount: 6},
			{Agent: "antigravity", ThreadID: "poll", SourceEventID: "2", EventTS: base + 20*60, ErrorCount: 6},
			{Agent: "antigravity", ThreadID: "poll", SourceEventID: "3", EventTS: base + 40*60, ErrorCount: 6},
			{Agent: "codex", ThreadID: "ok", SourceEventID: "c", EventTS: base, Tokens: protocol.TokenUsage{Input: 10}, ToolCounts: map[string]int{"read": 2}},
			{Agent: "claude", ThreadID: "bad", SourceEventID: "b", EventTS: base, Tokens: protocol.TokenUsage{Input: 10}},
		})
	var blocks protocol.BlocksResponse
	e.mustCode(e.do("GET", "/api/v1/blocks?from=2026-12-01&to=2026-12-31", nil, nil), 200).decode(t, &blocks)
	var pollIDs []string
	for _, b := range blocks.Blocks {
		switch b.Agent {
		case "antigravity":
			if b.Outcome != protocol.OutcomeFailed {
				t.Fatalf("poll outcome %s", b.Outcome)
			}
			pollIDs = append(pollIDs, b.BlockID)
		case "codex":
			if b.Outcome != protocol.OutcomeCompleted {
				t.Fatalf("codex outcome %s", b.Outcome)
			}
		case "claude":
			if b.Outcome != protocol.OutcomeFailed || b.OutcomeSource != "explicit" {
				t.Fatalf("claude %+v", b.OutcomeSource)
			}
		}
	}
	if len(pollIDs) != 3 {
		t.Fatalf("poll blocks %v", pollIDs)
	}
	var groups struct {
		Groups []protocol.AnomalyGroup `json:"groups"`
	}
	e.mustCode(e.do("GET", "/api/v1/anomalies?from=2026-12-01&to=2026-12-31&agent=antigravity", nil, nil), 200).decode(t, &groups)
	if len(groups.Groups) != 1 || groups.Groups[0].Count != 3 || groups.Groups[0].State != protocol.TriageOpen {
		t.Fatalf("groups %+v", groups.Groups)
	}
	e.mustCode(e.do("PUT", "/api/v1/anomalies/triage", protocolTriage(pollIDs, "high_errors", protocol.TriageAcknowledged), nil), 200)
	e.mustCode(e.do("GET", "/api/v1/anomalies?from=2026-12-01&to=2026-12-31&agent=antigravity&state=acknowledged", nil, nil), 200).decode(t, &groups)
	if len(groups.Groups) != 1 || groups.Groups[0].State != protocol.TriageAcknowledged {
		t.Fatalf("triage %+v", groups.Groups)
	}
	var updated protocol.WorkBlock
	e.mustCode(e.do("PUT", "/api/v1/blocks/"+pollIDs[0]+"/outcome", map[string]string{"outcome": protocol.OutcomeIncomplete}, nil), 200).decode(t, &updated)
	if updated.Outcome != protocol.OutcomeIncomplete || updated.OutcomeSource != "explicit" {
		t.Fatalf("override %+v", updated)
	}
}

func protocolTriage(ids []string, code, state string) map[string]any {
	return map[string]any{"block_ids": ids, "code": code, "state": state}
}

func TestLLMHandlers(t *testing.T) {
	var sawModel string
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		content := "ok"
		if strings.Contains(body, "작업 블록 근거") {
			content = `{"summary":"빌더 봇이 로그를 정리했습니다","notes":""}`
		} else if strings.Contains(body, "질문:") {
			content = "오류는 도구 호출 없이 반복되었습니다."
		}
		var req struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(raw, &req)
		sawModel = req.Model
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"model":%q,"usage":{"prompt_tokens":4,"completion_tokens":3},"choices":[{"message":{"role":"assistant","content":%q}}]}`, req.Model, content)
	}))
	defer llm.Close()

	e := newEnv(t, Config{AuthMode: AuthNone}, nil)
	st := protocol.DefaultServerSettings()
	if st.OutboxAlertThreshold != 20 || st.ErrorRateAlertPct != 10 {
		t.Fatalf("defaults %+v", st)
	}
	st.LLM = protocol.LLMConfig{Enabled: true, BaseURL: llm.URL + "/v1", Model: "fleet-model", Schedule: "manual"}
	e.mustCode(e.do("PUT", "/api/v1/settings", st, nil), 200)

	var view struct {
		protocol.ServerSettings
		DefaultPrompt string                 `json:"default_prompt"`
		LLMUsage      protocol.LLMUsageStats `json:"llm_usage"`
	}
	e.mustCode(e.do("GET", "/api/v1/settings", nil, nil), 200).decode(t, &view)
	if view.DefaultPrompt == "" || !strings.Contains(view.DefaultPrompt, "duration_label") || view.OutboxAlertThreshold != 20 {
		t.Fatalf("settings view prompt=%q outbox=%d", view.DefaultPrompt, view.OutboxAlertThreshold)
	}
	var testRes summarizer.TestResult
	e.mustCode(e.do("POST", "/api/v1/llm/test", map[string]any{}, nil), 200).decode(t, &testRes)
	if !testRes.OK || testRes.Model != "fleet-model" || sawModel != "fleet-model" {
		t.Fatalf("test %+v model %q", testRes, sawModel)
	}

	pr := e.namedCollector("edge", "edge", "#778899")
	e.ingestFrom(pr, "203.0.113.30",
		[]protocol.SessionMeta{{Agent: protocol.AgentGrokbot, ThreadID: "q", SourceSeq: 1, Project: "빌더 봇", Title: "질문"}},
		[]protocol.UsageEvent{{Agent: protocol.AgentGrokbot, ThreadID: "q", SourceEventID: "1", EventTS: e.now.Load() - 7200}},
	)
	var batch summarizer.BatchResult
	e.mustCode(e.do("POST", "/api/v1/llm/batch", map[string]any{"date": "2026-12-10", "limit": 5}, nil), 200).decode(t, &batch)
	if batch.Succeeded != 1 || batch.Remaining != 0 {
		t.Fatalf("batch %+v", batch)
	}
	var ask summarizer.AskResult
	e.mustCode(e.do("POST", "/api/v1/llm/ask", map[string]any{"question": "무엇을 했나", "date": "2026-12-10", "project": "빌더 봇"}, nil), 200).decode(t, &ask)
	if !strings.Contains(ask.Answer, "반복") || ask.Blocks < 1 {
		t.Fatalf("ask %+v", ask)
	}
	e.mustCode(e.do("GET", "/api/v1/settings", nil, nil), 200).decode(t, &view)
	if view.LLMUsage.Calls < 2 || view.LLMUsage.PromptTokens < 8 {
		t.Fatalf("usage %+v", view.LLMUsage)
	}
}

func TestOutboxOfflineWarning(t *testing.T) {
	st := protocol.DefaultServerSettings()
	now := int64(10_000)
	// Saved threshold of 100 still warns an offline node at 95.
	st.OutboxAlertThreshold = 100
	if got := collectorStatus(store.Collector{Approved: true, LastHeartbeatAt: now - 601, OutboxPending: 95}, st, now); got != protocol.CollectorStatusError {
		t.Fatalf("offline backlog status %s", got)
	}
	if got := collectorStatus(store.Collector{Approved: true, LastHeartbeatAt: now, OutboxPending: 95}, st, now); got != protocol.CollectorStatusOnline {
		t.Fatalf("online below threshold %s", got)
	}
	st = protocol.DefaultServerSettings()
	if got := collectorStatus(store.Collector{Approved: true, LastHeartbeatAt: now - 601, OutboxPending: 15}, st, now); got != protocol.CollectorStatusError {
		t.Fatalf("default offline floor %s", got)
	}
	if got := collectorStatus(store.Collector{Approved: true, LastHeartbeatAt: now, OutboxPending: 15}, st, now); got != protocol.CollectorStatusOnline {
		t.Fatalf("online under 20 %s", got)
	}
}

func TestPromptTitleAndNoisyBuckets(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthNone}, nil)
	pr := e.namedCollector("edge", "edge", "#aabbcc")
	prompt := "너는 AgentLog v0.2.0 작업 일지를 작성한다\n[작업 규칙 - 엄수]\n규칙을 어기지 마라"
	e.ingestFrom(pr, "203.0.113.40",
		[]protocol.SessionMeta{
			{Agent: "codex", ThreadID: "t", SourceSeq: 1, Project: "d", Title: prompt, Evidence: protocol.SessionEvidence{FilesTouched: []string{"~/SBU/AgentLog/README.md"}}},
			{Agent: "codex", ThreadID: "u", SourceSeq: 1, Project: "tmp", Title: "scratch"},
			{Agent: "codex", ThreadID: "v", SourceSeq: 1, Project: "", Title: "none"},
		},
		[]protocol.UsageEvent{
			{Agent: "codex", ThreadID: "t", SourceEventID: "1", EventTS: e.now.Load() - 7200, Tokens: protocol.TokenUsage{Input: 5}, Snippet: "README를 고친다"},
			{Agent: "codex", ThreadID: "u", SourceEventID: "2", EventTS: e.now.Load() - 7000},
			{Agent: "codex", ThreadID: "v", SourceEventID: "3", EventTS: e.now.Load() - 6800},
		})
	var blocks protocol.BlocksResponse
	e.mustCode(e.do("GET", "/api/v1/blocks?from=2026-12-01&to=2026-12-31&agent=codex", nil, nil), 200).decode(t, &blocks)
	byTitle := map[string]protocol.WorkBlock{}
	for _, b := range blocks.Blocks {
		byTitle[b.RootThreadID] = b
	}
	if byTitle["t"].Project != "AgentLog" || byTitle["t"].Title != "README를 고친다" || byTitle["t"].FileCount != 1 {
		t.Fatalf("cleaned %+v", byTitle["t"])
	}
	if byTitle["u"].Project != "" || byTitle["v"].Project != "" {
		t.Fatalf("junk projects %+v %+v", byTitle["u"].Project, byTitle["v"].Project)
	}
	var view protocol.ProjectsExplorerResponse
	e.mustCode(e.do("GET", "/api/v1/views/projects?from=2026-12-01&to=2026-12-31&agent=codex&merge_projects=true", nil, nil), 200).decode(t, &view)
	if len(view.Projects) != 2 {
		names := make([]string, len(view.Projects))
		for i, p := range view.Projects {
			names[i] = p.Project
		}
		t.Fatalf("expected AgentLog and one (미지정), got %v", names)
	}
}
