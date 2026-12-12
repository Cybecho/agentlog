package blocks

import (
	"strings"
	"testing"
	"time"

	"github.com/Cybecho/agentlog/pkg/protocol"
)

func TestProjectLabelsAndPlaceholders(t *testing.T) {
	bots := []string{"Grok Bot", "빌더 봇", "SOS House", "재무 봇", "커리어 봇", "콘텐츠 발행 봇", "시스템선생"}
	for _, name := range bots {
		if got := ResolveProject(name, nil); got != name {
			t.Fatalf("ResolveProject(%q) = %q", name, got)
		}
		id := "grokbot/" + name
		if got := ResolveProject(id, []string{"/tmp/cache/state/x.go"}); got != id {
			t.Fatalf("identity %q became %q", id, got)
		}
		if _, ok := IdentityProject(id); !ok {
			t.Fatalf("IdentityProject rejected %q", id)
		}
	}
	// A noisy leaf after the namespace is still the bot's name, not a path bucket.
	if got := ResolveProject("grokbot/tmp", []string{"/tmp/cache/d/x"}); got != "grokbot/tmp" {
		t.Fatalf("stripped identity %q", got)
	}
	if got := ResolveProject("grokbot/d", nil); got != "grokbot/d" {
		t.Fatalf("stripped single-letter bot %q", got)
	}
	for _, junk := range []string{"d", "e", "g", "~", "tmp", "cache", "state", "p"} {
		if KeepProjectLabel(junk) {
			t.Fatalf("kept noisy project %q", junk)
		}
	}
	if got := ResolveProject("d", []string{"~/SBU/AgentLog/internal/web/app.js"}); got != "AgentLog" {
		t.Fatalf("inferred %q", got)
	}
	if got := ResolveProject("cache", nil); got != "" {
		t.Fatalf("cache bucket %q", got)
	}
	if got := CleanFilePath(`${w}/THIRD_PARTY_NOTICES.md`); got != "/THIRD_PARTY_NOTICES.md" {
		t.Fatalf("placeholder path %q", got)
	}
	if got := CleanFilePath("\"~/repo/a.go"); got != "~/repo/a.go" {
		t.Fatalf("quoted home %q", got)
	}
	title := "너는 AgentLog v0.2.0 비서다\n[작업 규칙 - 엄수]\n항상 한국어로 답하라"
	if got := CleanTitle(title, []string{"인프라 타임라인을 추가한다"}); got != "인프라 타임라인을 추가한다" {
		t.Fatalf("title %q", got)
	}
	if got := CleanTitle("짧은 제목", nil); got != "짧은 제목" {
		t.Fatalf("kept %q", got)
	}
}

func TestOutcomeInference(t *testing.T) {
	if s, src := InferOutcome("failed", 0, 10, false); s != protocol.OutcomeFailed || src != "explicit" {
		t.Fatalf("explicit %s %s", s, src)
	}
	if s, _ := InferOutcome("", 4, 0, false); s != protocol.OutcomeFailed {
		t.Fatalf("errors without tools: %s", s)
	}
	if s, _ := InferOutcome("", 1, 10, false); s != protocol.OutcomeIncomplete {
		t.Fatalf("minor errors: %s", s)
	}
	if s, _ := InferOutcome("", 0, 0, true); s != protocol.OutcomeIncomplete {
		t.Fatalf("open: %s", s)
	}
	if s, src := InferOutcome("", 0, 0, false); s != protocol.OutcomeCompleted || src != "inferred" {
		t.Fatalf("quiet zero-token %s %s", s, src)
	}
}

func TestAnomalyGroupsAndZeroTokenBaseline(t *testing.T) {
	start := time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC).Unix()
	var blocks []protocol.WorkBlock
	for i := 0; i < 3; i++ {
		ts := start + int64(i)*20*60
		blocks = append(blocks, protocol.WorkBlock{
			BlockID: "b" + string(rune('0'+i)), CollectorID: "c", Agent: "antigravity", Project: "poll",
			StartTS: ts, EndTS: ts + 30, Errors: 6,
			Anomalies: []protocol.AnomalyFlag{{Code: "high_errors", Label: "오류 다발", Details: "오류 6건", State: "open"}},
		})
	}
	blocks = append(blocks, protocol.WorkBlock{
		BlockID: "z", Agent: "grokbot", Project: "빌더 봇", StartTS: start, EndTS: start,
		Tokens: protocol.TokenUsage{},
	})
	groups := GroupAnomalies(blocks)
	if len(groups) != 1 || groups[0].Count != 3 || groups[0].Agent != "antigravity" {
		t.Fatalf("groups %+v", groups)
	}
	if groups[0].EndTS-groups[0].StartTS < 40*60 {
		t.Fatalf("span %+v", groups[0])
	}
	// A zero-token block must not become the baseline or a spike.
	metered := []protocol.WorkBlock{
		{Tokens: protocol.TokenUsage{Input: 10_000}},
		{Tokens: protocol.TokenUsage{Input: 10_000}},
		{Tokens: protocol.TokenUsage{}},
		{Tokens: protocol.TokenUsage{Input: 200_000}},
	}
	DetectAnomalies(metered, time.UTC)
	if len(metered[2].Anomalies) != 0 {
		t.Fatalf("zero-token anomalies %+v", metered[2].Anomalies)
	}
	spiked := false
	for _, a := range metered[3].Anomalies {
		if a.Code == AnomalyTokenSpike {
			spiked = true
		}
	}
	if !spiked {
		t.Fatal("expected a spike against the metered baseline")
	}
	if strings.Contains(RuleSummary(protocol.WorkBlock{Agent: "grokbot", Project: "빌더 봇", StartTS: start, EndTS: start}, time.UTC), "토큰 0") {
		t.Fatal("zero tokens rendered as 0")
	}
}
