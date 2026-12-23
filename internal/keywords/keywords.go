// Package keywords aggregates the words and task kinds of users' first
// requests into mention counts and re-mention intervals. It is a pure
// function package: callers pass session data in, nothing is read from a
// store.
package keywords

import (
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// Limits of the response shape.
const (
	MaxWords        = 80
	MaxTimes        = 200
	MaxExamples     = 5
	ExampleRunes    = 160
	TopTaskWords    = 5
	TrendBuckets    = 16
	RepeatPrefix    = 40 // runes compared to detect automated repeats
	RepeatThreshold = 3  // long requests sharing a prefix this often are automated
)

// Request is one session's first user request.
type Request struct {
	TS           int64 // session start (unix seconds)
	Agent        string
	CollectorID  string
	Project      string
	ThreadID     string
	ParentRef    string // non-empty for child (agent-spawned) sessions
	FirstRequest string
	Title        string
}

// Options selects the requests that are aggregated. Automated-repeat
// detection and the particle corpus always use every request passed in, so
// a request is judged the same way whatever period or filter is chosen.
type Options struct {
	FromTS, ToTS int64 // [FromTS, ToTS)
	CollectorID  string
	Agent        string
	Location     *time.Location // for active_days; UTC when nil
	// Labels holds the LLM reading per Candidate key. Requests without one
	// fall back to the rule-based task kind and are left out of topics.
	Labels map[string]Label
	Topics map[string]string // AreaTopicKey -> one-sentence description
}

// Excluded counts in-range sessions left out of the aggregation.
type Excluded struct {
	Child     int `json:"child"`
	Automated int `json:"automated"`
	NoText    int `json:"no_text"`
}

// Example is one recent request mentioning an item.
type Example struct {
	TS          int64  `json:"ts"`
	Agent       string `json:"agent"`
	CollectorID string `json:"collector_id"`
	Project     string `json:"project"`
	Text        string `json:"text"`
}

// Item is one word or task with its mention statistics.
type Item struct {
	Key        string    `json:"key"`
	Label      string    `json:"label"`
	Count      int       `json:"count"`
	Requests   int       `json:"requests"`
	ActiveDays int       `json:"active_days"`
	FirstTS    int64     `json:"first_ts"`
	LastTS     int64     `json:"last_ts"`
	AvgGapSec  int64     `json:"avg_gap_sec"`
	MaxGapSec  int64     `json:"max_gap_sec"`
	Times      []int64   `json:"times"`
	Examples   []Example `json:"examples"`
	Trend      []int     `json:"trend"`          // mentions per TrendBuckets-th of the range
	Area       string    `json:"area,omitempty"` // dominant area; "" without labels
}

// Task is a task kind with the words most used in its requests.
type Task struct {
	Item
	TopWords []string `json:"top_words"`
}

// Result is the aggregation output.
type Result struct {
	Requests     int      `json:"requests"`
	TaskRequests int      `json:"task_requests"`
	Excluded     Excluded `json:"excluded"`
	Words        []Item   `json:"words"`
	Tasks        []Task   `json:"tasks"`
	Insights
}

type prepared struct {
	Request
	text      string // cleaned user text; "" when none
	child     bool
	automated bool
}

// Analyze aggregates the requests in opt's range and filters.
func Analyze(all []Request, opt Options) Result {
	loc := opt.Location
	if loc == nil {
		loc = time.UTC
	}
	ps := prepare(all)
	corpus := buildCorpus(ps)

	res := Result{Words: []Item{}, Tasks: []Task{}}
	words := map[string]*acc{}
	tasks := map[string]*acc{}
	ins := newInsightAcc(opt, loc)
	taskWords := map[string]map[string]int{}
	for i := range ps {
		p := &ps[i]
		if p.TS < opt.FromTS || p.TS >= opt.ToTS {
			continue
		}
		if opt.CollectorID != "" && p.CollectorID != opt.CollectorID {
			continue
		}
		if opt.Agent != "" && p.Agent != opt.Agent {
			continue
		}
		switch {
		case p.child:
			res.Excluded.Child++
			continue
		case p.automated:
			res.Excluded.Automated++
			continue
		}
		title := p.cleanTitle()
		if p.text == "" && title == "" {
			res.Excluded.NoText++
			continue
		}
		lb, labelled := opt.Labels[requestKey(p.text, title)]
		var toks []token
		if p.text != "" {
			res.Requests++
			toks = tokenize(p.text, corpus)
			ex := example(p, p.text)
			perReq := map[string]int{}
			for _, t := range toks {
				perReq[t.key]++
			}
			for k, n := range perReq {
				a := words[k]
				if a == nil {
					a = &acc{surfaces: map[string]int{}}
					words[k] = a
				}
				a.add(p.TS, n, ex, loc)
				if labelled {
					a.area(lb.Area, n)
				}
			}
			for _, t := range toks {
				words[t.key].surfaces[t.surface]++
			}
		}
		res.TaskRequests++
		kind := lb.Kind
		if !ValidKind(kind) {
			kind = classify(p.text, title)
		}
		exText := p.text
		if exText == "" {
			exText = title
		}
		a := tasks[kind]
		if a == nil {
			a = &acc{}
			tasks[kind] = a
			taskWords[kind] = map[string]int{}
		}
		a.add(p.TS, 1, example(p, exText), loc)
		for _, t := range toks {
			taskWords[kind][t.key]++
		}
		ins.add(p, example(p, exText), lb, labelled, kind, toks)
	}

	labels := map[string]string{}
	for k, a := range words {
		labels[k] = a.label(k)
		res.Words = append(res.Words, a.item(k, labels[k], opt))
	}
	sortItems(len(res.Words), func(i int) *Item { return &res.Words[i] }, func(i, j int) {
		res.Words[i], res.Words[j] = res.Words[j], res.Words[i]
	})
	if len(res.Words) > MaxWords {
		res.Words = res.Words[:MaxWords]
	}
	for k, a := range tasks {
		res.Tasks = append(res.Tasks, Task{Item: a.item(k, taskLabel(k), opt), TopWords: topWords(taskWords[k], labels)})
	}
	sortItems(len(res.Tasks), func(i int) *Item { return &res.Tasks[i].Item }, func(i, j int) {
		res.Tasks[i], res.Tasks[j] = res.Tasks[j], res.Tasks[i]
	})
	res.Insights = ins.result(labels)
	return res
}

// prepare cleans every request and marks children and automated runs. The
// result is ordered by (ts, collector, agent, thread) for deterministic
// times and examples.
func prepare(all []Request) []prepared {
	ps := make([]prepared, len(all))
	repeats := map[string]int{}
	for i, r := range all {
		p := prepared{Request: r, child: strings.TrimSpace(r.ParentRef) != ""}
		text, user := extractUserText(r.FirstRequest)
		switch {
		case !user || isRoleDirective(text) || isAutomatedTitle(r.Title):
			p.automated = true
		default:
			p.text = text
			if k := repeatKey(text); k != "" && !p.child {
				repeats[k]++
			}
		}
		ps[i] = p
	}
	for i := range ps {
		if k := repeatKey(ps[i].text); k != "" && repeats[k] >= RepeatThreshold {
			ps[i].automated = true
		}
		if ps[i].automated {
			ps[i].text = ""
		}
	}
	sort.SliceStable(ps, func(i, j int) bool {
		a, b := ps[i], ps[j]
		if a.TS != b.TS {
			return a.TS < b.TS
		}
		if a.CollectorID != b.CollectorID {
			return a.CollectorID < b.CollectorID
		}
		if a.Agent != b.Agent {
			return a.Agent < b.Agent
		}
		return a.ThreadID < b.ThreadID
	})
	return ps
}

// buildCorpus collects the first-stage forms of every user-written request,
// used to decide whether an ambiguous one-letter particle may be removed.
func buildCorpus(ps []prepared) map[string]bool {
	corpus := map[string]bool{}
	for _, p := range ps {
		if p.child || p.automated || p.text == "" {
			continue
		}
		for _, w := range hangulRuns(p.text) {
			corpus[stageA(w)] = true
		}
	}
	return corpus
}

func example(p *prepared, text string) Example {
	return Example{TS: p.TS, Agent: p.Agent, CollectorID: p.CollectorID, Project: p.Project, Text: clipRunes(text, ExampleRunes)}
}

func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n]))
}

// acc accumulates one item over requests visited in ascending time order.
type acc struct {
	count    int
	ts       []int64
	days     map[string]bool
	examples []Example // ring of the latest MaxExamples, oldest first
	surfaces map[string]int
	areas    map[string]int
	ns       []int // mentions per entry of ts
}

func (a *acc) add(ts int64, n int, ex Example, loc *time.Location) {
	a.count += n
	a.ts = append(a.ts, ts)
	a.ns = append(a.ns, n)
	if a.days == nil {
		a.days = map[string]bool{}
	}
	a.days[time.Unix(ts, 0).In(loc).Format("2006-01-02")] = true
	a.examples = append(a.examples, ex)
	if len(a.examples) > MaxExamples {
		a.examples = a.examples[1:]
	}
}

// label is the most frequent surface form; ties pick the smallest string.
func (a *acc) label(key string) string {
	best, bestN := key, 0
	for s, n := range a.surfaces {
		if n > bestN || (n == bestN && s < best) {
			best, bestN = s, n
		}
	}
	return best
}

func (a *acc) area(area string, n int) {
	if a.areas == nil {
		a.areas = map[string]int{}
	}
	a.areas[area] += n
}

func (a *acc) item(key, label string, opt Options) Item {
	it := Item{Key: key, Label: label, Count: a.count, Requests: len(a.ts), ActiveDays: len(a.days),
		Times: []int64{}, Examples: []Example{}, Trend: make([]int, TrendBuckets), Area: topKey(a.areas)}
	if span := opt.ToTS - opt.FromTS; span > 0 {
		for i, t := range a.ts {
			if b := (t - opt.FromTS) * TrendBuckets / span; b >= 0 && b < TrendBuckets {
				it.Trend[b] += a.ns[i]
			}
		}
	}
	if len(a.ts) == 0 {
		return it
	}
	it.FirstTS, it.LastTS = a.ts[0], a.ts[len(a.ts)-1]
	it.AvgGapSec, it.MaxGapSec = gaps(a.ts)
	times := a.ts
	if len(times) > MaxTimes {
		times = times[len(times)-MaxTimes:]
	}
	it.Times = append(it.Times, times...)
	for i := len(a.examples) - 1; i >= 0; i-- {
		it.Examples = append(it.Examples, a.examples[i])
	}
	return it
}

// gaps returns the mean and maximum interval between distinct request
// times (ascending input). Fewer than two distinct times yield zeros.
func gaps(ts []int64) (avg, max int64) {
	var distinct []int64
	for i, t := range ts {
		if i == 0 || t != ts[i-1] {
			distinct = append(distinct, t)
		}
	}
	if len(distinct) < 2 {
		return 0, 0
	}
	for i := 1; i < len(distinct); i++ {
		if d := distinct[i] - distinct[i-1]; d > max {
			max = d
		}
	}
	return (distinct[len(distinct)-1] - distinct[0]) / int64(len(distinct)-1), max
}

// sortItems orders by count desc, requests desc, key asc.
func sortItems(n int, at func(int) *Item, swap func(i, j int)) {
	sort.Sort(itemSorter{n: n, at: at, swap: swap})
}

type itemSorter struct {
	n    int
	at   func(int) *Item
	swap func(i, j int)
}

func (s itemSorter) Len() int      { return s.n }
func (s itemSorter) Swap(i, j int) { s.swap(i, j) }
func (s itemSorter) Less(i, j int) bool {
	x, y := s.at(i), s.at(j)
	if x.Count != y.Count {
		return x.Count > y.Count
	}
	if x.Requests != y.Requests {
		return x.Requests > y.Requests
	}
	return x.Key < y.Key
}

func topWords(counts map[string]int, labels map[string]string) []string {
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if counts[keys[i]] != counts[keys[j]] {
			return counts[keys[i]] > counts[keys[j]]
		}
		return keys[i] < keys[j]
	})
	if len(keys) > TopTaskWords {
		keys = keys[:TopTaskWords]
	}
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, labels[k])
	}
	return out
}
