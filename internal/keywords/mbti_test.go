package keywords

import (
	"fmt"
	"strings"
	"testing"
)

func mbtiAnalyze(rs []Request, labels map[string]Label, from, to int64) *Mbti {
	r := Analyze(rs, Options{FromTS: from, ToTS: to, Location: kst, Labels: labels})
	return r.Mbti
}

func axisByKey(m *Mbti, key string) MbtiAxis {
	for _, a := range m.Axes {
		if a.Key == key {
			return a
		}
	}
	return MbtiAxis{}
}

func TestMbtiTooFew(t *testing.T) {
	var rs []Request
	for i := 0; i < mbtiMinRequests-1; i++ {
		rs = append(rs, req(base+int64(i)*3600, fmt.Sprintf("%d번째 파일 확인", i)))
	}
	if m := mbtiAnalyze(rs, nil, base, base+day); m != nil {
		t.Fatalf("small sample should have no MBTI: %+v", m)
	}
}

func TestMbtiBroadAbstractFeelingOpen(t *testing.T) {
	from, to := base, base+14*day
	var rs []Request
	labels := map[string]Label{}
	kinds := []string{"explain", "research", "build", "write"}
	agents := []string{"a1", "a2", "a3", "a4"}
	for i := 0; i < 24; i++ {
		text := fmt.Sprintf("%d번째로 왜 이 개념과 원리가 중요할까, 구조와 가능성을 설명해줘. 사람과 취향, 마음도 함께 챙겨줘.", i)
		r := req(from+int64(i%2)*1200+int64(i*30), text)
		r.Agent = agents[i%len(agents)]
		r.Project = fmt.Sprintf("proj%d", i%6)
		rs = append(rs, r)
		labels[requestKey(text, "")] = Label{Kind: kinds[i%len(kinds)], Mood: "curious"}
	}
	m := mbtiAnalyze(rs, labels, from, to)
	if m == nil {
		t.Fatal("want MBTI, got nil")
	}
	if m.Code != "ENFP" {
		t.Fatalf("code=%s axes=%+v", m.Code, m.Axes)
	}
	if m.BasedOn != 24 || m.Name == "" || m.Line == "" || len(m.Axes) != 4 {
		t.Fatalf("mbti=%+v", m)
	}
	for _, a := range m.Axes {
		if a.LeftPct < 20 || a.LeftPct > 80 || a.LeftPct+a.RightPct != 100 || a.Winner == "" || a.Evidence == "" {
			t.Fatalf("bad axis: %+v", a)
		}
	}
	if !strings.HasPrefix(axisByKey(m, "EI").Evidence, "작업 종류 4가지") {
		t.Fatalf("EI evidence=%q", axisByKey(m, "EI").Evidence)
	}
}

func TestMbtiFocusedConcreteThinkingStructured(t *testing.T) {
	from, to := base, base+14*day
	var rs []Request
	labels := map[string]Label{}
	kinds := []string{"fix", "check", "install", "infra"}
	for i := 0; i < 14; i++ {
		text := fmt.Sprintf("%d번째 요청: 지금 파일 오류를 확인하고 설치해줘. 정확하고 빠르게 검증하고 정리해서 완료해줘.", i)
		r := req(from+int64(i)*day+3600, text)
		r.Agent = "codex"
		r.Project = "AgentLog"
		rs = append(rs, r)
		labels[requestKey(text, "")] = Label{Kind: kinds[i%len(kinds)], Mood: "calm"}
	}
	m := mbtiAnalyze(rs, labels, from, to)
	if m == nil {
		t.Fatal("want MBTI, got nil")
	}
	if m.Code != "ISTJ" {
		t.Fatalf("code=%s axes=%+v", m.Code, m.Axes)
	}
	if got := axisByKey(m, "EI").Evidence; !strings.Contains(got, "에이전트 1개") || !strings.Contains(got, "프로젝트 1곳") {
		t.Fatalf("EI evidence=%q", got)
	}
	if got := axisByKey(m, "JP").Evidence; !strings.Contains(got, "주 평균 7.0일 활동") {
		t.Fatalf("JP evidence=%q", got)
	}
}

func TestMbtiAxisRoundingAndClamp(t *testing.T) {
	cases := []struct {
		score       float64
		left, right int
		winner      string
	}{
		{0.5, 50, 50, "S"},
		{0.6, 56, 44, "S"},
		{0.4, 44, 56, "N"},
		{0.0, 20, 80, "N"},
		{1.0, 80, 20, "S"},
		{-1, 20, 80, "N"},
		{2, 80, 20, "S"},
	}
	for _, c := range cases {
		a := mbtiAxis("SN", "정보", "S", "N", c.score, "e", "")
		if a.LeftPct != c.left || a.RightPct != c.right || a.Winner != c.winner {
			t.Fatalf("score %v -> %+v", c.score, a)
		}
	}
}

func TestMbtiAllTypesDefined(t *testing.T) {
	letters := [][]string{{"E", "I"}, {"S", "N"}, {"T", "F"}, {"J", "P"}}
	n := 0
	for _, a := range letters[0] {
		for _, b := range letters[1] {
			for _, c := range letters[2] {
				for _, d := range letters[3] {
					code := a + b + c + d
					typ, ok := mbtiTypes[code]
					if !ok || typ.name == "" || typ.line == "" {
						t.Fatalf("missing type %s", code)
					}
					n++
				}
			}
		}
	}
	if n != 16 || len(mbtiTypes) != 16 {
		t.Fatalf("defined %d types", len(mbtiTypes))
	}
}

func TestCueHintPrefersKorean(t *testing.T) {
	got := cueHint(map[string]int{"complete": 9, "순서": 5, "점검": 4, "계획": 3, "again": 2})
	if got != "많이 나온 말: 순서, 점검, 계획" {
		t.Fatalf("korean hint = %q", got)
	}
	if got := cueHint(map[string]int{"complete": 9, "again": 4}); got != "많이 나온 말: complete, again" {
		t.Fatalf("latin fallback = %q", got)
	}
	if got := cueHint(nil); got != "" {
		t.Fatalf("empty hint = %q", got)
	}
}

func TestCueHit(t *testing.T) {
	cases := []struct {
		text, cue string
		want      bool
	}{
		{"로그를 확인해", "로그", true},
		{"블로그 글을 써줘", "로그", false},
		{"로그인 화면을 고쳐", "로그", false},
		{"포트는 8080이야", "포트", true},
		{"리포트를 만들어", "포트", false},
		{"포트폴리오를 정리해", "포트", false},
		{"빌드에 성공했어", "성공", true},
		{"합성공정 자료", "성공", false},
		{"이거 고쳐줘", "이거", true},
		{"내용이거든", "이거", false},
		{"홈서버를 점검해", "서버", true},
		{"한 번에 처리해", "한 번에", true},
		{"check the logs", "log", true},
		{"open the login page", "log", false},
		{"explained it", "explain", true},
		{"running tests", "test", true},
		{"see https://example.com/파일 now", "파일", false},
	}
	for _, c := range cases {
		lower := strings.ToLower(c.text)
		tokens := map[string]bool{}
		for _, w := range rawTokens(lower) {
			tokens[w] = true
		}
		if got := cueHit(lower, tokens, c.cue); got != c.want {
			t.Errorf("cueHit(%q, %q) = %v, want %v", c.text, c.cue, got, c.want)
		}
	}
}
