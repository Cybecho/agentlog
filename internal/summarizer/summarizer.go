// Package summarizer implements the optional OpenAI-compatible asynchronous
// work-block summarizer. When LLM settings are disabled or incomplete it
// performs no external calls at all.
package summarizer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Cybecho/agentlog/internal/blocks"
	"github.com/Cybecho/agentlog/internal/store"
	"github.com/Cybecho/agentlog/pkg/protocol"
)

// ErrDisabled is returned when the LLM summarizer is not configured.
var ErrDisabled = errors.New("summarizer: disabled")

// errRateLimited marks an HTTP 429 answer: the caller may wait and retry.
var errRateLimited = errors.New("summarizer: http 429")

const (
	defaultTimeout   = 60 * time.Second
	maxResponseBytes = 1 << 20
	maxBlocksPerRun  = 50
)

const defaultSystemPrompt = `당신은 개발자의 AI 에이전트 작업 일지를 작성하는 비서입니다.
주어진 작업 블록 근거(JSON)만 사용해 한국어로 간결하게 요약하세요. 추측하지 마세요.
작업 시간 길이는 duration_label(화면 시각을 분 단위로 자른 길이)을 쓰세요. duration_sec를 60으로 나눈 몫은 화면보다 1분 짧을 수 있습니다.
이상 징후 details의 배율은 중앙값과 평균이 각각 따로 적혀 있습니다. 중앙값 배율을 평균에 다시 붙이지 마세요.
반드시 다음 JSON 객체 하나만 출력하세요: {"summary":"1~2문장 요약","notes":"특이사항 또는 빈 문자열"}`

// Summarizer produces LLM summaries for work blocks and caches them in the store.
type Summarizer struct {
	repo   store.Repository
	engine *blocks.Engine
	client *http.Client
	log    *slog.Logger
	now    func() time.Time

	// pollInterval controls how often Run re-checks settings and schedule.
	pollInterval time.Duration

	mu      sync.Mutex
	lastRun time.Time
	topics  topicState

	topicMu   sync.Mutex    // held during a topic pass
	topicWake chan struct{} // starts a pass early
	topicGap  time.Duration // pause between topic calls
	rateWait  time.Duration // pause after a 429
}

// Option customizes a Summarizer.
type Option func(*Summarizer)

// WithHTTPClient sets the HTTP client used for LLM calls.
func WithHTTPClient(c *http.Client) Option { return func(s *Summarizer) { s.client = c } }

// WithLogger sets the logger.
func WithLogger(l *slog.Logger) Option { return func(s *Summarizer) { s.log = l } }

// WithPollInterval sets the scheduler's settings polling interval.
func WithPollInterval(d time.Duration) Option { return func(s *Summarizer) { s.pollInterval = d } }

// WithTopicPacing sets the pause between topic calls and after a 429 answer.
func WithTopicPacing(gap, rateWait time.Duration) Option {
	return func(s *Summarizer) { s.topicGap, s.rateWait = gap, rateWait }
}

// WithClock overrides the time source (tests).
func WithClock(now func() time.Time) Option { return func(s *Summarizer) { s.now = now } }

// New creates a Summarizer.
func New(repo store.Repository, engine *blocks.Engine, opts ...Option) *Summarizer {
	s := &Summarizer{
		repo:         repo,
		engine:       engine,
		client:       &http.Client{Timeout: defaultTimeout},
		log:          slog.Default(),
		now:          time.Now,
		pollInterval: time.Minute,
		topicWake:    make(chan struct{}, 1),
		topicGap:     defaultTopicGap,
		rateWait:     defaultRateWait,
	}
	for _, o := range opts {
		o(s)
	}
	return s
}

// IsEnabled reports whether cfg allows external LLM calls.
func IsEnabled(cfg protocol.LLMConfig) bool {
	return cfg.Enabled && strings.TrimSpace(cfg.BaseURL) != "" && strings.TrimSpace(cfg.Model) != ""
}

// Result is the outcome of summarizing one block.
type Result struct {
	Status     string
	LLMSummary string
	LLMNotes   string
}

// SummarizeBlock summarizes a single block using current settings and stores
// the result. On failure the status "failed" is stored (the rule summary is
// unaffected) and the error is returned. Returns ErrDisabled without any
// external call when the LLM is not configured.
func (s *Summarizer) SummarizeBlock(ctx context.Context, b protocol.WorkBlock) (Result, error) {
	st, err := s.repo.GetSettings(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("summarizer: load settings: %w", err)
	}
	cfg := st.LLM
	if !IsEnabled(cfg) {
		return Result{Status: protocol.LLMStatusNone}, ErrDisabled
	}
	start := s.now()
	loc, err := time.LoadLocation(st.Timezone)
	if err != nil {
		loc = time.FixedZone("KST", 9*3600)
	}
	summary, notes, callErr := s.call(ctx, cfg, b, loc)
	rec := store.BlockSummary{
		BlockID:      b.BlockID,
		EvidenceHash: b.EvidenceHash,
		Model:        cfg.Model,
		UpdatedAt:    s.now().Unix(),
	}
	if callErr != nil {
		rec.Status = protocol.LLMStatusFailed
	} else {
		rec.Status = protocol.LLMStatusDone
		rec.LLMSummary, rec.LLMNotes = summary, notes
	}
	// Persist even if the request context was cancelled mid-call.
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.repo.UpsertBlockSummary(saveCtx, rec); err != nil {
		return Result{}, fmt.Errorf("summarizer: save: %w", err)
	}
	durMs := s.now().Sub(start).Milliseconds()
	if durMs < 0 {
		durMs = 0
	}
	if callErr != nil {
		s.log.Warn("summarizer.block_failed", "block_id", b.BlockID, "model", cfg.Model, "duration_ms", durMs, "err", callErr)
	} else {
		s.log.Info("summarizer.block_done", "block_id", b.BlockID, "model", cfg.Model, "duration_ms", durMs)
	}
	return Result{Status: rec.Status, LLMSummary: rec.LLMSummary, LLMNotes: rec.LLMNotes}, callErr
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatRequest struct {
	Model       string        `json:"model"`
	Messages    []chatMessage `json:"messages"`
	Temperature float64       `json:"temperature"`
}

type chatResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		Message chatMessage `json:"message"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// DefaultSystemPrompt is the prompt used when the custom field is blank.
func DefaultSystemPrompt() string { return defaultSystemPrompt }

// TestResult is the outcome of a connectivity check against the configured endpoint.
type TestResult struct {
	OK               bool   `json:"ok"`
	Model            string `json:"model,omitempty"`
	LatencyMS        int64  `json:"latency_ms"`
	Message          string `json:"message"`
	PromptTokens     int    `json:"prompt_tokens,omitempty"`
	CompletionTokens int    `json:"completion_tokens,omitempty"`
}

// BatchResult reports one slice of a manual summary backfill.
type BatchResult struct {
	Processed int      `json:"processed"`
	Succeeded int      `json:"succeeded"`
	Failed    int      `json:"failed"`
	Remaining int      `json:"remaining"`
	Errors    []string `json:"errors,omitempty"`
}

// AskResult is a free-form answer grounded in block evidence.
type AskResult struct {
	Answer           string `json:"answer"`
	Model            string `json:"model,omitempty"`
	Blocks           int    `json:"blocks"`
	PromptTokens     int    `json:"prompt_tokens,omitempty"`
	CompletionTokens int    `json:"completion_tokens,omitempty"`
}

type llmOutput struct {
	Summary string `json:"summary"`
	Notes   string `json:"notes"`
}

func blockEvidence(b protocol.WorkBlock, includeSnippets bool, loc *time.Location) map[string]any {
	ev := map[string]any{
		"agent":          b.Agent,
		"project":        b.Project,
		"title":          b.Title,
		"start_ts":       b.StartTS,
		"end_ts":         b.EndTS,
		"duration_sec":   b.DurationSec,
		"duration_label": blocks.DisplayDuration(b.StartTS, b.EndTS, loc),
		"event_count":    b.EventCount,
		"child_threads":  len(b.ChildThreadIDs),
		"gateways":       b.Gateways,
		"models":         b.Models,
		"tokens":         b.Tokens,
		"files_touched":  b.FilesTouched,
		"tools":          b.Tools,
		"errors":         b.Errors,
		"git_branch":     b.GitBranch,
		"rule_summary":   b.RuleSummary,
		"anomalies":      b.Anomalies,
		"collector_name": b.CollectorName,
	}
	if includeSnippets && len(b.Snippets) > 0 {
		ev["snippets"] = b.Snippets
	}
	return ev
}

func (s *Summarizer) call(ctx context.Context, cfg protocol.LLMConfig, b protocol.WorkBlock, loc *time.Location) (string, string, error) {
	evidence, err := json.Marshal(blockEvidence(b, cfg.IncludeSnippets, loc))
	if err != nil {
		return "", "", err
	}
	system := defaultSystemPrompt
	if p := strings.TrimSpace(cfg.CustomPrompt); p != "" {
		system += "\n\n추가 지침:\n" + p
	}
	body, err := json.Marshal(chatRequest{
		Model:       cfg.Model,
		Temperature: 0.2,
		Messages: []chatMessage{
			{Role: "system", Content: system},
			{Role: "user", Content: "작업 블록 근거:\n" + string(evidence)},
		},
	})
	if err != nil {
		return "", "", err
	}
	endpoint := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/") + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", "", fmt.Errorf("summarizer: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if key := strings.TrimSpace(cfg.APIKey); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("summarizer: request: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return "", "", fmt.Errorf("summarizer: read response: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		return "", "", fmt.Errorf("summarizer: http %d: %s", resp.StatusCode, truncate(strings.TrimSpace(string(raw)), 200))
	}
	var cr chatResponse
	if err := json.Unmarshal(raw, &cr); err != nil {
		return "", "", fmt.Errorf("summarizer: decode response: %w", err)
	}
	if cr.Error != nil && cr.Error.Message != "" {
		return "", "", fmt.Errorf("summarizer: api error: %s", cr.Error.Message)
	}
	if len(cr.Choices) == 0 {
		return "", "", errors.New("summarizer: empty choices")
	}
	model := cr.Model
	if model == "" {
		model = cfg.Model
	}
	_ = s.repo.AddLLMUsage(ctx, "summary", model, cr.Usage.PromptTokens, cr.Usage.CompletionTokens, s.now().Unix())
	out, err := parseOutput(cr.Choices[0].Message.Content)
	if err != nil {
		return "", "", err
	}
	return out.Summary, out.Notes, nil
}

// postChat sends one chat completion and returns the assistant text plus token usage.
func (s *Summarizer) postChat(ctx context.Context, cfg protocol.LLMConfig, system, user string) (string, chatResponse, error) {
	body, err := json.Marshal(chatRequest{
		Model:       cfg.Model,
		Temperature: 0.2,
		Messages: []chatMessage{
			{Role: "system", Content: system},
			{Role: "user", Content: user},
		},
	})
	if err != nil {
		return "", chatResponse{}, err
	}
	endpoint := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/") + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", chatResponse{}, fmt.Errorf("summarizer: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if key := strings.TrimSpace(cfg.APIKey); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return "", chatResponse{}, fmt.Errorf("summarizer: request: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return "", chatResponse{}, fmt.Errorf("summarizer: read response: %w", err)
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return "", chatResponse{}, fmt.Errorf("%w: %s", errRateLimited, truncate(strings.TrimSpace(string(raw)), 200))
	}
	if resp.StatusCode/100 != 2 {
		return "", chatResponse{}, fmt.Errorf("summarizer: http %d: %s", resp.StatusCode, truncate(strings.TrimSpace(string(raw)), 200))
	}
	var cr chatResponse
	if err := json.Unmarshal(raw, &cr); err != nil {
		return "", chatResponse{}, fmt.Errorf("summarizer: decode response: %w", err)
	}
	if cr.Error != nil && cr.Error.Message != "" {
		return "", cr, fmt.Errorf("summarizer: api error: %s", cr.Error.Message)
	}
	if len(cr.Choices) == 0 || strings.TrimSpace(cr.Choices[0].Message.Content) == "" {
		return "", cr, errors.New("summarizer: empty choices")
	}
	if cr.Model == "" {
		cr.Model = cfg.Model
	}
	return cr.Choices[0].Message.Content, cr, nil
}

func llmReady(cfg protocol.LLMConfig) error {
	if strings.TrimSpace(cfg.BaseURL) == "" || strings.TrimSpace(cfg.Model) == "" {
		return ErrDisabled
	}
	return nil
}

// Test checks that the configured endpoint accepts a tiny chat completion.
func (s *Summarizer) Test(ctx context.Context, cfg protocol.LLMConfig) (TestResult, error) {
	start := time.Now()
	res := TestResult{Model: cfg.Model}
	if err := llmReady(cfg); err != nil {
		res.Message = "Base URL과 Model이 필요합니다"
		return res, err
	}
	content, cr, err := s.postChat(ctx, cfg, "Reply with exactly: ok", "ping")
	res.LatencyMS = time.Since(start).Milliseconds()
	res.Model = cr.Model
	res.PromptTokens = cr.Usage.PromptTokens
	res.CompletionTokens = cr.Usage.CompletionTokens
	if err != nil {
		res.Message = err.Error()
		return res, err
	}
	res.OK = true
	res.Message = "연결되었습니다 (" + truncate(strings.TrimSpace(content), 80) + ")"
	return res, nil
}

// Ask answers a question from evidence the caller already assembled.
func (s *Summarizer) Ask(ctx context.Context, cfg protocol.LLMConfig, system, user string) (AskResult, error) {
	if err := llmReady(cfg); err != nil {
		return AskResult{}, err
	}
	content, cr, err := s.postChat(ctx, cfg, system, user)
	if err != nil {
		return AskResult{}, err
	}
	return AskResult{
		Answer: strings.TrimSpace(content), Model: cr.Model,
		PromptTokens: cr.Usage.PromptTokens, CompletionTokens: cr.Usage.CompletionTokens,
	}, nil
}

// Batch summarizes blocks in [from, to) that do not yet have an LLM summary.
// limit bounds one request so the UI can show progress and call again.
func (s *Summarizer) Batch(ctx context.Context, from, to time.Time, limit int) (BatchResult, error) {
	st, err := s.repo.GetSettings(ctx)
	if err != nil {
		return BatchResult{}, err
	}
	if err := llmReady(st.LLM); err != nil {
		return BatchResult{}, err
	}
	if limit < 1 || limit > 20 {
		limit = 10
	}
	resp, err := s.engine.Compute(ctx, blocks.Query{
		FromTS: from.Unix(), ToTS: to.Unix(), IdleGapMin: st.IdleGapMinutes, Timezone: st.Timezone,
	})
	if err != nil {
		return BatchResult{}, err
	}
	var pending []protocol.WorkBlock
	for _, b := range resp.Blocks {
		if b.LLMStatus == protocol.LLMStatusNone || b.LLMStatus == "" {
			pending = append(pending, b)
		}
	}
	var out BatchResult
	for _, b := range pending {
		if out.Processed >= limit || ctx.Err() != nil {
			break
		}
		out.Processed++
		if _, err := s.SummarizeBlock(ctx, b); err != nil {
			out.Failed++
			if len(out.Errors) < 5 {
				out.Errors = append(out.Errors, b.BlockID+": "+truncate(err.Error(), 160))
			}
		} else {
			out.Succeeded++
		}
	}
	out.Remaining = len(pending) - out.Processed
	if out.Remaining < 0 {
		out.Remaining = 0
	}
	return out, nil
}

// parseOutput extracts {"summary","notes"} from model content, tolerating
// code fences or surrounding prose.
func parseOutput(content string) (llmOutput, error) {
	c := strings.TrimSpace(content)
	i, j := strings.Index(c, "{"), strings.LastIndex(c, "}")
	if i < 0 || j <= i {
		return llmOutput{}, errors.New("summarizer: no JSON object in model output")
	}
	var out llmOutput
	if err := json.Unmarshal([]byte(c[i:j+1]), &out); err != nil {
		return llmOutput{}, fmt.Errorf("summarizer: invalid JSON in model output: %w", err)
	}
	out.Summary, out.Notes = strings.TrimSpace(out.Summary), strings.TrimSpace(out.Notes)
	if out.Summary == "" {
		return llmOutput{}, errors.New("summarizer: empty summary")
	}
	return out, nil
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// scheduleInterval maps a schedule name to its run interval (0 = manual only).
func scheduleInterval(schedule string) time.Duration {
	switch strings.ToLower(strings.TrimSpace(schedule)) {
	case "hourly":
		return time.Hour
	case "daily":
		return 24 * time.Hour
	default:
		return 0
	}
}

// Run is the background scheduler. It polls settings every pollInterval and,
// when enabled with an hourly/daily schedule, summarizes unsummarized blocks.
// It returns when ctx is cancelled.
func (s *Summarizer) Run(ctx context.Context) error {
	t := time.NewTicker(s.pollInterval)
	defer t.Stop()
	for {
		if _, err := s.tick(ctx); err != nil && ctx.Err() == nil {
			s.log.Warn("summarizer run failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// tick runs one scheduler iteration; it returns the number of blocks attempted.
func (s *Summarizer) tick(ctx context.Context) (int, error) {
	st, err := s.repo.GetSettings(ctx)
	if err != nil {
		return 0, err
	}
	interval := scheduleInterval(st.LLM.Schedule)
	if !IsEnabled(st.LLM) || interval == 0 {
		return 0, nil
	}
	now := s.now()
	s.mu.Lock()
	due := s.lastRun.IsZero() || now.Sub(s.lastRun) >= interval
	if due {
		s.lastRun = now
	}
	s.mu.Unlock()
	if !due {
		return 0, nil
	}
	return s.RunOnce(ctx, now.Add(-interval-24*time.Hour), now)
}

// RunOnce summarizes completed blocks in [from, to) whose LLM status is none.
// Blocks still within the idle gap of `to` are skipped as in-progress.
func (s *Summarizer) RunOnce(ctx context.Context, from, to time.Time) (int, error) {
	st, err := s.repo.GetSettings(ctx)
	if err != nil {
		return 0, err
	}
	if !IsEnabled(st.LLM) {
		return 0, ErrDisabled
	}
	resp, err := s.engine.Compute(ctx, blocks.Query{
		FromTS: from.Unix(), ToTS: to.Unix(), IdleGapMin: st.IdleGapMinutes, Timezone: st.Timezone,
	})
	if err != nil {
		return 0, err
	}
	gap := int64(st.IdleGapMinutes) * 60
	if gap <= 0 {
		gap = blocks.DefaultIdleGapMinutes * 60
	}
	cutoff := s.now().Add(-7 * 24 * time.Hour).Unix()
	n := 0
	succeeded, failed := 0, 0
	for _, b := range resp.Blocks {
		if ctx.Err() != nil {
			return n, ctx.Err()
		}
		if n >= maxBlocksPerRun {
			break
		}
		if b.LLMStatus != protocol.LLMStatusNone || b.EndTS < cutoff || b.EndTS > s.now().Unix() || to.Unix()-b.EndTS < gap {
			continue
		}
		n++
		if _, err := s.SummarizeBlock(ctx, b); err != nil {
			failed++
		} else {
			succeeded++
		}
	}
	if n > 0 {
		s.log.Info("summarizer.batch_done", "attempted", n, "succeeded", succeeded, "failed", failed, "model", st.LLM.Model)
	}
	return n, nil
}
