package summarizer

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Cybecho/agentlog/internal/blocks"
	"github.com/Cybecho/agentlog/internal/store"
	"github.com/Cybecho/agentlog/pkg/protocol"
)

func setup(t *testing.T) (*store.SQLiteStore, *blocks.Engine) {
	t.Helper()
	ctx := context.Background()
	repo, err := store.OpenSQLite(ctx, filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repo.Close() })
	if err := repo.CreatePairingCode(ctx, "222222", 1<<40); err != nil {
		t.Fatal(err)
	}
	if err := repo.RegisterCollectorWithCode(ctx, "222222", 1, store.Collector{ID: "c1", TokenHash: "h"}); err != nil {
		t.Fatal(err)
	}
	return repo, blocks.NewEngine(repo)
}

func enable(t *testing.T, repo *store.SQLiteStore, baseURL, key string) {
	t.Helper()
	st := protocol.DefaultServerSettings()
	st.LLM = protocol.LLMConfig{Enabled: true, BaseURL: baseURL, Model: "test-model", APIKey: key, Schedule: "hourly", IncludeSnippets: false}
	if err := repo.SaveSettings(context.Background(), st); err != nil {
		t.Fatal(err)
	}
}

func block() protocol.WorkBlock {
	return protocol.WorkBlock{BlockID: "blk_1", EvidenceHash: "hash1", Agent: "claude", Snippets: []string{"secret-ish"}}
}

func TestDisabledMakesNoCalls(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer srv.Close()
	repo, eng := setup(t)
	s := New(repo, eng)
	ctx := context.Background()

	if _, err := s.SummarizeBlock(ctx, block()); !errors.Is(err, ErrDisabled) {
		t.Fatalf("default settings: %v", err)
	}
	st := protocol.DefaultServerSettings()
	st.LLM = protocol.LLMConfig{Enabled: true, BaseURL: srv.URL, Model: ""} // incomplete
	_ = repo.SaveSettings(ctx, st)
	if _, err := s.SummarizeBlock(ctx, block()); !errors.Is(err, ErrDisabled) {
		t.Fatalf("incomplete: %v", err)
	}
	if n, err := s.tick(ctx); n != 0 || err != nil {
		t.Fatalf("tick n=%d err=%v", n, err)
	}
	if calls.Load() != 0 {
		t.Fatalf("external calls: %d", calls.Load())
	}
}

func TestSummarizeBlockSuccess(t *testing.T) {
	var gotAuth string
	var gotReq chatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
			http.Error(w, "bad path", 404)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotReq)
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{
			"role": "assistant", "content": "```json\n{\"summary\":\"로그 파서를 수정함.\",\"notes\":\"\"}\n```"}}}})
	}))
	defer srv.Close()
	repo, eng := setup(t)
	enable(t, repo, srv.URL+"/v1/", "sk-test")
	s := New(repo, eng)
	res, err := s.SummarizeBlock(context.Background(), block())
	if err != nil || res.Status != protocol.LLMStatusDone || res.LLMSummary != "로그 파서를 수정함." {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if gotAuth != "Bearer sk-test" || gotReq.Model != "test-model" || len(gotReq.Messages) != 2 {
		t.Fatalf("auth=%q req=%+v", gotAuth, gotReq)
	}
	if containsStr(gotReq.Messages[1].Content, "secret-ish") {
		t.Fatal("snippets sent although IncludeSnippets=false")
	}
	m, _ := repo.GetBlockSummaries(context.Background(), []string{"blk_1"})
	if m["blk_1"].Status != "done" || m["blk_1"].EvidenceHash != "hash1" || m["blk_1"].Model != "test-model" {
		t.Fatalf("stored=%+v", m["blk_1"])
	}
}

func TestNoAuthHeaderWithoutKey(t *testing.T) {
	var hadAuth atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hadAuth.Store(r.Header.Get("Authorization") != "")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"{\"summary\":\"ok\",\"notes\":\"n\"}"}}]}`))
	}))
	defer srv.Close()
	repo, eng := setup(t)
	enable(t, repo, srv.URL, "")
	res, err := New(repo, eng).SummarizeBlock(context.Background(), block())
	if err != nil || res.LLMNotes != "n" || hadAuth.Load() {
		t.Fatalf("res=%+v err=%v auth=%v", res, err, hadAuth.Load())
	}
}

func TestSummarizeBlockFailureRecorded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream down", http.StatusBadGateway)
	}))
	defer srv.Close()
	repo, eng := setup(t)
	enable(t, repo, srv.URL, "k")
	res, err := New(repo, eng).SummarizeBlock(context.Background(), block())
	if err == nil || res.Status != protocol.LLMStatusFailed {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	m, _ := repo.GetBlockSummaries(context.Background(), []string{"blk_1"})
	if m["blk_1"].Status != "failed" || m["blk_1"].LLMSummary != "" {
		t.Fatalf("stored=%+v", m["blk_1"])
	}
}

func TestParseOutput(t *testing.T) {
	if _, err := parseOutput("no json"); err == nil {
		t.Fatal("expected error")
	}
	if _, err := parseOutput(`{"summary":"","notes":"x"}`); err == nil {
		t.Fatal("expected empty summary error")
	}
	out, err := parseOutput(`Here: {"summary":" a ","notes":" b "} done`)
	if err != nil || out.Summary != "a" || out.Notes != "b" {
		t.Fatalf("out=%+v err=%v", out, err)
	}
}

func TestSchedulerRunsAndCancels(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"{\"summary\":\"s\",\"notes\":\"\"}"}}]}`))
	}))
	defer srv.Close()
	repo, eng := setup(t)
	enable(t, repo, srv.URL, "")
	now := time.Now()
	ctx := context.Background()
	// one completed block (1h ago) and one in-progress block (1 min ago)
	_, err := repo.UpsertEvents(ctx, "c1", []protocol.UsageEvent{
		{Agent: "claude", ThreadID: "a", SourceEventID: "1", EventTS: now.Add(-time.Hour).Unix()},
		{Agent: "claude", ThreadID: "b", SourceEventID: "2", EventTS: now.Add(-time.Minute).Unix()},
	})
	if err != nil {
		t.Fatal(err)
	}
	s := New(repo, eng, WithPollInterval(10*time.Millisecond), WithClock(func() time.Time { return now }))
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- s.Run(runCtx) }()
	deadline := time.Now().Add(5 * time.Second)
	for calls.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // further ticks must not re-run within the interval
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop on cancel")
	}
	if calls.Load() != 1 {
		t.Fatalf("expected exactly 1 LLM call, got %d", calls.Load())
	}
}

func TestLLMEvidenceSeparatesClockDurationAndMultipliers(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Seoul")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 9, 10, 2, 50, 0, loc).Unix()
	end := time.Date(2026, 12, 9, 11, 41, 10, 0, loc).Unix()
	mk := func(nc int64) protocol.WorkBlock {
		return protocol.WorkBlock{StartTS: start, EndTS: end, DurationSec: end - start, Tokens: protocol.TokenUsage{Input: nc}}
	}
	// Same distribution as blocks.TestAnomalies: median 10.0k → 20.0x, mean 54.0k → 3.7x.
	spike := []protocol.WorkBlock{mk(10_000), mk(10_000), mk(10_000), mk(200_000), mk(40_000)}
	blocks.DetectAnomalies(spike, loc)
	var flag protocol.AnomalyFlag
	for _, a := range spike[3].Anomalies {
		if a.Code == blocks.AnomalyTokenSpike {
			flag = a
		}
	}
	const wantDetails = "비캐시 토큰 200.0k (중앙값 10.0k의 20.0배, 평균 54.0k의 3.7배)"
	if flag.Details != wantDetails {
		t.Fatalf("anomaly details=%q", flag.Details)
	}
	b := protocol.WorkBlock{
		BlockID: "blk_clock", EvidenceHash: "h", Agent: "codex",
		StartTS: start, EndTS: end, DurationSec: end - start,
		RuleSummary: blocks.RuleSummary(protocol.WorkBlock{Agent: "codex", StartTS: start, EndTS: end, DurationSec: end - start}, loc),
		Anomalies:   []protocol.AnomalyFlag{flag},
	}
	var body string
	var system string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if len(req.Messages) >= 2 {
			system, body = req.Messages[0].Content, req.Messages[1].Content
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"summary\":\"ok\",\"notes\":\"\"}"}}]}`))
	}))
	defer srv.Close()
	repo, eng := setup(t)
	enable(t, repo, srv.URL, "k")
	if _, err := New(repo, eng).SummarizeBlock(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(system, "중앙값 배율을 평균에 다시 붙이지 마세요") || !strings.Contains(system, "duration_label") {
		t.Fatalf("system prompt missing duration/multiplier guard: %s", system)
	}
	for _, want := range []string{"duration_label", "1시간 39분", "10:02~11:41", "중앙값 10.0k의 20.0배", "평균 54.0k의 3.7배"} {
		if !strings.Contains(body, want) {
			t.Fatalf("LLM evidence missing %q: %s", want, body)
		}
	}
	if strings.Contains(body, "1시간 38분") || strings.Count(body, "20.0배") != 1 {
		t.Fatalf("LLM evidence inherited a false duration or multiplier: %s", body)
	}
}

func containsStr(s, sub string) bool { return strings.Contains(s, sub) }

func TestRunOnceExcludesOldButManualAllowsIt(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"summary\":\"ok\"}"}}]}`))
	}))
	defer srv.Close()
	repo, eng := setup(t)
	enable(t, repo, srv.URL, "")
	now := time.Now()
	ctx := context.Background()
	_, err := repo.UpsertEvents(ctx, "c1", []protocol.UsageEvent{{Agent: "codex", ThreadID: "old", SourceEventID: "1", EventTS: now.Add(-8 * 24 * time.Hour).Unix()}, {Agent: "codex", ThreadID: "new", SourceEventID: "2", EventTS: now.Add(-time.Hour).Unix()}})
	if err != nil {
		t.Fatal(err)
	}
	s := New(repo, eng, WithClock(func() time.Time { return now }))
	n, err := s.RunOnce(ctx, now.Add(-9*24*time.Hour), now)
	if err != nil || n != 1 || calls.Load() != 1 {
		t.Fatalf("n=%d calls=%d err=%v", n, calls.Load(), err)
	}
	if _, err = s.SummarizeBlock(ctx, protocol.WorkBlock{BlockID: "old-manual", EndTS: now.Add(-8 * 24 * time.Hour).Unix()}); err != nil || calls.Load() != 2 {
		t.Fatalf("manual calls=%d err=%v", calls.Load(), err)
	}
}
