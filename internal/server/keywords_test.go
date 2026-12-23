package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Cybecho/agentlog/internal/keywords"
	"github.com/Cybecho/agentlog/internal/store"
	"github.com/Cybecho/agentlog/internal/summarizer"
	"github.com/Cybecho/agentlog/pkg/protocol"
)

type keywordsBody struct {
	FromTS       int64  `json:"from_ts"`
	ToTS         int64  `json:"to_ts"`
	Timezone     string `json:"timezone"`
	AllTime      bool   `json:"all_time"`
	Requests     int    `json:"requests"`
	TaskRequests int    `json:"task_requests"`
	Excluded     struct {
		Child, Automated int
		NoText           int `json:"no_text"`
	} `json:"excluded"`
	Words []struct {
		Key      string `json:"key"`
		Count    int    `json:"count"`
		Examples []struct {
			CollectorID string `json:"collector_id"`
			Text        string `json:"text"`
		} `json:"examples"`
	} `json:"words"`
	Tasks []struct {
		Key   string `json:"key"`
		Count int    `json:"count"`
	} `json:"tasks"`
}

func (k keywordsBody) count(key string) int {
	for _, w := range k.Words {
		if w.Key == key {
			return w.Count
		}
	}
	return 0
}

func TestKeywordsAPI(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthNone}, nil)

	raw := e.mustCode(e.do("GET", "/api/v1/keywords?days=30", nil, nil), 200)
	if !strings.Contains(string(raw.body), `"words":[]`) || !strings.Contains(string(raw.body), `"tasks":[]`) {
		t.Fatalf("empty body: %s", raw.body)
	}
	for _, bad := range []string{"days=0", "days=abc", "days=36501", "from=2026-12-10&to=2026-12-01"} {
		e.mustCode(e.do("GET", "/api/v1/keywords?"+bad, nil, nil), 400)
	}

	now := e.now.Load()
	old := now - 40*86400
	ingest := func(host string, sessions []protocol.SessionMeta, evTS int64) string {
		pr := e.pair(host)
		e.mustCode(e.do("POST", "/api/v1/collectors/"+pr.CollectorID+"/approve", protocol.PairApproveRequest{Name: host, Color: "#ffffff"}, nil), 200)
		ev := []protocol.UsageEvent{{Agent: sessions[0].Agent, ThreadID: sessions[0].ThreadID, SourceEventID: host, EventTS: evTS, Tokens: protocol.TokenUsage{Input: 1}}}
		e.mustCode(e.do("POST", "/api/v1/ingest", protocol.IngestRequest{Sessions: sessions, Events: ev}, bearer(pr.Token)), 200)
		return pr.CollectorID
	}
	sess := func(agent, thread, parent, text string, ts int64) protocol.SessionMeta {
		return protocol.SessionMeta{Agent: agent, ThreadID: thread, ParentRef: parent, SourceSeq: 1, StartedAt: ts, LastActivityAt: ts,
			Evidence: protocol.SessionEvidence{FirstRequest: text}}
	}
	c1 := ingest("one", []protocol.SessionMeta{
		sess("codex", "old", "", "도커 설치해줘", old),
		sess("codex", "a", "", "블로그 글 작성해줘", now-3600),
		sess("codex", "kid", "a", "블로그 하위 작업", now-3500),
		sess("codex", "bot", "", "<openbot_context>블로그</openbot_context>", now-3400),
	}, old)
	c2 := ingest("two", []protocol.SessionMeta{
		sess("claude", "b", "", "블로그 서버 점검", now-1800),
	}, now-1800)

	var k keywordsBody
	e.mustCode(e.do("GET", "/api/v1/keywords?days=30", nil, nil), 200).decode(t, &k)
	if k.AllTime || k.Timezone == "" || k.Requests != 2 || k.TaskRequests != 2 || k.count("블로그") != 2 || k.count("도커") != 0 {
		t.Fatalf("days=30: %+v", k)
	}
	if k.Excluded.Child != 1 || k.Excluded.Automated != 1 || k.Excluded.NoText != 0 {
		t.Fatalf("excluded: %+v", k.Excluded)
	}
	sum := 0
	for _, tk := range k.Tasks {
		sum += tk.Count
	}
	if sum != k.TaskRequests {
		t.Fatalf("task sum %d != %d", sum, k.TaskRequests)
	}

	var a keywordsBody
	e.mustCode(e.do("GET", "/api/v1/keywords?days=all", nil, nil), 200).decode(t, &a)
	if !a.AllTime || a.count("도커") != 1 || a.count("설치") != 1 || a.FromTS > old || a.Requests != 3 {
		t.Fatalf("days=all: %+v", a)
	}

	var byCollector, byAgent, none keywordsBody
	e.mustCode(e.do("GET", "/api/v1/keywords?days=30&collector="+c2, nil, nil), 200).decode(t, &byCollector)
	if byCollector.Requests != 1 || byCollector.count("서버") != 1 || byCollector.Words[0].Examples[0].CollectorID != c2 {
		t.Fatalf("collector: %+v", byCollector)
	}
	e.mustCode(e.do("GET", "/api/v1/keywords?days=30&agent=codex&collector="+c1, nil, nil), 200).decode(t, &byAgent)
	if byAgent.Requests != 1 || byAgent.count("서버") != 0 || byAgent.count("블로그") != 1 {
		t.Fatalf("agent: %+v", byAgent)
	}
	e.mustCode(e.do("GET", "/api/v1/keywords?days=30&agent=nobody", nil, nil), 200).decode(t, &none)
	if none.Requests != 0 || len(none.Words) != 0 {
		t.Fatalf("no match: %+v", none)
	}

	// Range boundary: [from, to) on StartedAt.
	var edge keywordsBody
	path := "/api/v1/keywords?from=" + itoa(now-1800) + "&to=" + itoa(now-1799)
	e.mustCode(e.do("GET", path, nil, nil), 200).decode(t, &edge)
	if edge.Requests != 1 || edge.count("점검") != 1 {
		t.Fatalf("edge include: %+v", edge)
	}
	path = "/api/v1/keywords?from=" + itoa(now-1801) + "&to=" + itoa(now-1800)
	e.mustCode(e.do("GET", path, nil, nil), 200).decode(t, &edge)
	if edge.Requests != 0 {
		t.Fatalf("edge exclude: %+v", edge)
	}

	protected := New(Config{AuthMode: AuthPassword, AdminPassword: "secret"}, e.repo, nil, nil, nil)
	r, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/keywords?days=30", nil)
	w := httptest.NewRecorder()
	protected.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status %d", w.Code)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestKeywordStoryAndRegroup(t *testing.T) {
	var calls atomic.Int32
	var sent atomic.Value
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		b, _ := io.ReadAll(r.Body)
		sent.Store(string(b))
		_ = json.NewEncoder(w).Encode(map[string]any{"model": "m", "choices": []any{map[string]any{"message": map[string]any{
			"content": `{"title":"밤의 정원사","line":"한 줄","story":"이야기","next":"다음"}`}}}})
	}))
	defer llm.Close()
	e := newEnv(t, Config{AuthMode: AuthNone}, nil)
	status := func(q string) string {
		var out struct{ Status, Title string }
		if err := json.Unmarshal(e.mustCode(e.do("GET", "/api/v1/keywords/story?"+q, nil, nil), 200).body, &out); err != nil {
			t.Fatal(err)
		}
		return out.Status + out.Title
	}
	if got := status("days=30"); got != "off" {
		t.Fatalf("llm off: %q", got)
	}
	e.mustCode(e.do("POST", "/api/v1/keywords/regroup", nil, nil), 409)

	ctx := context.Background()
	st, err := e.repo.GetSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	st.LLM = protocol.LLMConfig{Enabled: true, BaseURL: llm.URL, Model: "m", Schedule: "manual"}
	if err := e.repo.SaveSettings(ctx, st); err != nil {
		t.Fatal(err)
	}
	if got := status("days=30"); got != "few" {
		t.Fatalf("no requests: %q", got)
	}
	pr := e.pair("host")
	e.mustCode(e.do("POST", "/api/v1/collectors/"+pr.CollectorID+"/approve", protocol.PairApproveRequest{Name: "host", Color: "#ffffff"}, nil), 200)
	now := e.now.Load()
	var ss []protocol.SessionMeta
	for i := range 12 {
		ss = append(ss, protocol.SessionMeta{Agent: "codex", ThreadID: strconv.Itoa(i), SourceSeq: 1, StartedAt: now - int64(i+1)*3600, LastActivityAt: now,
			Evidence: protocol.SessionEvidence{FirstRequest: "비밀문장 텃밭 기록 " + strings.Repeat("가", i+1)}})
	}
	ev := []protocol.UsageEvent{{Agent: "codex", ThreadID: "0", SourceEventID: "e", EventTS: now - 60, Tokens: protocol.TokenUsage{Input: 1}}}
	e.mustCode(e.do("POST", "/api/v1/ingest", protocol.IngestRequest{Sessions: ss, Events: ev}, bearer(pr.Token)), 200)
	if got := status("days=30"); got != "preparing" {
		t.Fatalf("unlabelled: %q", got)
	}
	var labels []store.RequestLabel
	for _, c := range keywords.Candidates(summarizer.KeywordRequests(ss)) {
		labels = append(labels, store.RequestLabel{Key: c.Key, Area: "life", Kind: "write", Mood: "calm", Label: "텃밭 일지"})
	}
	if err := e.repo.UpsertRequestLabels(ctx, labels); err != nil {
		t.Fatal(err)
	}
	if err := e.repo.SaveTopics(ctx, []store.TopicGroup{{Area: "life", Topic: "텃밭", Detail: "텃밭 가꾸기"}}, []store.TopicMember{{Area: "life", Label: "텃밭 일지", Topic: "텃밭"}}); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 {
		t.Fatal("model called before the period was ready")
	}
	for range 2 { // the second answer comes from the cache
		if got := status("days=30"); got != "ready밤의 정원사" {
			t.Fatalf("story: %q", got)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("calls=%d", calls.Load())
	}
	if body := sent.Load().(string); strings.Contains(body, "비밀문장") || !strings.Contains(body, "텃밭") || !strings.Contains(body, "30일") {
		t.Fatalf("story must be built from topic names, not request text: %s", body)
	}
	status("days=30&fresh=1")
	if calls.Load() != 2 {
		t.Fatalf("fresh: calls=%d", calls.Load())
	}
	var res struct {
		LLM      bool
		Labelled int
		Topics   []struct {
			Label, Detail string
			Count         int
		}
	}
	if err := json.Unmarshal(e.mustCode(e.do("GET", "/api/v1/keywords?days=29", nil, nil), 200).body, &res); err != nil {
		t.Fatal(err)
	}
	if !res.LLM || res.Labelled != 12 || len(res.Topics) != 1 || res.Topics[0].Label != "텃밭" || res.Topics[0].Count != 12 {
		t.Fatalf("topics=%+v", res)
	}
	e.mustCode(e.do("POST", "/api/v1/keywords/regroup", nil, nil), 202)
	if g, m, _ := e.repo.ListTopics(ctx); len(g)+len(m) != 0 {
		t.Fatalf("regroup kept %d topics, %d members", len(g), len(m))
	}
}
