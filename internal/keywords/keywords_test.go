package keywords

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

var kst = time.FixedZone("KST", 9*3600)

const day = int64(86400)

var base = time.Date(2026, 12, 1, 10, 0, 0, 0, kst).Unix()

func req(ts int64, text string) Request {
	return Request{TS: ts, Agent: "codex", CollectorID: "c1", ThreadID: text + "|" + time.Unix(ts, 0).String(), FirstRequest: text}
}

func all(rs ...Request) Result {
	return Analyze(rs, Options{FromTS: 0, ToTS: 1 << 40, Location: kst})
}

func keys(r Result) []string {
	out := []string{}
	for _, w := range r.Words {
		out = append(out, w.Key)
	}
	return out
}

func word(r Result, key string) *Item {
	for i := range r.Words {
		if r.Words[i].Key == key {
			return &r.Words[i]
		}
	}
	return nil
}

func has(r Result, key string) bool { return word(r, key) != nil }

func tokensOf(corpusTexts []string, text string) []string {
	var rs []Request
	for i, t := range corpusTexts {
		rs = append(rs, req(base+int64(i), t))
	}
	corpus := buildCorpus(prepare(rs))
	out := []string{}
	for _, t := range tokenize(text, corpus) {
		out = append(out, t.key)
	}
	return out
}

func TestParticleAndVerbMerge(t *testing.T) {
	r := all(
		req(base, "도커 설치해줘"),
		req(base+day, "도커를 설치하려고 하는데"),
		req(base+2*day, "설치된 도커에서 오류"),
		req(base+3*day, "Codex에서 codex를 써보자"),
	)
	if w := word(r, "설치"); w == nil || w.Count != 3 || w.Requests != 3 {
		t.Fatalf("설치: %+v / %v", w, keys(r))
	}
	if w := word(r, "도커"); w == nil || w.Count != 3 {
		t.Fatalf("도커: %+v / %v", w, keys(r))
	}
	if w := word(r, "codex"); w == nil || w.Count != 2 || w.Label != "Codex" && w.Label != "codex" {
		t.Fatalf("codex: %+v", w)
	}
	for _, bad := range []string{"설치해줘", "설치하려고", "설치된", "에서", "하는데", "를"} {
		if has(r, bad) {
			t.Fatalf("unexpected %q in %v", bad, keys(r))
		}
	}
}

func TestLatinLabelMostCommon(t *testing.T) {
	r := all(req(base, "GitHub 정리"), req(base+1, "GitHub 확인"), req(base+2, "github 백업"))
	if w := word(r, "github"); w == nil || w.Label != "GitHub" || w.Count != 3 {
		t.Fatalf("github: %+v", w)
	}
}

func TestAmbiguousParticlesNeedCorpus(t *testing.T) {
	// Without a standalone form in the corpus nothing is cut.
	got := tokensOf(nil, "스포티파이 메모리 아이디어 네트워크도 회의 경로 시스템")
	want := []string{"스포티파이", "메모리", "아이디어", "네트워크도", "회의", "경로", "시스템"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	// With 네트워크 and 서버 seen on their own, the particles come off.
	got = tokensOf([]string{"네트워크 점검", "서버 재시작"}, "네트워크도 서버가 서버는 회의")
	want = []string{"네트워크", "서버", "서버", "회의"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestStopwordsPredicatesAndJunk(t *testing.T) {
	text := "이거 지금 좀 해줘 그리고 관련 내용 위해 the and you 있는데 안되는데 알려줘 " +
		"https://example.com/a/b 파일은 ~/work/notes.md 와 ./run.sh 그리고 main.go 확인 " +
		"메일 someone@example.org 주소 10.0.0.12:8080 [REDACTED] 12345 a 3f9c2b1e7d " +
		"123e4567-e89b-12d3-a456-426614174000 ```go\nfmt.Println(x)\n``` `inline_code` 블로그"
	got := tokensOf(nil, text)
	want := []string{"내용", "파일은", "확인", "메일", "주소", "블로그"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestWrappersAndUserRequest(t *testing.T) {
	cases := []struct {
		in, want string
		user     bool
	}{
		{"<openbot_context>abc</openbot_context> 블로그", "", false},
		{"<recommended_plugins>x</recommended_plugins>", "", false},
		{"<task-notification>done</task-notification>", "", false},
		{"<external_message>hi</external_message>", "", false},
		{`<pasted_content id="1">본문</pasted_content>`, "", false},
		{"<USER_REQUEST> 블로그 글 써줘 </USER_REQUEST> <ADDITIONAL_METADATA>t=1</ADDITIONAL_METADATA>", "블로그 글 써줘", true},
		{"<USER_REQUEST> 블로그 정리 부탁 </USER_REQ", "블로그 정리 부탁", true},
		{"<USER_REQUEST>잘린 요청 본문", "잘린 요청 본문", true},
		{"$plan 대시보드 개선", "대시보드 개선", true},
		{"$ultrawork /goal 키워드 집계", "키워드 집계", true},
		{"[$oma-backend](~/x/skills/oma-backend/SKILL.md) 서버 점검", "서버 점검", true},
		{"/home/user 폴더 정리", "/home/user 폴더 정리", true},
		{"Guardian review: 승인 여부", "", false},
		{"You are OMX agent", "", false},
		{"PRIVATE INSTRUCTION PROFILE v2", "", false},
		{"다음 JSON을 보고 판정해라", "", false},
	}
	for _, c := range cases {
		got, user := extractUserText(c.in)
		if got != c.want || user != c.user {
			t.Errorf("%q: got %q,%v want %q,%v", c.in, got, user, c.want, c.user)
		}
	}
}

func TestAutomatedExclusion(t *testing.T) {
	long := "매일 아침 저장소 상태를 확인하고 결과를 보고서로 정리해서 남겨라. 실패 항목은 따로 표시한다."
	rs := []Request{
		req(base, long+" 1"), req(base+day, long+" 2"), req(base+2*day, long+" 3"),
		req(base+3*day, "You are a careful reviewer. 코드 검토"),
		req(base+4*day, "너는 서버 담당이다. 작업 규칙을 따른다"),
		req(base+5*day, "블로그 확인"), req(base+6*day, "블로그 확인"), req(base+7*day, "블로그 확인"),
		{TS: base + 8*day, Agent: "codex", ThreadID: "g", Title: "Guardian review"},
		{TS: base + 9*day, Agent: "codex", ThreadID: "g2", FirstRequest: "블로그 정리", Title: "PRIVATE INSTRUCTION PROFILE"},
	}
	r := all(rs...)
	if r.Excluded.Automated != 7 || r.Requests != 3 {
		t.Fatalf("excluded %+v requests %d", r.Excluded, r.Requests)
	}
	if w := word(r, "블로그"); w == nil || w.Count != 3 {
		t.Fatalf("short repeats must stay: %+v", w)
	}
	// Judged on every session: a range holding only one repeat still drops it.
	one := Analyze(rs, Options{FromTS: base + 2*day, ToTS: base + 3*day, Location: kst})
	if one.Excluded.Automated != 1 || one.Requests != 0 || len(one.Words) != 0 {
		t.Fatalf("range-limited: %+v", one)
	}
}

func TestChildAndNoText(t *testing.T) {
	rs := []Request{
		{TS: base, Agent: "codex", ThreadID: "a", ParentRef: "root", FirstRequest: "하위 작업 블로그"},
		{TS: base + 1, Agent: "codex", ThreadID: "b"},
		{TS: base + 2, Agent: "codex", ThreadID: "c", Title: "서버 배포 점검"},
		{TS: base + 3, Agent: "codex", ThreadID: "d", Title: "Bot Chat"},
		{TS: base + 4, Agent: "codex", ThreadID: "e", Title: "Group: 팀방 · 알림"},
		{TS: base + 5, Agent: "codex", ThreadID: "f", Title: "OpenBot · OpenBot"},
		{TS: base + 6, Agent: "codex", ThreadID: "g", FirstRequest: "블로그 글 작성", Title: "Bot Chat"},
	}
	r := all(rs...)
	if r.Excluded != (Excluded{Child: 1, Automated: 0, NoText: 4}) || r.Requests != 1 || r.TaskRequests != 2 {
		t.Fatalf("%+v requests=%d tasks=%d", r.Excluded, r.Requests, r.TaskRequests)
	}
	if has(r, "하위") || has(r, "서버") {
		t.Fatalf("child or title words counted: %v", keys(r))
	}
	sum := 0
	got := map[string]int{}
	for _, tk := range r.Tasks {
		sum += tk.Count
		got[tk.Key] = tk.Count
	}
	if sum != r.TaskRequests || got["infra"] != 1 || got["write"] != 1 {
		t.Fatalf("tasks %+v", r.Tasks)
	}
}

func TestGapsAndTimes(t *testing.T) {
	r := all(req(base, "블로그"), req(base+100, "블로그 블로그"), req(base+100, "블로그"), req(base+400, "블로그"))
	w := word(r, "블로그")
	if w.Count != 5 || w.Requests != 4 || w.AvgGapSec != 200 || w.MaxGapSec != 300 || w.FirstTS != base || w.LastTS != base+400 || w.ActiveDays != 1 {
		t.Fatalf("%+v", w)
	}
	if !reflect.DeepEqual(w.Times, []int64{base, base + 100, base + 100, base + 400}) {
		t.Fatalf("times %v", w.Times)
	}
	if len(w.Examples) != 4 || w.Examples[0].TS != base+400 {
		t.Fatalf("examples %+v", w.Examples)
	}
	single := word(all(req(base, "블로그")), "블로그")
	if single.AvgGapSec != 0 || single.MaxGapSec != 0 || single.Requests != 1 {
		t.Fatalf("single %+v", single)
	}
}

func TestLimits(t *testing.T) {
	var rs []Request
	for i := 0; i < 250; i++ {
		rs = append(rs, req(base+int64(i)*60, "블로그 "+strconv.Itoa(i)+" "+strings.Repeat("가나다라마 ", 40)))
	}
	w := word(all(rs...), "블로그")
	if len(w.Times) != MaxTimes || w.Times[0] != base+50*60 || len(w.Examples) != MaxExamples {
		t.Fatalf("times=%d first=%d ex=%d", len(w.Times), w.Times[0], len(w.Examples))
	}
	if n := len([]rune(w.Examples[0].Text)); n > ExampleRunes {
		t.Fatalf("example runes %d", n)
	}
	var many []Request
	for i := 0; i < 120; i++ {
		many = append(many, req(base+int64(i), "단어"+string(rune('가'+i))+"표"))
	}
	if n := len(all(many...).Words); n != MaxWords {
		t.Fatalf("words %d", n)
	}
}

func TestDeterministicOrder(t *testing.T) {
	rs := []Request{req(base, "블로그 서버 도커"), req(base+1, "도커 서버"), req(base+2, "알파 베타")}
	first := all(rs...)
	if !reflect.DeepEqual(keys(first), []string{"도커", "서버", "베타", "블로그", "알파"}) {
		t.Fatalf("order %v", keys(first))
	}
	rev := []Request{rs[2], rs[1], rs[0]}
	for i := 0; i < 20; i++ {
		if !reflect.DeepEqual(all(rev...), first) {
			t.Fatal("non-deterministic result")
		}
	}
}

func TestRangeAndFilters(t *testing.T) {
	a := req(base, "블로그 작성")
	b := req(base+day, "서버 점검")
	b.CollectorID, b.Agent = "c2", "claude"
	c := req(base+2*day, "도커 설치")
	rs := []Request{a, b, c}
	r := Analyze(rs, Options{FromTS: base, ToTS: base + 2*day, Location: kst})
	if !reflect.DeepEqual(keys(r), []string{"블로그", "서버", "작성", "점검"}) {
		t.Fatalf("[from,to): %v", keys(r))
	}
	if r := Analyze(rs, Options{FromTS: 0, ToTS: 1 << 40, CollectorID: "c2"}); !reflect.DeepEqual(keys(r), []string{"서버", "점검"}) {
		t.Fatalf("collector: %v", keys(r))
	}
	if r := Analyze(rs, Options{FromTS: 0, ToTS: 1 << 40, Agent: "codex"}); r.Requests != 2 {
		t.Fatalf("agent: %+v", r)
	}
	empty := Analyze(nil, Options{FromTS: 0, ToTS: 1})
	if empty.Words == nil || empty.Tasks == nil {
		t.Fatal("nil slices")
	}
}

func TestClassify(t *testing.T) {
	cases := map[string]string{
		"클로드 설치해줘":     "install",
		"빌드 에러 고쳐줘":    "fix",
		"경쟁 서비스 조사해줘":  "research",
		"로그인 기능 구현":    "build",
		"블로그 글 작성해줘":   "write",
		"썸네일 이미지 만들어줘": "media",
		"백업 상태 확인해줘":   "check",
		"폴더 파일 정리":     "files",
		"도커 배포 방법":     "infra",
		"이게 뭐야?":       "explain",
		"안녕":           "etc",
	}
	for in, want := range cases {
		if got := classify(in, ""); got != want {
			t.Errorf("%q: %s want %s", in, got, want)
		}
	}
	if got := classify("", "블로그 초안"); got != "write" {
		t.Errorf("title fallback: %s", got)
	}
}

func TestAttachmentsAndPings(t *testing.T) {
	for in, want := range map[string]string{
		"계약서 검토해줘 [Attached files: /workspace/sample.doc": "계약서 검토해줘",
		"설치 가능한지 봐줘 --- Attached Context --- sample":      "설치 가능한지 봐줘",
	} {
		if got, user := extractUserText(in); !user || got != want {
			t.Errorf("%q => %q %v", in, got, user)
		}
	}
	for _, in := range []string{"Reply with exactly OK.", "Reply with just OK", `[IMPORTANT: The user has invoked the "sample" skill]`} {
		if _, user := extractUserText(in); user {
			t.Errorf("%q should be automated", in)
		}
	}
}
