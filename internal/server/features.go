package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Cybecho/agentlog/internal/blocks"
	"github.com/Cybecho/agentlog/internal/summarizer"
	"github.com/Cybecho/agentlog/pkg/protocol"
)

type outcomeRequest struct {
	Outcome string `json:"outcome"`
}

type triageRequest struct {
	BlockIDs []string `json:"block_ids"`
	Code     string   `json:"code"`
	State    string   `json:"state"`
}

type batchRequest struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Date  string `json:"date"`
	Limit int    `json:"limit"`
}

type askRequest struct {
	Question    string `json:"question"`
	From        string `json:"from"`
	To          string `json:"to"`
	Date        string `json:"date"`
	Agent       string `json:"agent"`
	Project     string `json:"project"`
	BlockID     string `json:"block_id"`
	AnomalyCode string `json:"anomaly_code"`
}

type settingsView struct {
	protocol.ServerSettings
	DefaultPrompt string                 `json:"default_prompt"`
	LLMUsage      protocol.LLMUsageStats `json:"llm_usage"`
}

func (sv *service) setBlockOutcome(ctx context.Context, blockID, outcome string) (protocol.WorkBlock, error) {
	blockID = strings.TrimSpace(blockID)
	if blockID == "" {
		return protocol.WorkBlock{}, errBadRequest("block_id is required")
	}
	outcome = strings.ToLower(strings.TrimSpace(outcome))
	if outcome != "" && !protocol.ValidOutcome(outcome) {
		return protocol.WorkBlock{}, errBadRequest("outcome must be completed, failed, or incomplete")
	}
	if err := sv.repo.UpsertBlockOutcome(ctx, blockID, outcome, sv.now().Unix()); err != nil {
		return protocol.WorkBlock{}, err
	}
	sv.bumpGen()
	st, err := sv.repo.GetSettings(ctx)
	if err != nil {
		return protocol.WorkBlock{}, err
	}
	b, err := sv.engine.FindBlock(ctx, blockID, st.IdleGapMinutes, st.Timezone, sv.now())
	if err != nil {
		return protocol.WorkBlock{}, err
	}
	resp := protocol.BlocksResponse{IdleGapMin: st.IdleGapMinutes, Blocks: []protocol.WorkBlock{b}}
	if err := sv.applyBlockMeta(ctx, &resp); err != nil {
		return protocol.WorkBlock{}, err
	}
	return resp.Blocks[0], nil
}

func (sv *service) setAnomalyTriage(ctx context.Context, req triageRequest) (int, error) {
	state := strings.ToLower(strings.TrimSpace(req.State))
	code := strings.TrimSpace(req.Code)
	if !protocol.ValidTriage(state) {
		return 0, errBadRequest("state must be open, acknowledged, resolved, or muted")
	}
	if code == "" {
		return 0, errBadRequest("code is required")
	}
	if len(req.BlockIDs) == 0 {
		return 0, errBadRequest("block_ids is required")
	}
	if len(req.BlockIDs) > 500 {
		return 0, errBadRequest("block_ids is too long")
	}
	now := sv.now().Unix()
	n := 0
	for _, id := range req.BlockIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if err := sv.repo.UpsertAnomalyTriage(ctx, id, code, state, now); err != nil {
			return n, err
		}
		n++
	}
	sv.bumpGen()
	return n, nil
}

func (sv *service) anomalyGroups(ctx context.Context, p blocksParams, state string) ([]protocol.AnomalyGroup, error) {
	q, err := sv.blocksQuery(ctx, p)
	if err != nil {
		return nil, err
	}
	_, loc, err := sv.settings(ctx)
	if err != nil {
		return nil, err
	}
	bs, err := sv.collectBlocks(ctx, q, loc) // chunked for long ranges, uncached
	if err != nil {
		return nil, err
	}
	groups := blocks.GroupAnomalies(bs)
	state = strings.ToLower(strings.TrimSpace(state))
	if state == "" || !protocol.ValidTriage(state) {
		return groups, nil
	}
	filtered := make([]protocol.AnomalyGroup, 0, len(groups))
	for _, g := range groups {
		if g.State == state {
			filtered = append(filtered, g)
		}
	}
	return filtered, nil
}

// searchBlocks returns the newest matching blocks within the last days days
// (days=all searches the whole history; empty or invalid defaults to 90).
func (sv *service) searchBlocks(ctx context.Context, q, daysParam string) ([]protocol.SearchHit, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return []protocol.SearchHit{}, nil
	}
	if len(q) > 200 {
		return nil, errBadRequest("q is too long")
	}
	days, all, err := parseDaysParam(daysParam, 90)
	if err != nil {
		days, all = 90, false // lenient: search never fails on a bad days value
	}
	st, loc, err := sv.settings(ctx)
	if err != nil {
		return nil, err
	}
	to := sv.now().Unix() + 1
	from := to - days*86400
	if all {
		if from, err = sv.allTimeFrom(ctx, loc); err != nil {
			return nil, err
		}
	}
	const limit = 30
	hits := make([]protocol.SearchHit, 0, limit)
	// Walk backwards in monthly windows and stop once enough hits are found,
	// so all-history searches stay cheap when recent matches exist.
	for end := to; end > from && len(hits) < limit; {
		start := max(from, localMidnight(time.Unix(end-1, 0), loc).AddDate(0, 0, -metricsChunkDays+1).Unix())
		resp, err := sv.queryBlocks(ctx, blocks.Query{
			FromTS: start, ToTS: end, IdleGapMin: st.IdleGapMinutes, Timezone: st.Timezone, Q: q,
		}, false)
		if err != nil {
			return nil, err
		}
		for i := len(resp.Blocks) - 1; i >= 0 && len(hits) < limit; i-- {
			b := resp.Blocks[i]
			hits = append(hits, protocol.SearchHit{
				BlockID: b.BlockID, Agent: b.Agent, Project: b.Project, Title: b.Title,
				StartTS: b.StartTS, EndTS: b.EndTS, Outcome: b.Outcome, FileCount: b.FileCount,
			})
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		end = start
	}
	return hits, nil
}

func (sv *service) settingsView(ctx context.Context) (settingsView, error) {
	st, err := sv.getSettings(ctx)
	if err != nil {
		return settingsView{}, err
	}
	usage, err := sv.repo.LLMUsageTotals(ctx)
	if err != nil {
		return settingsView{}, err
	}
	return settingsView{ServerSettings: st, DefaultPrompt: summarizer.DefaultSystemPrompt(), LLMUsage: usage}, nil
}

func (sv *service) llmTest(ctx context.Context) (summarizer.TestResult, error) {
	if sv.sum == nil {
		return summarizer.TestResult{}, errLLMDisabled
	}
	st, err := sv.repo.GetSettings(ctx)
	if err != nil {
		return summarizer.TestResult{}, err
	}
	res, err := sv.sum.Test(ctx, st.LLM)
	if err != nil {
		return res, err
	}
	_ = sv.repo.AddLLMUsage(ctx, "test", res.Model, res.PromptTokens, res.CompletionTokens, sv.now().Unix())
	return res, nil
}

func (sv *service) llmBatch(ctx context.Context, req batchRequest) (summarizer.BatchResult, error) {
	if sv.sum == nil {
		return summarizer.BatchResult{}, errLLMDisabled
	}
	_, loc, err := sv.settings(ctx)
	if err != nil {
		return summarizer.BatchResult{}, err
	}
	from, to, err := rangeFromRequest(req.Date, req.From, req.To, loc, sv.now(), func() (int64, error) { return sv.allTimeFrom(ctx, loc) })
	if err != nil {
		return summarizer.BatchResult{}, err
	}
	return sv.sum.Batch(ctx, from, to, req.Limit)
}

func (sv *service) llmAsk(ctx context.Context, req askRequest) (summarizer.AskResult, error) {
	if sv.sum == nil {
		return summarizer.AskResult{}, errLLMDisabled
	}
	q := strings.TrimSpace(req.Question)
	if q == "" {
		return summarizer.AskResult{}, errBadRequest("question is required")
	}
	if len(q) > 2000 {
		return summarizer.AskResult{}, errBadRequest("question is too long")
	}
	st, loc, err := sv.settings(ctx)
	if err != nil {
		return summarizer.AskResult{}, err
	}
	if !summarizer.IsEnabled(st.LLM) && strings.TrimSpace(st.LLM.BaseURL) == "" {
		return summarizer.AskResult{}, errLLMDisabled
	}
	from, to, err := rangeFromRequest(req.Date, req.From, req.To, loc, sv.now(), func() (int64, error) { return sv.allTimeFrom(ctx, loc) })
	if err != nil {
		return summarizer.AskResult{}, err
	}
	resp, err := sv.queryBlocks(ctx, blocks.Query{
		FromTS: from.Unix(), ToTS: to.Unix(), IdleGapMin: st.IdleGapMinutes, Timezone: st.Timezone,
		Agent: strings.TrimSpace(req.Agent), Project: strings.TrimSpace(req.Project),
	}, false)
	if err != nil {
		return summarizer.AskResult{}, err
	}
	focus := strings.TrimSpace(req.BlockID)
	evidence := make([]map[string]any, 0, 40)
	for _, b := range resp.Blocks {
		if focus != "" && b.BlockID != focus {
			continue
		}
		if code := strings.TrimSpace(req.AnomalyCode); code != "" && !hasAnomalyCode(b, code) && b.BlockID != focus {
			continue
		}
		evidence = append(evidence, map[string]any{
			"block_id": b.BlockID, "agent": b.Agent, "project": b.Project, "title": b.Title,
			"outcome": b.Outcome, "errors": b.Errors, "file_count": b.FileCount,
			"tokens_known": b.TokensKnown, "tokens": b.Tokens.Total(),
			"tools": b.Tools, "anomalies": b.Anomalies, "summary": b.RuleSummary,
			"llm_summary": b.LLMSummary,
		})
		if len(evidence) >= 40 {
			break
		}
	}
	if focus != "" && len(evidence) == 0 {
		if b, ferr := sv.engine.FindBlock(ctx, focus, st.IdleGapMinutes, st.Timezone, sv.now()); ferr == nil {
			evidence = append(evidence, map[string]any{
				"block_id": b.BlockID, "agent": b.Agent, "project": b.Project, "title": b.Title,
				"outcome": b.Outcome, "errors": b.Errors, "summary": b.RuleSummary, "anomalies": b.Anomalies,
			})
		}
	}
	system := "당신은 AgentLog 작업 일지를 분석하는 비서입니다. 제공된 JSON 근거만 사용하고 한국어로 답하세요. 근거에 없는 원인은 추측하지 말고 부족하다고 말하세요. 토큰이 0이면 미집계로 설명하고 실패로 단정하지 마세요."
	user := fmt.Sprintf("질문: %s\n이상 코드: %s\n근거:\n%s", q, req.AnomalyCode, mustJSON(evidence))
	res, err := sv.sum.Ask(ctx, st.LLM, system, user)
	if err != nil {
		return res, err
	}
	res.Blocks = len(evidence)
	_ = sv.repo.AddLLMUsage(ctx, "ask", res.Model, res.PromptTokens, res.CompletionTokens, sv.now().Unix())
	return res, nil
}

func hasAnomalyCode(b protocol.WorkBlock, code string) bool {
	for _, a := range b.Anomalies {
		if a.Code == code {
			return true
		}
	}
	return false
}

// rangeFromRequest resolves date | from/to (YYYY-MM-DD, to inclusive) into
// [start, end). There is no maximum range; from=all starts at allFrom().
func rangeFromRequest(date, from, to string, loc *time.Location, now time.Time, allFrom func() (int64, error)) (time.Time, time.Time, error) {
	date = strings.TrimSpace(date)
	if date != "" {
		day, err := time.ParseInLocation("2006-01-02", date, loc)
		if err != nil {
			return time.Time{}, time.Time{}, errBadRequest("date must be YYYY-MM-DD")
		}
		return day, day.AddDate(0, 0, 1), nil
	}
	var start, end time.Time
	var err error
	if strings.TrimSpace(from) == "" {
		n := now.In(loc)
		start = time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, loc)
	} else if isAllToken(from) {
		f, ferr := allFrom()
		if ferr != nil {
			return time.Time{}, time.Time{}, ferr
		}
		start = time.Unix(f, 0).In(loc)
		if strings.TrimSpace(to) == "" { // from=all alone means "through today"
			to = localMidnight(now, loc).Format("2006-01-02")
		}
	} else if start, err = time.ParseInLocation("2006-01-02", strings.TrimSpace(from), loc); err != nil {
		return time.Time{}, time.Time{}, errBadRequest("from must be YYYY-MM-DD")
	}
	if strings.TrimSpace(to) == "" {
		end = start.AddDate(0, 0, 1)
	} else if end, err = time.ParseInLocation("2006-01-02", strings.TrimSpace(to), loc); err != nil {
		return time.Time{}, time.Time{}, errBadRequest("to must be YYYY-MM-DD")
	} else {
		end = end.AddDate(0, 0, 1)
	}
	if !start.Before(end) {
		return time.Time{}, time.Time{}, errBadRequest("from must be before to")
	}
	return start, end, nil
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "[]"
	}
	return string(b)
}
