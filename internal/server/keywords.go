package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Cybecho/agentlog/internal/keywords"
	"github.com/Cybecho/agentlog/internal/store"
	"github.com/Cybecho/agentlog/internal/summarizer"
	"github.com/Cybecho/agentlog/pkg/protocol"
)

// keywordsResult is the /keywords payload.
type keywordsResult struct {
	FromTS   int64  `json:"from_ts"`
	ToTS     int64  `json:"to_ts"`
	Timezone string `json:"timezone"`
	AllTime  bool   `json:"all_time"`
	LLM      bool   `json:"llm"`     // topic analysis is switched on
	Working  bool   `json:"working"` // the topic worker is running right now
	keywords.Result
}

func (s *Server) handleKeywords(w http.ResponseWriter, r *http.Request) {
	b, err := s.svc.keywordsJSON(r.Context(), paramsFrom(r), r.URL.Query().Get("days"))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSONBody(w, r, http.StatusOK, b)
}

func (s *Server) handleKeywordStory(w http.ResponseWriter, r *http.Request) {
	b, err := s.svc.keywordStory(r.Context(), paramsFrom(r), r.URL.Query().Get("days"), r.URL.Query().Get("fresh") == "1")
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (s *Server) handleKeywordRegroup(w http.ResponseWriter, r *http.Request) {
	if s.svc.sum == nil {
		s.writeError(w, r, errLLMDisabled)
		return
	}
	if err := s.svc.sum.RegroupTopics(r.Context()); err != nil {
		if errors.Is(err, summarizer.ErrDisabled) {
			err = errLLMDisabled
		}
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}

// keywordQuery is a resolved /keywords request.
type keywordQuery struct {
	st               protocol.ServerSettings
	loc              *time.Location
	from, to         int64
	all              bool
	collector, agent string
}

func (sv *service) keywordQuery(ctx context.Context, p blocksParams, days string) (keywordQuery, error) {
	st, loc, err := sv.settings(ctx)
	if err != nil {
		return keywordQuery{}, err
	}
	from, to, all, err := sv.metricsRange(ctx, p, days, loc)
	if err != nil {
		return keywordQuery{}, err
	}
	return keywordQuery{st, loc, from, to, all, strings.TrimSpace(p.Collector), strings.TrimSpace(p.Agent)}, nil
}

func (sv *service) computeKeywords(ctx context.Context, q keywordQuery) (keywords.Result, error) {
	// Every session is loaded: automated-repeat detection and the particle
	// corpus must not depend on the selected range or filter.
	ss, err := sv.repo.ListSessions(ctx, store.SessionFilter{})
	if err != nil {
		return keywords.Result{}, err
	}
	stored, err := sv.repo.ListRequestLabels(ctx)
	if err != nil {
		return keywords.Result{}, err
	}
	groups, members, err := sv.repo.ListTopics(ctx)
	if err != nil {
		return keywords.Result{}, err
	}
	details := make(map[string]string, len(groups))
	for _, g := range groups {
		details[keywords.AreaTopicKey(g.Area, g.Topic)] = g.Detail
	}
	topicOf := make(map[store.TopicMember]string, len(members))
	for _, m := range members {
		topicOf[store.TopicMember{Area: m.Area, Label: m.Label}] = m.Topic
	}
	labels := make(map[string]keywords.Label, len(stored))
	for _, l := range stored {
		labels[l.Key] = keywords.Label{Area: l.Area, Kind: l.Kind, Mood: l.Mood, Topic: topicOf[store.TopicMember{Area: l.Area, Label: l.Label}]}
	}
	return keywords.Analyze(summarizer.KeywordRequests(ss), keywords.Options{
		FromTS: q.from, ToTS: q.to, CollectorID: q.collector, Agent: q.agent, Location: q.loc, Labels: labels, Topics: details,
	}), nil
}

// keywordsJSON resolves the range like /metrics and caches the response
// under the resolved range, filters and topic version. Ranges anchored to
// "now" (explicit from without to) bypass the cache.
func (sv *service) keywordsJSON(ctx context.Context, p blocksParams, days string) (*jsonBody, error) {
	q, err := sv.keywordQuery(ctx, p, days)
	if err != nil {
		return nil, err
	}
	var version int64
	var working bool
	if sv.sum != nil {
		version, working = sv.sum.TopicsVersion()
	}
	llm := sv.sum != nil && summarizer.IsEnabled(q.st.LLM)
	compute := func() (any, error) {
		res, err := sv.computeKeywords(ctx, q)
		if err != nil {
			return nil, err
		}
		return newJSONBody(keywordsResult{FromTS: q.from, ToTS: q.to, Timezone: q.st.Timezone, AllTime: q.all, LLM: llm, Working: working, Result: res})
	}
	explicit := strings.TrimSpace(p.From) != "" || strings.TrimSpace(p.To) != ""
	if explicit && strings.TrimSpace(p.To) == "" {
		v, err := compute()
		if err != nil {
			return nil, err
		}
		return v.(*jsonBody), nil
	}
	key := fmt.Sprintf("keywords2|%q|%d|%d|%t|%q|%q|%d|%t|%t", q.st.Timezone, q.from, q.to, q.all, q.collector, q.agent, version, working, llm)
	v, err := sv.cached(key, cacheTTLRead, compute)
	if err != nil {
		return nil, err
	}
	return v.(*jsonBody), nil
}

// storyResult is the /keywords/story payload; Status says why there is none.
type storyResult struct {
	Status string `json:"status"` // ready | off | few | preparing
	*summarizer.Story
	CreatedAt int64 `json:"created_at,omitempty"`
}

const minStoryRequests = 10

// keywordStory returns the period's LLM portrait, writing it at most once a
// day per range and filter unless fresh is set. Only aggregated names and
// shares are sent, never request text.
func (sv *service) keywordStory(ctx context.Context, p blocksParams, days string, fresh bool) (storyResult, error) {
	q, err := sv.keywordQuery(ctx, p, days)
	if err != nil {
		return storyResult{}, err
	}
	if sv.sum == nil || !summarizer.IsEnabled(q.st.LLM) {
		return storyResult{Status: "off"}, nil
	}
	day := sv.now().In(q.loc).Format("2006-01-02")
	key := fmt.Sprintf("story2|%s|%s|%s|%s|%s|%s|%s", day, strings.TrimSpace(days), p.From, p.To, q.collector, q.agent, q.st.Timezone)
	if !fresh {
		if body, err := sv.repo.GetInsightStory(ctx, key); err == nil {
			var out storyResult
			if json.Unmarshal([]byte(body), &out) == nil && out.Story != nil {
				return out, nil
			}
		} else if !errors.Is(err, store.ErrNotFound) {
			return storyResult{}, err
		}
	}
	res, err := sv.computeKeywords(ctx, q)
	if err != nil {
		return storyResult{}, err
	}
	if res.TaskRequests < minStoryRequests {
		return storyResult{Status: "few"}, nil
	}
	// A story written while topics are being built would stay cached all day.
	if _, working := sv.sum.TopicsVersion(); working || res.Labelled*10 < res.TaskRequests*9 || !hasTopics(res) {
		return storyResult{Status: "preparing"}, nil
	}
	story, err := sv.sum.WriteStory(ctx, q.st.LLM, storyStats(q, res))
	if err != nil {
		return storyResult{}, err
	}
	out := storyResult{Status: "ready", Story: &story, CreatedAt: sv.now().Unix()}
	if body, err := json.Marshal(out); err == nil {
		if err := sv.repo.SaveInsightStory(ctx, key, string(body), out.CreatedAt); err != nil {
			return storyResult{}, err
		}
	}
	return out, nil
}

func hasTopics(res keywords.Result) bool {
	for _, t := range res.Topics {
		if !t.Rest {
			return true
		}
	}
	return false
}

// storyPeriod tells the model how long the period is, so it does not guess.
func storyPeriod(q keywordQuery) string {
	const day = "2006년 1월 2일"
	days := (q.to - q.from + 86399) / 86400
	s := fmt.Sprintf("%s부터 %s까지, ", time.Unix(q.from, 0).In(q.loc).Format(day), time.Unix(q.to-1, 0).In(q.loc).Format(day))
	if days >= 60 {
		return s + fmt.Sprintf("약 %d개월", (days+15)/30)
	}
	return s + fmt.Sprintf("%d일", days)
}

func storyStats(q keywordQuery, res keywords.Result) map[string]any {
	names := map[string]string{}
	top := []map[string]any{}
	for _, t := range res.Topics {
		names[t.Key] = t.Label
		if !t.Rest && len(top) < 10 {
			top = append(top, map[string]any{"주제": t.Label, "분야": t.AreaLabel, "횟수": t.Count, "설명": t.Detail})
		}
	}
	pick := func(keys []string) []string {
		out := []string{}
		for _, k := range keys {
			out = append(out, names[k])
		}
		return out
	}
	share := func(cs []keywords.Count) map[string]int {
		out := map[string]int{}
		for _, c := range cs {
			out[c.Label] = c.Count
		}
		return out
	}
	parts := []struct {
		name     string
		from, to int
	}{{"새벽(0~6시)", 0, 6}, {"아침(6~12시)", 6, 12}, {"오후(12~18시)", 12, 18}, {"저녁·밤(18~24시)", 18, 24}}
	hours := map[string]int{}
	for _, p := range parts {
		for h := p.from; h < p.to; h++ {
			hours[p.name] += res.Hours[h]
		}
	}
	kinds := map[string]int{}
	for i, t := range res.Tasks {
		if i < 5 {
			kinds[t.Label] = t.Count
		}
	}
	return map[string]any{
		"기간":      storyPeriod(q),
		"많이 한 주제": top, "분야별 횟수": share(res.Areas), "작업 종류": kinds, "말투": share(res.Moods),
		"시간대별 요청": hours, "요즘 뜨는 주제": pick(res.Rising), "멈춰 있는 주제": pick(res.Paused),
	}
}
