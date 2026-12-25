package keywords

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Mbti is a light usage-style reading of the four Myers-Briggs dichotomies.
// It describes habits in the selected period, not a personality diagnosis.
type Mbti struct {
	Code    string     `json:"code"`
	Name    string     `json:"name"`
	Line    string     `json:"line"`
	BasedOn int        `json:"based_on"`
	Axes    []MbtiAxis `json:"axes"`
}

// MbtiAxis is one bipolar scale, always 100 points split between its poles.
type MbtiAxis struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	Left     string `json:"left"`
	Right    string `json:"right"`
	LeftPct  int    `json:"left_pct"`
	RightPct int    `json:"right_pct"`
	Winner   string `json:"winner"`
	Evidence string `json:"evidence"`
	Hint     string `json:"hint,omitempty"`
}

const mbtiMinRequests = 5

// cuePair holds the two poles of one dichotomy.
type cuePair struct {
	left, right []string
}

// mbtiCues are ordered SN, TF, JP. Left poles are S, T, J; right are N, F, P.
// Korean cues match inside a word, except the ones in mbtiWordStart. Latin
// cues match a whole word or a simple inflection of it.
var mbtiCues = [3]cuePair{
	{
		left:  []string{"파일", "폴더", "경로", "설치", "세팅", "오류", "에러", "버그", "실행", "명령", "터미널", "포트", "서버", "백업", "복사", "삭제", "수정", "확인", "체크", "테스트", "화면", "버튼", "스크린샷", "로그", "지금", "여기", "이거", "file", "folder", "path", "install", "error", "fix", "run", "check", "test", "screenshot", "log"},
		right: []string{"왜", "어떻게", "원리", "개념", "차이", "비교", "이유", "의미", "아이디어", "전략", "설계", "구조", "가능성", "방향", "생각", "설명", "조사", "리서치", "트렌드", "시장", "새로운", "만약", "why", "how", "idea", "concept", "strategy", "design", "compare", "research", "explain", "meaning"},
	},
	{
		left:  []string{"정확", "정확히", "빠르", "효율", "최적", "성능", "비용", "절약", "자동", "검증", "원인", "분석", "규칙", "일관", "최소", "단순", "실패", "성공", "기준", "증거", "숫자", "계산", "비교", "증명", "논리", "객관", "verify", "efficient", "optimize", "compare", "rule", "logic", "evidence", "benchmark", "cost", "fast"},
		right: []string{"사람", "고객", "친구", "가족", "기분", "감정", "불편", "좋아", "싫어", "예쁘", "따뜻", "공감", "기대", "우리", "같이", "부탁", "화내", "답답", "재밌", "취향", "느낌", "마음", "배려", "편하게", "소중", "감사", "환영", "세심", "다정", "기뻐", "슬퍼", "도와", "함께", "feel", "feeling", "people", "customer", "taste", "empathy", "thank", "favorite", "love", "together"},
	},
	{
		left:  []string{"정리", "마무리", "계획", "순서", "모두", "한 번에", "자동화", "정확히", "규칙", "점검", "체크리스트", "일정", "예약", "완료", "끝내", "매일", "꾸준", "반복", "plan", "checklist", "finish", "complete", "schedule", "every"},
		right: []string{"아이디어", "일단", "이것저것", "여러", "새로운", "실험", "바꿔", "다양", "유연", "대충", "우선", "해보", "시도", "탐색", "즉흥", "maybe", "idea", "try", "experiment", "explore", "variant", "quick"},
	},
}

type mbtiCueAcc struct {
	reqs  [2]int
	words [2]map[string]int
}

type mbtiAcc struct {
	requests int
	fromTS   int64
	toTS     int64
	kinds    map[string]int
	agents   map[string]int
	projects map[string]int
	cues     [3]mbtiCueAcc
	days     map[string]bool
}

func newMbtiAcc(opt Options) *mbtiAcc {
	m := &mbtiAcc{fromTS: opt.FromTS, toTS: opt.ToTS, kinds: map[string]int{}, agents: map[string]int{}, projects: map[string]int{}, days: map[string]bool{}}
	for i := range m.cues {
		for side := range m.cues[i].words {
			m.cues[i].words[side] = map[string]int{}
		}
	}
	return m
}

// add records one counted request. It runs before label checks because the
// reading should stay stable whether or not the LLM classifier has caught up.
func (m *mbtiAcc) add(p *prepared, kind string, loc *time.Location) {
	m.requests++
	m.kinds[kind]++
	if a := strings.TrimSpace(p.Agent); a != "" {
		m.agents[a]++
	}
	if pr := strings.TrimSpace(p.Project); pr != "" {
		m.projects[pr]++
	}
	at := time.Unix(p.TS, 0).In(loc)
	m.days[at.Format("2006-01-02")] = true
	if p.text == "" {
		return
	}
	lower := strings.ToLower(p.text)
	tokens := map[string]bool{}
	for _, w := range rawTokens(lower) {
		tokens[w] = true
	}
	for i := range m.cues {
		for side, list := range [2][]string{mbtiCues[i].left, mbtiCues[i].right} {
			seen := map[string]bool{}
			for _, cue := range list {
				if seen[cue] || !cueHit(lower, tokens, cue) {
					continue
				}
				seen[cue] = true
				m.cues[i].words[side][cue]++
			}
			if len(seen) > 0 {
				m.cues[i].reqs[side]++
			}
		}
	}
}

// mbtiWordStart lists short cues that also sit inside unrelated words (블로그
// holds 로그), so they only count at the start of a word. The values are longer
// words with the same opening that mean something else.
var mbtiWordStart = map[string][]string{
	"로그": {"로그인", "로그아웃"},
	"포트": {"포트폴리오"},
	"성공": nil,
	"이거": nil,
	"같이": nil,
	"방향": nil,
	"증명": nil,
}

func cueHit(lower string, tokens map[string]bool, cue string) bool {
	if cue == "" {
		return false
	}
	if strings.Contains(cue, " ") {
		return strings.Contains(lower, cue)
	}
	latin := cue[0] < utf8.RuneSelf
	other, atStart := mbtiWordStart[cue]
	for w := range tokens {
		switch {
		case latin:
			if rest, ok := strings.CutPrefix(w, cue); ok && latinEnding(rest) {
				return true
			}
		case atStart:
			if strings.HasPrefix(w, cue) && !slices.ContainsFunc(other, func(o string) bool { return strings.HasPrefix(w, o) }) {
				return true
			}
		default:
			if strings.Contains(w, cue) {
				return true
			}
		}
	}
	return false
}

// latinEnding reports whether what follows an English cue is only an
// inflection, so "log" matches "logs" but not "login".
func latinEnding(rest string) bool {
	switch rest {
	case "", "s", "es", "d", "ed", "ing", "ly":
		return true
	}
	return false
}

// result builds the reading; nil when the sample is too small to say anything.
func (m *mbtiAcc) result(opt Options) *Mbti {
	if m == nil || m.requests < mbtiMinRequests {
		return nil
	}
	ei := m.eiAxis()
	sn := m.snAxis()
	tf := m.tfAxis()
	jp := m.jpAxis()
	axes := []MbtiAxis{ei, sn, tf, jp}
	code := ""
	for _, a := range axes {
		code += a.Winner
	}
	t, ok := mbtiTypes[code]
	if !ok {
		return nil
	}
	return &Mbti{Code: code, Name: t.name, Line: t.line, BasedOn: m.requests, Axes: axes}
}

func (m *mbtiAcc) eiAxis() MbtiAxis {
	kindBreadth := entropy(m.kinds) / math.Log(float64(len(taskKinds)+1))
	agentBreadth := entropy(m.agents) / math.Log(float64(max(2, len(m.agents))))
	if len(m.agents) > 1 {
		agentBreadth *= math.Min(1, float64(len(m.agents))/4)
	} else {
		agentBreadth = 0
	}
	projectBreadth, namedProjects := 0.5, 0
	topProject := 0
	for _, n := range m.projects {
		namedProjects += n
		if n > topProject {
			topProject = n
		}
	}
	if namedProjects >= 3 {
		projectBreadth = 1 - float64(topProject)/float64(namedProjects)
	}
	breadth := clamp01(0.42*kindBreadth + 0.28*clamp01(agentBreadth) + 0.30*clamp01(projectBreadth))
	ev := []string{
		fmt.Sprintf("작업 종류 %d가지", len(m.kinds)),
		fmt.Sprintf("에이전트 %d개", len(m.agents)),
	}
	if len(m.projects) > 0 {
		ev = append(ev, fmt.Sprintf("프로젝트 %d곳", len(m.projects)))
	}
	hint := "가장 많이 한 작업: " + taskLabel(m.topKind())
	return mbtiAxis("EI", "에너지 방향", "E", "I", breadth, strings.Join(ev, " · "), hint)
}

func (m *mbtiAcc) snAxis() MbtiAxis {
	sKinds, nKinds := 0, 0
	for k, n := range m.kinds {
		switch k {
		case "fix", "install", "infra", "files", "check", "media":
			sKinds += n
		case "explain", "research", "build", "write":
			nKinds += n
		}
	}
	kindN := share(nKinds, sKinds, 10)
	cueS, cueN := m.cues[0].reqs[0], m.cues[0].reqs[1]
	textN := share(cueN, cueS, 8)
	var nScore float64
	switch {
	case sKinds+nKinds == 0 && cueS+cueN == 0:
		nScore = 0.5
	case cueS+cueN == 0:
		nScore = kindN
	case sKinds+nKinds == 0:
		nScore = textN
	default:
		nScore = 0.55*kindN + 0.45*textN
	}
	ev := []string{
		fmt.Sprintf("직접 실행형 작업 %s회", withCommas(sKinds)),
		fmt.Sprintf("탐색·설계형 작업 %s회", withCommas(nKinds)),
	}
	side := 0 // S side wins unless N share is above half
	if nScore > 0.5 {
		side = 1
	}
	hint := cueHint(m.cues[0].words[side])
	return mbtiAxis("SN", "정보를 보는 눈", "S", "N", 1-nScore, strings.Join(ev, " · "), hint)
}

func (m *mbtiAcc) tfAxis() MbtiAxis {
	tCues, fCues := m.cues[1].reqs[0], m.cues[1].reqs[1]
	tScore := share(tCues, fCues, 8)
	ev := []string{
		fmt.Sprintf("효율·검증을 찾는 요청 %s개", withCommas(tCues)),
		fmt.Sprintf("사람·취향을 챙기는 요청 %s개", withCommas(fCues)),
	}
	side := 0
	if tScore < 0.5 {
		side = 1
	}
	hint := cueHint(m.cues[1].words[side])
	return mbtiAxis("TF", "판단 기준", "T", "F", tScore, strings.Join(ev, " · "), hint)
}

func (m *mbtiAcc) jpAxis() MbtiAxis {
	jKinds, pKinds := 0, 0
	for k, n := range m.kinds {
		switch k {
		case "check", "fix", "files", "install", "infra":
			jKinds += n
		case "research", "explain", "build", "write", "media":
			pKinds += n
		}
	}
	kindJ := share(jKinds, pKinds, 10)
	jCues, pCues := m.cues[2].reqs[0], m.cues[2].reqs[1]
	textJ := share(jCues, pCues, 8)

	weeks := float64(m.toTS-m.fromTS) / (7 * 86400)
	avgDays := 0.0
	cadence := 0.5
	if weeks > 0 && len(m.days) > 0 {
		if weeks < 0.25 {
			weeks = 0.25
		}
		avgDays = math.Min(7, float64(len(m.days))/weeks)
		cadence = clamp01(avgDays / 6)
	}
	jScore := clamp01(0.42*kindJ + 0.32*textJ + 0.26*cadence)
	ev := []string{
		fmt.Sprintf("주 평균 %.1f일 활동", avgDays),
		fmt.Sprintf("마무리형 작업 %s회", withCommas(jKinds)),
		fmt.Sprintf("탐색형 작업 %s회", withCommas(pKinds)),
	}
	side := 0
	if jScore < 0.5 {
		side = 1
	}
	hint := cueHint(m.cues[2].words[side])
	return mbtiAxis("JP", "일하는 리듬", "J", "P", jScore, strings.Join(ev, " · "), hint)
}

func (m *mbtiAcc) topKind() string {
	best, bestN := etcKey, 0
	for _, k := range append(Kinds(), Area{Key: etcKey}) {
		if n := m.kinds[k.Key]; n > bestN {
			best, bestN = k.Key, n
		}
	}
	return best
}

func mbtiAxis(key, title, left, right string, leftScore float64, evidence, hint string) MbtiAxis {
	leftScore = clamp01(leftScore)
	pct := 50 + int(math.Round((leftScore-0.5)*60))
	if pct < 20 {
		pct = 20
	}
	if pct > 80 {
		pct = 80
	}
	winner := left
	if leftScore < 0.5 {
		winner = right
	}
	return MbtiAxis{Key: key, Title: title, Left: left, Right: right, LeftPct: pct, RightPct: 100 - pct, Winner: winner, Evidence: evidence, Hint: hint}
}

func share(left, right, prior int) float64 {
	return (float64(left) + float64(prior)*0.5) / (float64(left+right) + float64(prior))
}

func clamp01(x float64) float64 {
	if x < 0 {
		return 0
	}
	if x > 1 {
		return 1
	}
	return x
}

func entropy(tally map[string]int) float64 {
	total := 0
	for _, n := range tally {
		total += n
	}
	if total == 0 {
		return 0
	}
	keys := make([]string, 0, len(tally))
	for k := range tally {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := 0.0
	for _, k := range keys {
		p := float64(tally[k]) / float64(total)
		h -= p * math.Log(p)
	}
	return h
}

func topCues(tally map[string]int, limit int, koreanOnly bool) []string {
	type kv struct {
		word  string
		count int
	}
	items := make([]kv, 0, len(tally))
	for w, n := range tally {
		items = append(items, kv{w, n})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].count != items[j].count {
			return items[i].count > items[j].count
		}
		return items[i].word < items[j].word
	})
	out := []string{}
	for _, it := range items {
		if koreanOnly && !hangulWord(it.word) {
			continue
		}
		out = append(out, it.word)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func hangulWord(w string) bool {
	for _, r := range w {
		return isHangul(r)
	}
	return false
}

func cueHint(tally map[string]int) string {
	words := topCues(tally, 3, true)
	if len(words) == 0 {
		words = topCues(tally, 3, false)
	}
	if len(words) == 0 {
		return ""
	}
	return "많이 나온 말: " + strings.Join(words, ", ")
}

func withCommas(n int) string {
	s := strconv.Itoa(n)
	sign := ""
	if strings.HasPrefix(s, "-") {
		sign, s = "-", s[1:]
	}
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return sign + s
}

type mbtiType struct {
	name, line string
}

var mbtiTypes = map[string]mbtiType{
	"ISTJ": {"꼼꼼한 관리자", "순서대로 확인하고, 끝까지 마무리하는 편이에요."},
	"ISFJ": {"다정한 살림꾼", "필요한 걸 조용히 챙기고, 안정적으로 해내요."},
	"INFJ": {"사람 읽는 기획자", "사람과 의미를 챙기며, 차분히 방향을 잡아요."},
	"INTJ": {"조용한 설계자", "목표가 정해지면 혼자서 체계적으로 파고들어요."},
	"ISTP": {"손 빠른 해결사", "문제를 만나면 일단 직접 만져 보고 고쳐요."},
	"ISFP": {"느낌 좋은 장인", "감각과 취향을 믿고, 조용히 멋지게 완성해요."},
	"INFP": {"취향대로 그리는 몽상가", "마음이 가는 일에 자기만의 속도로 깊이 빠져요."},
	"INTP": {"호기심 많은 탐구자", "원리가 궁금하면 혼자 끝까지 파헤쳐요."},
	"ESTP": {"일단 해보는 행동대장", "빠르게 부딪쳐 보고, 결과를 보며 다음 수를 둬요."},
	"ESFP": {"즐겁게 시작하는 에너자이저", "재밌어 보이면 바로 시작하고, 주변도 들뜨게 해요."},
	"ENFP": {"반짝이는 시작 요정", "호기심 가는 대로 넓게 시작하고, 새로운 연결을 찾아요."},
	"ENTP": {"아이디어 번식가", "질문하고 비교하고 엮어서, 새로운 길을 만들어요."},
	"ESTJ": {"현실적인 추진자", "목표를 구체적으로 정하고, 효율적으로 밀어붙여요."},
	"ESFJ": {"살뜰한 조율자", "사람들을 챙기며, 꾸준히 같이 해내요."},
	"ENFJ": {"함께 키우는 안내자", "사람의 가능성을 보고, 같이 방향을 잡아요."},
	"ENTJ": {"밀어붙이는 지휘자", "큰 판을 잡고, 효율적으로 실행까지 끌고 가요."},
}
