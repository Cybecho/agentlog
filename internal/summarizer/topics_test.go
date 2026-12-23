package summarizer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Cybecho/agentlog/internal/keywords"
	"github.com/Cybecho/agentlog/internal/store"
	"github.com/Cybecho/agentlog/pkg/protocol"
)

// fakeModel answers the three topic prompts. It drops the last item of the
// first labelling call, answers one call with 429 and gives one bad area.
type fakeModel struct {
	mu                       sync.Mutex
	label, name, assign, all int
	inputs                   []string
	broken                   bool
}

func (f *fakeModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.all++
	if f.all == 2 {
		http.Error(w, "slow down", http.StatusTooManyRequests)
		return
	}
	var req chatRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	system, user := req.Messages[0].Content, req.Messages[1].Content
	f.inputs = append(f.inputs, user)
	var answer any
	switch {
	case f.broken:
		answer = "no"
	case strings.Contains(system, "mood:"):
		f.label++
		var in []labelInput
		_ = json.Unmarshal([]byte(user), &in)
		items := []map[string]any{}
		for i, it := range in {
			if f.label == 1 && i == len(in)-1 {
				continue
			}
			area, subject := "homelab", "서버 "+it.Text+it.Title
			if strings.Contains(it.Text, "7") {
				area = "nonsense"
			}
			items = append(items, map[string]any{"i": it.I, "label": subject, "area": area, "kind": "fix", "mood": "calm"})
		}
		answer = map[string]any{"items": items}
	case strings.Contains(system, "주제 지도를"):
		f.name++
		answer = map[string]any{"topics": []any{map[string]string{"name": "홈서버", "detail": "집 서버"}, map[string]string{"name": "기타 작업", "detail": ""}, map[string]string{"name": "홈 서버", "detail": "같은 이름"}}}
	default:
		f.assign++
		var in []struct {
			I    int
			Name string
		}
		_ = json.Unmarshal([]byte(user), &in)
		items := []map[string]any{}
		for _, it := range in {
			items = append(items, map[string]any{"i": it.I, "t": 1})
		}
		answer = map[string]any{"items": items}
	}
	b, _ := json.Marshal(answer)
	_ = json.NewEncoder(w).Encode(map[string]any{"model": "m", "choices": []any{map[string]any{"message": map[string]any{"content": string(b)}}}})
}

func topicSetup(t *testing.T, snippets bool) (*store.SQLiteStore, *Summarizer, *fakeModel) {
	t.Helper()
	f := &fakeModel{}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	repo, eng := setup(t)
	enable(t, repo, srv.URL, "")
	ctx := context.Background()
	st, _ := repo.GetSettings(ctx)
	st.LLM.IncludeSnippets = snippets
	if err := repo.SaveSettings(ctx, st); err != nil {
		t.Fatal(err)
	}
	var ss []protocol.SessionMeta
	for i := range 10 {
		title := ""
		if i < 4 {
			title = fmt.Sprintf("제목%c", 'a'+i)
		}
		ss = append(ss, protocol.SessionMeta{Agent: "codex", ThreadID: fmt.Sprint(i), SourceSeq: 1, StartedAt: int64(1000 + i), LastActivityAt: 2000, Title: title,
			Evidence: protocol.SessionEvidence{FirstRequest: fmt.Sprintf("점검 요청 %d번", i)}})
	}
	if _, err := repo.Ingest(ctx, "c1", nil, ss, nil, 1<<40); err != nil {
		t.Fatal(err)
	}
	return repo, New(repo, eng, WithTopicPacing(0, 0)), f
}

func TestTopicPass(t *testing.T) {
	repo, s, f := topicSetup(t, true)
	ctx := context.Background()
	if err := s.TopicPass(ctx); err != nil {
		t.Fatal(err)
	}
	labels, _ := repo.ListRequestLabels(ctx)
	other := 0
	for _, l := range labels {
		if l.Area == "other" {
			other++
		} else if l.Kind != "fix" || l.Mood != "calm" || l.Label == "" {
			t.Fatalf("label=%+v", l)
		}
	}
	// The dropped item is asked again; the one with an unknown area gives up.
	if len(labels) != 10 || other != 1 {
		t.Fatalf("labels=%d other=%d", len(labels), other)
	}
	groups, members, _ := repo.ListTopics(ctx)
	if len(groups) != 1 || groups[0].Topic != "홈서버" || len(members) != 9 || members[0].Topic != "홈서버" {
		t.Fatalf("groups=%+v members=%d", groups, len(members))
	}
	if v, working := s.TopicsVersion(); v == 0 || working {
		t.Fatalf("version=%d working=%v", v, working)
	}
	calls := f.all
	if err := s.TopicPass(ctx); err != nil || f.all != calls {
		t.Fatalf("idle pass made %d calls, err=%v", f.all-calls, err)
	}
	// Regrouping keeps the labels and only asks for names and members again.
	label := f.label
	if err := s.RegroupTopics(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.TopicPass(ctx); err != nil || f.label != label || f.name != 2 {
		t.Fatalf("label=%d name=%d err=%v", f.label-label, f.name, err)
	}
}

// Names used by another area are kept only when nothing else is left.
func TestNameTopicsAcrossAreas(t *testing.T) {
	repo, s, _ := topicSetup(t, true)
	ctx := context.Background()
	st, _ := repo.GetSettings(ctx)
	if err := repo.SaveTopics(ctx, []store.TopicGroup{{Area: "data", Topic: "홈·서버"}}, nil); err != nil {
		t.Fatal(err)
	}
	area := keywords.Area{Key: "homelab", Label: "홈랩"}
	got, err := s.nameTopics(ctx, st.LLM, area, map[string]int{"a": 1}, []string{"a"}, nil, 2)
	if err != nil || len(got) == 0 {
		t.Fatalf("empty area: %+v %v", got, err)
	}
	got, err = s.nameTopics(ctx, st.LLM, area, map[string]int{"a": 1}, []string{"a"}, []store.TopicGroup{{Area: "homelab", Topic: "네트워크"}}, 2)
	if err != nil || len(got) != 0 {
		t.Fatalf("repeated name added: %+v %v", got, err)
	}
}

func TestTopicPassSnippetsOff(t *testing.T) {
	repo, s, f := topicSetup(t, false)
	if err := s.TopicPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if labels, _ := repo.ListRequestLabels(context.Background()); len(labels) != 4 {
		t.Fatalf("only titled requests may be labelled, got %d", len(labels))
	}
	if all := strings.Join(f.inputs, "\n"); strings.Contains(all, "점검 요청") {
		t.Fatalf("request text sent although snippets are off: %s", all)
	}
}

func TestTopicPassFailures(t *testing.T) {
	repo, s, f := topicSetup(t, true)
	ctx := context.Background()
	f.broken = true
	if err := s.TopicPass(ctx); err == nil {
		t.Fatal("broken answers must fail the pass")
	}
	if labels, _ := repo.ListRequestLabels(ctx); len(labels) != 0 {
		t.Fatalf("failed calls stored %d labels", len(labels))
	}
	st, _ := repo.GetSettings(ctx)
	st.LLM.Enabled = false
	_ = repo.SaveSettings(ctx, st)
	calls := f.all
	if err := s.TopicPass(ctx); !errors.Is(err, ErrDisabled) || f.all != calls {
		t.Fatalf("disabled: err=%v calls=%d", err, f.all-calls)
	}
	if err := s.RegroupTopics(ctx); !errors.Is(err, ErrDisabled) {
		t.Fatalf("regroup while disabled: %v", err)
	}
}
