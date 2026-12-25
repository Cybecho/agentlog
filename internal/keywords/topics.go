package keywords

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"time"
)

// Area is a broad field of work; topics live inside exactly one area.
type Area struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Hint  string `json:"-"` // for the classifier prompt
}

// OtherArea is the fallback area.
const OtherArea = "other"

// Areas is the fixed list, in display order for ties.
var Areas = []Area{
	{"homelab", "서버·홈랩", "서버, 네트워크, 가상머신, 컨테이너, 저장장치, 원격 접속"},
	{"ai_agent", "AI 에이전트", "AI 비서·에이전트·모델·스킬·프롬프트·자동화 봇 자체를 설치·설정·운영"},
	{"dev", "웹·앱 개발", "직접 만드는 웹사이트·앱·프로그램의 기능과 코드"},
	{"device", "PC·기기", "개인 컴퓨터, 노트북, 휴대폰, 운영체제, 설치형 프로그램, 주변기기"},
	{"data", "자료·데이터", "파일, 표, 장부, 수집한 자료의 정리와 분석"},
	{"writing", "글·문서", "블로그, 문서, 노트, 보고서, 번역"},
	{"business", "사업·돈", "사업, 고객, 계약, 투자, 광고, 결제, 부동산"},
	{"media", "이미지·영상", "디자인, 사진, 영상, 음성, 3D"},
	{"study", "공부·지식", "개념 질문, 학습, 과제, 논문"},
	{"life", "생활", "여행, 쇼핑, 건강, 일정, 취미, 집안일"},
	{OtherArea, "그 밖", "위 어디에도 맞지 않거나 내용이 너무 모호함"},
}

// Moods are the tones a request can have.
var Moods = []Area{
	{"calm", "차분함", "담담한 지시나 요청"},
	{"curious", "궁금함", "알고 싶어 묻는 말투"},
	{"urgent", "급함", "빨리, 당장, 한 번에"},
	{"frustrated", "답답함", "안 된다, 왜 이러냐, 짜증"},
	{"excited", "신남", "기대, 칭찬, 아이디어에 들뜸"},
}

func known(list []Area, key string) bool {
	for _, a := range list {
		if a.Key == key {
			return true
		}
	}
	return false
}

// ValidArea and ValidMood check classifier output.
func ValidArea(key string) bool { return known(Areas, key) }
func ValidMood(key string) bool { return known(Moods, key) }

// Kinds lists the task kinds for the classifier prompt.
func Kinds() []Area {
	out := make([]Area, 0, len(taskKinds))
	for _, k := range taskKinds {
		out = append(out, Area{Key: k.key, Label: k.label})
	}
	return out
}

// Label is the LLM reading of one request. Topic is "" until the label has
// been grouped, or when no topic of the area fits.
type Label struct {
	Area, Kind, Mood, Topic string
}

// AreaTopicKey identifies a topic within its area.
func AreaTopicKey(area, topic string) string { return area + "/" + topic }

// Candidate is a distinct user-written request to be labelled.
type Candidate struct {
	Key     string
	Text    string // "" when only a title is known
	Title   string
	Project string
	TS      int64
}

func requestKey(text, title string) string {
	h := sha256.Sum256([]byte(text + "\x00" + title))
	return hex.EncodeToString(h[:16])
}

func (p *prepared) cleanTitle() string {
	t := collapse(p.Title)
	if isChatTitle(t) {
		return ""
	}
	return t
}

// Candidates returns the distinct requests Analyze counts, newest first.
func Candidates(all []Request) []Candidate {
	ps := prepare(all)
	seen := map[string]bool{}
	out := []Candidate{}
	for i := len(ps) - 1; i >= 0; i-- {
		p := &ps[i]
		title := p.cleanTitle()
		if p.child || p.automated || (p.text == "" && title == "") {
			continue
		}
		k := requestKey(p.text, title)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, Candidate{Key: k, Text: p.text, Title: title, Project: p.Project, TS: p.TS})
	}
	return out
}

// Count is a labelled number.
type Count struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Count int    `json:"count"`
}

// Topic is one topic with its area, description and the kinds of work done.
type Topic struct {
	Item
	AreaLabel string   `json:"area_label"`
	Detail    string   `json:"detail"`
	Rest      bool     `json:"rest"` // requests of the area that fit no topic
	Kinds     []Count  `json:"kinds"`
	TopWords  []string `json:"top_words"`
}

// Insights is the part of the result built from labels, plus the hourly rhythm.
type Insights struct {
	Labelled int      `json:"labelled"` // requests with an LLM reading, of task_requests
	Topics   []Topic  `json:"topics"`
	Areas    []Count  `json:"areas"`
	Moods    []Count  `json:"moods"`
	Hours    [24]int  `json:"hours"`
	Weekdays [7]int   `json:"weekdays"` // Sunday first
	Rising   []string `json:"rising"`   // topic keys busier in the last quarter of the range
	Paused   []string `json:"paused"`   // topic keys untouched in the last quarter
	Mbti     *Mbti    `json:"mbti,omitempty"`
}

type topicAcc struct {
	acc
	area, topic string
	kinds       map[string]int
	words       map[string]int
}

type insightAcc struct {
	opt    Options
	loc    *time.Location
	out    Insights
	topics map[string]*topicAcc
	areas  map[string]int
	moods  map[string]int
	last   int64 // latest counted request
	mbti   *mbtiAcc
}

func newInsightAcc(opt Options, loc *time.Location) *insightAcc {
	return &insightAcc{opt: opt, loc: loc, topics: map[string]*topicAcc{}, areas: map[string]int{}, moods: map[string]int{}, mbti: newMbtiAcc(opt)}
}

func (x *insightAcc) add(p *prepared, ex Example, lb Label, labelled bool, kind string, toks []token) {
	at := time.Unix(p.TS, 0).In(x.loc)
	x.out.Hours[at.Hour()]++
	x.out.Weekdays[int(at.Weekday())]++
	x.last = max(x.last, p.TS)
	x.mbti.add(p, kind, x.loc)
	if !labelled {
		return
	}
	x.out.Labelled++
	x.areas[lb.Area]++
	if lb.Mood != "" {
		x.moods[lb.Mood]++
	}
	k := AreaTopicKey(lb.Area, lb.Topic)
	t := x.topics[k]
	if t == nil {
		t = &topicAcc{area: lb.Area, topic: lb.Topic, kinds: map[string]int{}, words: map[string]int{}}
		x.topics[k] = t
	}
	t.add(p.TS, 1, ex, x.loc)
	t.kinds[kind]++
	for _, tok := range toks {
		t.words[tok.key]++
	}
}

func (x *insightAcc) result(wordLabels map[string]string) Insights {
	out := x.out
	out.Topics, out.Rising, out.Paused = []Topic{}, []string{}, []string{}
	out.Areas = counts(x.areas, Areas)
	out.Moods = counts(x.moods, Moods)
	names := map[string]string{}
	for _, a := range Areas {
		names[a.Key] = a.Label
	}
	for k, t := range x.topics {
		name := t.topic
		if name == "" {
			name = "그 밖의 " + names[t.area]
			if t.area == OtherArea {
				name = "분류하기 어려운 요청"
			}
		}
		it := t.item(k, name, x.opt)
		it.Area = t.area
		kinds := counts(t.kinds, append(Kinds(), Area{Key: etcKey, Label: taskLabel(etcKey)}))
		if len(kinds) > 4 {
			kinds = kinds[:4]
		}
		out.Topics = append(out.Topics, Topic{Item: it, AreaLabel: names[t.area], Detail: x.opt.Topics[k], Rest: t.topic == "", Kinds: kinds, TopWords: topWords(t.words, wordLabels)})
	}
	sortItems(len(out.Topics), func(i int) *Item { return &out.Topics[i].Item }, func(i, j int) {
		out.Topics[i], out.Topics[j] = out.Topics[j], out.Topics[i]
	})
	x.movement(&out)
	out.Mbti = x.mbti.result(x.opt)
	return out
}

// movement compares the last quarter of the range (up to the latest
// request) with the three quarters before it.
func (x *insightAcc) movement(out *Insights) {
	cut := x.last - (x.last-x.opt.FromTS)/4
	type move struct {
		key   string
		score float64
	}
	var up, down []move
	for _, t := range out.Topics {
		if t.Rest {
			continue
		}
		recent := 0
		for _, ts := range x.topics[t.Key].ts {
			if ts > cut {
				recent++
			}
		}
		before := t.Count - recent
		// +1 keeps a brand-new topic finite; the last quarter is a third as long.
		ratio := float64(recent) * 3 / float64(before+1)
		switch {
		case recent >= 3 && ratio >= 1.8:
			up = append(up, move{t.Key, ratio * float64(recent)})
		case recent == 0 && t.Count >= 4:
			down = append(down, move{t.Key, float64(t.Count)})
		}
	}
	top := func(ms []move) []string {
		sort.Slice(ms, func(i, j int) bool {
			if ms[i].score != ms[j].score {
				return ms[i].score > ms[j].score
			}
			return ms[i].key < ms[j].key
		})
		keys := []string{}
		for i := 0; i < len(ms) && i < 4; i++ {
			keys = append(keys, ms[i].key)
		}
		return keys
	}
	out.Rising, out.Paused = top(up), top(down)
}

// counts turns a tally into labelled counts, largest first, ties in list order.
func counts(tally map[string]int, list []Area) []Count {
	out := []Count{}
	for _, a := range list {
		if n := tally[a.Key]; n > 0 {
			out = append(out, Count{Key: a.Key, Label: a.Label, Count: n})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Count > out[j].Count })
	return out
}

func topKey(tally map[string]int) string {
	best, bestN := "", 0
	for _, a := range Areas {
		if n := tally[a.Key]; n > bestN {
			best, bestN = a.Key, n
		}
	}
	return best
}
