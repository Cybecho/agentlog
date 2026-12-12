// Package blocks computes deterministic work blocks from stored sessions and
// usage events: parent roll-up, idle-gap splitting, rule-based Korean journal
// lines and anomaly detection.
package blocks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	_ "time/tzdata" // guarantees Asia/Seoul is resolvable on minimal hosts

	"github.com/Cybecho/agentlog/internal/store"
	"github.com/Cybecho/agentlog/pkg/protocol"
)

// Defaults and anomaly thresholds.
const (
	DefaultIdleGapMinutes = 15
	DefaultTimezone       = "Asia/Seoul"
	MaxSnippets           = 3

	AnomalyNightLong   = "night_long"
	AnomalyTokenSpike  = "token_spike"
	AnomalyHighErrors  = "high_errors"
	AnomalyLongSession = "long_session"

	nightStartHour       = 1
	nightEndHour         = 6
	nightMinActiveSec    = 30 * 60
	tokenSpikeMultiplier = 3
	tokenSpikeMinimum    = 50_000
	highErrorsThreshold  = 5
	longSessionSec       = 4 * 3600
)

// ErrBlockNotFound is returned by FindBlock when no block matches.
var ErrBlockNotFound = errors.New("blocks: block not found")

// Query describes a block computation window and filters.
type Query struct {
	FromTS      int64 // inclusive, epoch seconds
	ToTS        int64 // exclusive, epoch seconds
	IdleGapMin  int
	Timezone    string
	CollectorID string
	Agent       string
	Project     string
	Q           string
}

// Engine computes work blocks on demand from a Repository.
type Engine struct {
	repo     store.Repository
	seoul    *time.Location
	findDays int
}

// NewEngine returns a block engine backed by repo.
func NewEngine(repo store.Repository) *Engine {
	return &Engine{repo: repo, seoul: loadLocation(DefaultTimezone), findDays: 90}
}

func loadLocation(name string) *time.Location {
	if name == "" {
		name = DefaultTimezone
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		if name == DefaultTimezone {
			return time.FixedZone("KST", 9*3600)
		}
		return loadLocation(DefaultTimezone)
	}
	return loc
}

type sessionKey struct{ collector, agent, thread string }

type groupKey struct{ collector, agent, root string }

// Compute builds the BlocksResponse for q.
func (e *Engine) Compute(ctx context.Context, q Query) (protocol.BlocksResponse, error) {
	if q.IdleGapMin <= 0 {
		q.IdleGapMin = DefaultIdleGapMinutes
	}
	if q.Timezone == "" {
		q.Timezone = DefaultTimezone
	}
	loc := loadLocation(q.Timezone)

	// Events first: they bound which sessions and collectors are needed.
	events, err := e.repo.ListEvents(ctx, store.EventFilter{FromTS: q.FromTS, ToTS: q.ToTS, CollectorID: q.CollectorID, Agent: q.Agent})
	if err != nil {
		return protocol.BlocksResponse{}, fmt.Errorf("blocks: list events: %w", err)
	}
	if len(events) == 0 {
		return protocol.BlocksResponse{
			FromTS:        q.FromTS,
			ToTS:          q.ToTS,
			IdleGapMin:    q.IdleGapMin,
			Timezone:      loc.String(),
			TokensByAgent: map[string]protocol.TokenUsage{},
			Blocks:        []protocol.WorkBlock{},
		}, nil
	}
	seen := make(map[string]bool)
	threadIDs := make([]string, 0, 64)
	for _, ev := range events {
		if !seen[ev.ThreadID] {
			seen[ev.ThreadID] = true
			threadIDs = append(threadIDs, ev.ThreadID)
		}
	}
	// Only the event threads and their parent_ref ancestors influence
	// BuildBlocks, so this yields output identical to a full ListSessions.
	sessions, err := e.repo.ListSessionsByThreads(ctx, q.CollectorID, q.Agent, threadIDs)
	if err != nil {
		return protocol.BlocksResponse{}, fmt.Errorf("blocks: list sessions: %w", err)
	}
	collectors, err := e.repo.ListCollectors(ctx)
	if err != nil {
		return protocol.BlocksResponse{}, fmt.Errorf("blocks: list collectors: %w", err)
	}
	colByID := make(map[string]store.Collector, len(collectors))
	for _, c := range collectors {
		colByID[c.ID] = c
	}

	blocks := BuildBlocks(sessions, events, q.IdleGapMin, loc)
	for i := range blocks {
		if c, ok := colByID[blocks[i].CollectorID]; ok {
			blocks[i].CollectorName = c.Name
			if blocks[i].CollectorName == "" {
				blocks[i].CollectorName = c.Hostname
			}
			blocks[i].CollectorColor = c.Color
			blocks[i].CollectorIP = c.LastIP
		}
	}
	DetectAnomalies(blocks, e.seoul)

	if err := e.attachSummaries(ctx, blocks); err != nil {
		return protocol.BlocksResponse{}, err
	}
	blocks = filterBlocks(blocks, q.Project, q.Q)

	resp := protocol.BlocksResponse{
		FromTS:        q.FromTS,
		ToTS:          q.ToTS,
		IdleGapMin:    q.IdleGapMin,
		Timezone:      loc.String(),
		TokensByAgent: map[string]protocol.TokenUsage{},
		Blocks:        blocks,
	}
	if resp.Blocks == nil {
		resp.Blocks = []protocol.WorkBlock{}
	}
	for _, b := range blocks {
		resp.TotalTokens.Add(b.Tokens)
		t := resp.TokensByAgent[b.Agent]
		t.Add(b.Tokens)
		resp.TokensByAgent[b.Agent] = t
		if len(b.Anomalies) > 0 {
			resp.Anomalies = append(resp.Anomalies, b)
		}
	}
	return resp, nil
}

// FindBlock locates a block by ID within the last findDays days (relative to
// now) using the given idle gap.
func (e *Engine) FindBlock(ctx context.Context, blockID string, idleGapMin int, tz string, now time.Time) (protocol.WorkBlock, error) {
	resp, err := e.Compute(ctx, Query{
		FromTS:     now.Add(-time.Duration(e.findDays) * 24 * time.Hour).Unix(),
		ToTS:       now.Add(time.Hour).Unix(),
		IdleGapMin: idleGapMin,
		Timezone:   tz,
	})
	if err != nil {
		return protocol.WorkBlock{}, err
	}
	for _, b := range resp.Blocks {
		if b.BlockID == blockID {
			return b, nil
		}
	}
	return protocol.WorkBlock{}, ErrBlockNotFound
}

func (e *Engine) attachSummaries(ctx context.Context, blocks []protocol.WorkBlock) error {
	if len(blocks) == 0 {
		return nil
	}
	ids := make([]string, len(blocks))
	for i, b := range blocks {
		ids[i] = b.BlockID
	}
	cache, err := e.repo.GetBlockSummaries(ctx, ids)
	if err != nil {
		return fmt.Errorf("blocks: load summaries: %w", err)
	}
	for i := range blocks {
		ApplySummary(&blocks[i], cache[blocks[i].BlockID])
	}
	return nil
}

// ApplySummary links a cached summary to b when the evidence hash matches;
// otherwise the block's LLM status is "none".
func ApplySummary(b *protocol.WorkBlock, s store.BlockSummary) {
	b.LLMSummary, b.LLMNotes, b.LLMStatus = "", "", protocol.LLMStatusNone
	if s.BlockID == "" || s.EvidenceHash != b.EvidenceHash {
		return
	}
	b.LLMSummary, b.LLMNotes = s.LLMSummary, s.LLMNotes
	if s.Status != "" {
		b.LLMStatus = s.Status
	}
}

// resolveRoot maps a (collector, agent, thread) to its root thread ID,
// following parent_ref with cycle protection (visited set).
func resolveRoot(sessions map[sessionKey]protocol.SessionMeta, k sessionKey, memo map[sessionKey]string) string {
	if r, ok := memo[k]; ok {
		return r
	}
	visited := map[string]int{}
	var path []string
	cur := k.thread
	root := ""
	for {
		if r, ok := memo[sessionKey{k.collector, k.agent, cur}]; ok {
			root = r
			break
		}
		if idx, seen := visited[cur]; seen {
			// cycle: choose the smallest thread ID within the cycle for determinism
			cyc := path[idx:]
			root = cyc[0]
			for _, t := range cyc {
				if t < root {
					root = t
				}
			}
			break
		}
		visited[cur] = len(path)
		path = append(path, cur)
		s, ok := sessions[sessionKey{k.collector, k.agent, cur}]
		parent := strings.TrimSpace(s.ParentRef)
		if !ok || parent == "" || parent == cur {
			root = cur
			break
		}
		if _, parentKnown := sessions[sessionKey{k.collector, k.agent, parent}]; !parentKnown {
			// parent not arrived yet: this thread is a provisional root
			root = cur
			break
		}
		cur = parent
	}
	for _, t := range path {
		memo[sessionKey{k.collector, k.agent, t}] = root
	}
	return root
}

// ActiveSec is the active time charged for one block on Calendar, Journal,
// Timeline, Projects, and Analytics. A span shorter than one minute still
// counts as one minute, so a single event is visible and every view agrees.
func ActiveSec(durationSec int64) int64 {
	if durationSec < 60 {
		return 60
	}
	return durationSec
}

// BuildBlocks rolls events up into their root threads and splits each root's
// timeline whenever adjacent events are more than idleGapMin apart.
// Each block is then confined to a single local calendar day, so a day query
// and a wider query attribute the same events, duration, and tokens to that
// day. The result is sorted by StartTS then BlockID. Collector names, anomalies
// and LLM summaries are not populated.
func BuildBlocks(sessions []protocol.SessionMeta, events []protocol.UsageEvent, idleGapMin int, loc *time.Location) []protocol.WorkBlock {
	if idleGapMin <= 0 {
		idleGapMin = DefaultIdleGapMinutes
	}
	if loc == nil {
		loc = loadLocation(DefaultTimezone)
	}
	gap := int64(idleGapMin) * 60
	sm := make(map[sessionKey]protocol.SessionMeta, len(sessions))
	for _, s := range sessions {
		sm[sessionKey{s.CollectorID, s.Agent, s.ThreadID}] = s
	}
	memo := map[sessionKey]string{}
	groups := map[groupKey][]protocol.UsageEvent{}
	for _, ev := range events {
		root := resolveRoot(sm, sessionKey{ev.CollectorID, ev.Agent, ev.ThreadID}, memo)
		gk := groupKey{ev.CollectorID, ev.Agent, root}
		groups[gk] = append(groups[gk], ev)
	}

	var out []protocol.WorkBlock
	for gk, evs := range groups {
		sort.SliceStable(evs, func(i, j int) bool {
			if evs[i].EventTS != evs[j].EventTS {
				return evs[i].EventTS < evs[j].EventTS
			}
			if evs[i].ThreadID != evs[j].ThreadID {
				return evs[i].ThreadID < evs[j].ThreadID
			}
			return evs[i].SourceEventID < evs[j].SourceEventID
		})
		start := 0
		for i := 1; i <= len(evs); i++ {
			if i == len(evs) || evs[i].EventTS-evs[i-1].EventTS > gap {
				for _, dayEv := range splitEventsByLocalDay(evs[start:i], loc) {
					out = append(out, buildBlock(gk, dayEv, sm, loc))
				}
				start = i
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].StartTS != out[j].StartTS {
			return out[i].StartTS < out[j].StartTS
		}
		return out[i].BlockID < out[j].BlockID
	})
	return out
}

// splitEventsByLocalDay partitions an already time-sorted event slice at local
// midnights. Tokens and duration stay on the day the events actually occurred,
// independent of whether the caller loaded one day or many.
func splitEventsByLocalDay(evs []protocol.UsageEvent, loc *time.Location) [][]protocol.UsageEvent {
	if len(evs) == 0 {
		return nil
	}
	var out [][]protocol.UsageEvent
	var cur []protocol.UsageEvent
	day := ""
	for _, ev := range evs {
		d := time.Unix(ev.EventTS, 0).In(loc).Format("2006-01-02")
		if day != "" && d != day {
			out = append(out, cur)
			cur = nil
		}
		day = d
		cur = append(cur, ev)
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

func buildBlock(gk groupKey, evs []protocol.UsageEvent, sm map[sessionKey]protocol.SessionMeta, loc *time.Location) protocol.WorkBlock {
	b := protocol.WorkBlock{
		CollectorID:  gk.collector,
		Agent:        gk.agent,
		RootThreadID: gk.root,
		StartTS:      evs[0].EventTS,
		EndTS:        evs[len(evs)-1].EventTS,
		EventCount:   len(evs),
		LLMStatus:    protocol.LLMStatusNone,
	}
	b.DurationSec = b.EndTS - b.StartTS
	b.BlockID = protocol.DeterministicBlockID(gk.collector, gk.agent, gk.root, b.StartTS)

	threads := map[string]bool{}
	models := map[string]bool{}
	tools := map[string]int{}
	seenSnip := map[string]bool{}
	for _, ev := range evs {
		threads[ev.ThreadID] = true
		if ev.Model != "" {
			models[ev.Model] = true
		}
		b.Tokens.Add(ev.Tokens)
		for k, v := range ev.ToolCounts {
			tools[k] += v
		}
		b.Errors += ev.ErrorCount
		if sn := strings.TrimSpace(ev.Snippet); sn != "" && !seenSnip[sn] && len(b.Snippets) < MaxSnippets {
			seenSnip[sn] = true
			b.Snippets = append(b.Snippets, sn)
		}
	}
	threadIDs := sortedKeys(threads)
	for _, t := range threadIDs {
		if t != gk.root {
			b.ChildThreadIDs = append(b.ChildThreadIDs, t)
		}
	}
	b.Models = sortedKeys(models)

	// Session-level evidence: root first, then children in sorted order.
	ordered := append([]string{gk.root}, b.ChildThreadIDs...)
	files := map[string]bool{}
	gateways := map[string]bool{}
	sessTools := map[string]int{}
	sessErrors := 0
	explicitOutcome := ""
	for _, t := range ordered {
		s, ok := sm[sessionKey{gk.collector, gk.agent, t}]
		if !ok {
			continue
		}
		if b.Project == "" {
			b.Project = s.Project
		}
		if b.Title == "" {
			b.Title = s.Title
		}
		explicitOutcome = PreferOutcome(explicitOutcome, s.Outcome)
		if b.GitBranch == "" {
			b.GitBranch = s.Evidence.GitBranch
		}
		if s.Gateway != "" {
			gateways[s.Gateway] = true
		}
		for _, f := range s.Evidence.FilesTouched {
			if f = CleanFilePath(f); f != "" {
				files[f] = true
			}
		}
		for k, v := range s.Evidence.Tools {
			sessTools[k] += v
		}
		sessErrors += s.Evidence.Errors
	}
	b.Gateways = sortedKeys(gateways)
	b.FilesTouched = sortedKeys(files)
	// Prefer per-event counters (block-accurate); fall back to session evidence.
	if len(tools) == 0 && len(sessTools) > 0 {
		tools = sessTools
	}
	if len(tools) > 0 {
		b.Tools = tools
	}
	if b.Errors == 0 {
		b.Errors = sessErrors
	}
	b.Project = ResolveProject(b.Project, sortedKeys(files))
	b.Title = CleanTitle(b.Title, b.Snippets)
	b.FilesTouched = sortedKeys(files)
	b.FileCount = len(b.FilesTouched)
	b.TokensKnown = b.Tokens.Total() > 0
	b.Outcome, b.OutcomeSource = InferOutcome(explicitOutcome, b.Errors, ToolCalls(b.Tools), false)
	b.EvidenceHash = EvidenceHash(b)
	b.RuleSummary = RuleSummary(b, loc)
	return b
}

func sortedKeys[V any](m map[string]V) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// EvidenceHash returns a SHA-256 hex digest of the block's deterministic evidence.
func EvidenceHash(b protocol.WorkBlock) string {
	payload := struct {
		BlockID  string              `json:"block_id"`
		Start    int64               `json:"start"`
		End      int64               `json:"end"`
		Events   int                 `json:"events"`
		Children []string            `json:"children"`
		Gateways []string            `json:"gateways"`
		Project  string              `json:"project"`
		Title    string              `json:"title"`
		Models   []string            `json:"models"`
		Tokens   protocol.TokenUsage `json:"tokens"`
		Files    []string            `json:"files"`
		Tools    map[string]int      `json:"tools"`
		Errors   int                 `json:"errors"`
		Branch   string              `json:"branch"`
		Snippets []string            `json:"snippets"`
	}{b.BlockID, b.StartTS, b.EndTS, b.EventCount, b.ChildThreadIDs, b.Gateways, b.Project, b.Title,
		b.Models, b.Tokens, b.FilesTouched, b.Tools, b.Errors, b.GitBranch, b.Snippets}
	raw, _ := json.Marshal(payload) // map keys are sorted by encoding/json
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}

// RuleSummary renders a deterministic one-line Korean journal entry.
func RuleSummary(b protocol.WorkBlock, loc *time.Location) string {
	if loc == nil {
		loc = loadLocation(DefaultTimezone)
	}
	start := time.Unix(b.StartTS, 0).In(loc)
	end := time.Unix(b.EndTS, 0).In(loc)
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s~%s ", start.Format("15:04"), end.Format("15:04"))
	subject := b.Project
	if subject == "" {
		subject = b.Title
	}
	if subject != "" {
		fmt.Fprintf(&sb, "[%s] ", subject)
	}
	// Duration is taken from the same minute-truncated clocks printed above.
	// Flooring raw seconds (10:02:50–11:41:10 → 1시간 38분) disagrees with the
	// clocks (10:02–11:41 = 1시간 39분) and that shorter figure was copied into
	// LLM summaries.
	fmt.Fprintf(&sb, "%s 작업 %s", b.Agent, DisplayDuration(b.StartTS, b.EndTS, loc))
	parts := []string{fmt.Sprintf("이벤트 %d건", b.EventCount)}
	if b.Tokens.Total() == 0 {
		parts = append(parts, "토큰 미집계")
	} else {
		parts = append(parts, fmt.Sprintf("토큰 %s(비캐시 %s)", humanTokens(b.Tokens.Total()), humanTokens(b.Tokens.NonCacheTotal())))
	}
	if n := len(b.ChildThreadIDs); n > 0 {
		parts = append(parts, fmt.Sprintf("하위 스레드 %d개", n))
	}
	if len(b.Models) > 0 {
		parts = append(parts, "모델 "+strings.Join(b.Models, ", "))
	}
	if top := topTools(b.Tools, 3); top != "" {
		parts = append(parts, "주요 도구 "+top)
	}
	if n := len(b.FilesTouched); n > 0 {
		parts = append(parts, fmt.Sprintf("파일 %d개 수정", n))
	}
	if b.GitBranch != "" {
		parts = append(parts, "브랜치 "+b.GitBranch)
	}
	if b.Errors > 0 {
		parts = append(parts, fmt.Sprintf("오류 %d건", b.Errors))
	}
	sb.WriteString(" · ")
	sb.WriteString(strings.Join(parts, " · "))
	return sb.String()
}

// DisplayDuration is the length shown next to minute-truncated clocks.
// It matches "HH:MM~HH:MM" instead of flooring leftover seconds.
func DisplayDuration(startTS, endTS int64, loc *time.Location) string {
	if loc == nil {
		loc = loadLocation(DefaultTimezone)
	}
	return humanDuration(clockDurationSec(time.Unix(startTS, 0).In(loc), time.Unix(endTS, 0).In(loc)))
}

// clockDurationSec is the difference of the minute-truncated local clocks,
// including a date change so a midnight crossing is not negative.
func clockDurationSec(start, end time.Time) int64 {
	s := time.Date(start.Year(), start.Month(), start.Day(), start.Hour(), start.Minute(), 0, 0, start.Location())
	e := time.Date(end.Year(), end.Month(), end.Day(), end.Hour(), end.Minute(), 0, 0, end.Location())
	sec := int64(e.Sub(s) / time.Second)
	if sec < 0 {
		return 0
	}
	return sec
}

func humanDuration(sec int64) string {
	if sec < 60 {
		return "1분 미만"
	}
	h, m := sec/3600, (sec%3600)/60
	switch {
	case h > 0 && m > 0:
		return fmt.Sprintf("%d시간 %d분", h, m)
	case h > 0:
		return fmt.Sprintf("%d시간", h)
	default:
		return fmt.Sprintf("%d분", m)
	}
}

func humanTokens(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func topTools(tools map[string]int, n int) string {
	if len(tools) == 0 {
		return ""
	}
	names := sortedKeys(tools)
	sort.SliceStable(names, func(i, j int) bool { return tools[names[i]] > tools[names[j]] })
	if len(names) > n {
		names = names[:n]
	}
	parts := make([]string, len(names))
	for i, k := range names {
		parts[i] = fmt.Sprintf("%s(%d)", k, tools[k])
	}
	return strings.Join(parts, ", ")
}

func filterBlocks(blocks []protocol.WorkBlock, project, q string) []protocol.WorkBlock {
	project = strings.TrimSpace(project)
	q = strings.ToLower(strings.TrimSpace(q))
	if project == "" && q == "" {
		return blocks
	}
	out := blocks[:0:0]
	for _, b := range blocks {
		if project != "" && !strings.EqualFold(b.Project, project) {
			continue
		}
		if q != "" && !matchesQuery(b, q) {
			continue
		}
		out = append(out, b)
	}
	return out
}

func matchesQuery(b protocol.WorkBlock, q string) bool {
	fields := []string{b.Project, b.Title, b.RuleSummary, b.LLMSummary, b.LLMNotes, b.RootThreadID,
		b.GitBranch, b.CollectorName, b.CollectorIP, b.Agent}
	fields = append(fields, b.Snippets...)
	fields = append(fields, b.FilesTouched...)
	fields = append(fields, b.Models...)
	for _, f := range fields {
		if strings.Contains(strings.ToLower(f), q) {
			return true
		}
	}
	return false
}
