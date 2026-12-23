package server

import (
	"context"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/Cybecho/agentlog/internal/blocks"
	"github.com/Cybecho/agentlog/internal/store"
	"github.com/Cybecho/agentlog/pkg/protocol"
)

// metricsResult is the /metrics payload: protocol.MetricsResponse plus
// range metadata. Embedding keeps the JSON flat and backward compatible.
type metricsResult struct {
	protocol.MetricsResponse
	// Bucket is the granularity of daily_trend entries: day, week or month.
	// Each entry's date is the first day of the bucket inside the range.
	Bucket string `json:"bucket"`
	// AllTime is true when the range was requested with days=all or from=all.
	AllTime bool `json:"all_time"`
	// OpenBotModels lists which models OpenBot used, busiest first.
	OpenBotModels []openBotModel `json:"openbot_models"`
}

// metricsRange resolves from/to | days (incl. "all") into [from, to).
func (sv *service) metricsRange(ctx context.Context, p blocksParams, daysParam string, loc *time.Location) (from, to int64, all bool, err error) {
	explicitRange := strings.TrimSpace(p.From) != "" || strings.TrimSpace(p.To) != ""
	if explicitRange {
		all = isAllToken(p.From)
		rawFrom, err := sv.expandFrom(ctx, p.From, loc)
		if err != nil {
			return 0, 0, false, err
		}
		if from, err = parseTimeParam(rawFrom, loc, false); err != nil {
			return 0, 0, false, errBadRequest("from: " + err.Error())
		}
		if to, err = parseTimeParam(p.To, loc, true); err != nil {
			return 0, 0, false, errBadRequest("to: " + err.Error())
		}
		if to == 0 {
			to = sv.now().Unix() + 1
		}
		if from == 0 {
			from = to - 86400
		}
	} else {
		days, isAll, err := parseDaysParam(daysParam, 14)
		if err != nil {
			return 0, 0, false, err
		}
		all = isAll
		if from, to, err = sv.daysRange(ctx, days, isAll, loc); err != nil {
			return 0, 0, false, err
		}
	}
	if from >= to {
		return 0, 0, false, errBadRequest("from must be before to")
	}
	return from, to, all, nil
}

func (sv *service) metrics(ctx context.Context, p blocksParams, daysParam, bucketParam string) (metricsResult, error) {
	st, loc, err := sv.settings(ctx)
	if err != nil {
		return metricsResult{}, err
	}
	from, to, all, err := sv.metricsRange(ctx, p, daysParam, loc)
	if err != nil {
		return metricsResult{}, err
	}
	bucket, err := resolveBucket(bucketParam, calendarDays(from, to, loc))
	if err != nil {
		return metricsResult{}, err
	}
	gap, err := sv.idleGap(p.IdleGap, st)
	if err != nil {
		return metricsResult{}, err
	}
	collectors, err := sv.repo.ListCollectors(ctx)
	if err != nil {
		return metricsResult{}, err
	}
	infos := make([]protocol.CollectorInfo, 0, len(collectors))
	for _, c := range collectors {
		if strings.TrimSpace(p.Collector) != "" && c.ID != strings.TrimSpace(p.Collector) {
			continue
		}
		name := c.Name
		if name == "" {
			name = c.Hostname
		}
		infos = append(infos, protocol.CollectorInfo{ID: c.ID, Name: name, Color: c.Color, LastIP: c.LastIP, Status: collectorStatus(c, st, sv.now().Unix())})
	}
	q := blocks.Query{FromTS: from, ToTS: to, IdleGapMin: gap, Timezone: st.Timezone, CollectorID: strings.TrimSpace(p.Collector), Agent: strings.TrimSpace(p.Agent)}
	acc := newMetricsAccumulator(from, to, st.Timezone, loc, bucket, infos)
	if err := sv.forEachBlockChunk(ctx, q, loc, func(bs []protocol.WorkBlock) { acc.add(bs) }); err != nil {
		return metricsResult{}, err
	}
	usage, err := sv.repo.GatewayModelUsage(ctx, "openbot", store.EventFilter{FromTS: from, ToTS: to, CollectorID: q.CollectorID, Agent: q.Agent})
	if err != nil {
		return metricsResult{}, err
	}
	return metricsResult{MetricsResponse: acc.finish(), Bucket: bucket, AllTime: all, OpenBotModels: openBotModels(usage)}, nil
}

// Long ranges are computed in chunks. Blocks never cross local midnight (the
// engine splits them by local day), so chunking at local midnights yields the
// same blocks while keeping only one chunk of events and blocks in memory.
// Ranges up to chunkThresholdDays run as a single engine pass, so their
// results (including per-query anomaly baselines such as token_spike) are
// unchanged; longer ranges use per-chunk (monthly) baselines.
const (
	metricsChunkDays   = 31
	chunkThresholdDays = autoDayMaxDays
)

// collectBlocks returns the decorated blocks for q, computing long ranges in
// chunks (see forEachBlockChunk) to bound peak memory.
func (sv *service) collectBlocks(ctx context.Context, q blocks.Query, loc *time.Location) ([]protocol.WorkBlock, error) {
	var out []protocol.WorkBlock
	err := sv.forEachBlockChunk(ctx, q, loc, func(bs []protocol.WorkBlock) { out = append(out, bs...) })
	return out, err
}

// isLongRange reports whether q must be computed in chunks (and not cached
// as one response).
func isLongRange(q blocks.Query, loc *time.Location) bool {
	return calendarDays(q.FromTS, q.ToTS, loc) > chunkThresholdDays
}

// collectBlocksResponse is queryBlocks for any range: long ranges are
// computed chunk by chunk (uncached) and merged into one response.
func (sv *service) collectBlocksResponse(ctx context.Context, q blocks.Query, loc *time.Location) (protocol.BlocksResponse, error) {
	if !isLongRange(q, loc) {
		return sv.queryBlocks(ctx, q, false)
	}
	out := protocol.BlocksResponse{FromTS: q.FromTS, ToTS: q.ToTS, IdleGapMin: q.IdleGapMin, Timezone: q.Timezone,
		TokensByAgent: map[string]protocol.TokenUsage{}, Anomalies: []protocol.WorkBlock{}, Blocks: []protocol.WorkBlock{}}
	err := sv.forEachChunk(ctx, q, loc, func(res protocol.BlocksResponse) {
		if res.IdleGapMin > 0 {
			out.IdleGapMin = res.IdleGapMin
		}
		if res.Timezone != "" {
			out.Timezone = res.Timezone
		}
		out.TotalTokens.Add(res.TotalTokens)
		for agent, t := range res.TokensByAgent {
			cur := out.TokensByAgent[agent]
			cur.Add(t)
			out.TokensByAgent[agent] = cur
		}
		out.Blocks = append(out.Blocks, res.Blocks...)
		out.Anomalies = append(out.Anomalies, res.Anomalies...)
	})
	if err != nil {
		return protocol.BlocksResponse{}, err
	}
	return out, nil
}

// forEachBlockChunk computes blocks for q and passes them to fn in time
// order: in one pass for ranges up to chunkThresholdDays, otherwise in
// consecutive local-midnight aligned chunks of metricsChunkDays.
func (sv *service) forEachBlockChunk(ctx context.Context, q blocks.Query, loc *time.Location, fn func([]protocol.WorkBlock)) error {
	return sv.forEachChunk(ctx, q, loc, func(res protocol.BlocksResponse) { fn(res.Blocks) })
}

// forEachChunk is forEachBlockChunk with each chunk's full decorated response.
func (sv *service) forEachChunk(ctx context.Context, q blocks.Query, loc *time.Location, fn func(protocol.BlocksResponse)) error {
	if !isLongRange(q, loc) {
		res, err := sv.queryBlocks(ctx, q, false)
		if err != nil {
			return err
		}
		fn(res)
		return nil
	}
	end := q.ToTS
	for start := q.FromTS; start < end; {
		next := localMidnight(time.Unix(start, 0), loc).AddDate(0, 0, metricsChunkDays).Unix()
		if next <= start { // pathological zone data; never loop forever
			next = start + metricsChunkDays*86400
		}
		if next > end {
			next = end
		}
		cq := q
		cq.FromTS, cq.ToTS = start, next
		res, err := sv.queryBlocks(ctx, cq, false)
		if err != nil {
			return err
		}
		fn(res)
		if err := ctx.Err(); err != nil {
			return err
		}
		start = next
	}
	return nil
}

func cacheRate(t protocol.TokenUsage) float64 {
	d := t.Input + t.CacheRead + t.CacheWrite
	if d <= 0 {
		return 0
	}
	return math.Round(float64(t.CacheRead)/float64(d)*1000) / 10
}

// knownCacheRate is -1 when the agent reported no token telemetry, so the UI
// can show "-" instead of a misleading 0% cache hit.
func knownCacheRate(t protocol.TokenUsage) float64 {
	if t.Total() <= 0 {
		return -1
	}
	return cacheRate(t)
}

// blockSeconds is the shared active-time definition (blocks.ActiveSec):
// sub-minute blocks count as one minute on every page.
func blockSeconds(b protocol.WorkBlock) int64 {
	return blocks.ActiveSec(b.DurationSec)
}

// aggregateMetrics aggregates one slice of blocks with daily buckets.
func aggregateMetrics(from, to int64, zone string, loc *time.Location, bs []protocol.WorkBlock, collectors []protocol.CollectorInfo) protocol.MetricsResponse {
	acc := newMetricsAccumulator(from, to, zone, loc, bucketDay, collectors)
	acc.add(bs)
	return acc.finish()
}

type metricPoint struct {
	ts    int64
	delta int
}

// metricsAccumulator aggregates blocks incrementally so long ranges can be
// processed chunk by chunk without holding every block in memory.
type metricsAccumulator struct {
	out           protocol.MetricsResponse
	loc           *time.Location
	dayIndex      map[string]int // local date -> daily_trend bucket index
	agents        map[string]*protocol.AgentMetric
	infra         map[string]*protocol.InfraHourlyMetric
	projects      map[string]*protocol.ProjectMetric
	projectAgents map[string]map[string]bool
	seconds       map[string]*[24]int64
	active        map[string]bool
	points        []metricPoint
}

func newMetricsAccumulator(from, to int64, zone string, loc *time.Location, bucket string, collectors []protocol.CollectorInfo) *metricsAccumulator {
	a := &metricsAccumulator{
		out: protocol.MetricsResponse{FromTS: from, ToTS: to, Timezone: zone, DailyTrend: []protocol.DailyMetric{},
			AgentEfficiency: []protocol.AgentMetric{}, InfraHourly: []protocol.InfraHourlyMetric{}, ProjectMetrics: []protocol.ProjectMetric{}},
		loc:           loc,
		dayIndex:      map[string]int{},
		agents:        map[string]*protocol.AgentMetric{},
		infra:         map[string]*protocol.InfraHourlyMetric{},
		projects:      map[string]*protocol.ProjectMetric{},
		projectAgents: map[string]map[string]bool{},
		seconds:       map[string]*[24]int64{},
		active:        map[string]bool{},
	}
	day := localMidnight(time.Unix(from, 0), loc)
	var cur time.Time
	for day.Unix() < to {
		if bs := bucketStart(day, bucket); len(a.out.DailyTrend) == 0 || !bs.Equal(cur) {
			cur = bs
			a.out.DailyTrend = append(a.out.DailyTrend, protocol.DailyMetric{Date: day.Format("2006-01-02"), ByAgent: map[string]int64{}})
		}
		a.dayIndex[day.Format("2006-01-02")] = len(a.out.DailyTrend) - 1
		a.out.Days++
		day = day.AddDate(0, 0, 1)
	}
	for _, c := range collectors {
		a.infra[c.ID] = &protocol.InfraHourlyMetric{CollectorID: c.ID, CollectorName: c.Name, CollectorColor: c.Color, CollectorIP: c.LastIP, Status: c.Status}
		a.seconds[c.ID] = &[24]int64{}
	}
	return a
}

func (a *metricsAccumulator) add(bs []protocol.WorkBlock) {
	out, loc := &a.out, a.loc
	out.TotalBlocks += len(bs)
	for _, b := range bs {
		dur := blockSeconds(b)
		out.TotalActiveSec += dur
		out.TotalTokens.Add(b.Tokens)
		out.TotalErrors += b.Errors
		out.AnomalyCount += len(b.Anomalies)
		a.active[b.CollectorID] = true
		tools := 0
		for _, v := range b.Tools {
			tools += v
		}
		out.TotalToolCalls += tools
		end := b.EndTS
		if end < b.StartTS+60 {
			end = b.StartTS + 60
		}
		a.points = append(a.points, metricPoint{b.StartTS, 1}, metricPoint{end, -1})
		if i, ok := a.dayIndex[time.Unix(b.StartTS, 0).In(loc).Format("2006-01-02")]; ok {
			d := &out.DailyTrend[i]
			d.Blocks++
			d.ActiveSec += dur
			d.NonCacheTokens += b.Tokens.NonCacheTotal()
			d.CacheReadTokens += b.Tokens.CacheRead
			d.TotalTokens += b.Tokens.Total()
			d.ByAgent[b.Agent] += b.Tokens.Total()
		}
		am := a.agents[b.Agent]
		if am == nil {
			am = &protocol.AgentMetric{Agent: b.Agent}
			a.agents[b.Agent] = am
		}
		am.Blocks++
		am.ActiveSec += dur
		am.Tokens.Add(b.Tokens)
		am.ToolCalls += tools
		am.Errors += b.Errors
		in := a.infra[b.CollectorID]
		if in == nil {
			in = &protocol.InfraHourlyMetric{CollectorID: b.CollectorID, CollectorName: b.CollectorName, CollectorColor: b.CollectorColor, CollectorIP: b.CollectorIP}
			a.infra[b.CollectorID] = in
			a.seconds[b.CollectorID] = &[24]int64{}
		}
		in.Blocks++
		in.ActiveSec += dur
		in.Tokens.Add(b.Tokens)
		in.HourlyEvents[time.Unix(b.StartTS, 0).In(loc).Hour()] += b.EventCount
		for cursor := b.StartTS; cursor < end; {
			t := time.Unix(cursor, 0).In(loc)
			next := cursor + int64(3600-t.Minute()*60-t.Second())
			if next > end {
				next = end
			}
			a.seconds[b.CollectorID][t.Hour()] += next - cursor
			cursor = next
		}
		name := blocks.ResolveProject(b.Project, b.FilesTouched)
		if name == "" {
			name = "(미지정)"
		}
		pr := a.projects[name]
		if pr == nil {
			pr = &protocol.ProjectMetric{Project: name}
			a.projects[name] = pr
			a.projectAgents[name] = map[string]bool{}
		}
		pr.Blocks++
		pr.ActiveSec += dur
		pr.Tokens.Add(b.Tokens)
		pr.ToolCalls += tools
		pr.Errors += b.Errors
		a.projectAgents[name][b.Agent] = true
	}
}

func (a *metricsAccumulator) finish() protocol.MetricsResponse {
	out := a.out
	out.ActiveCollectors = len(a.active)
	if out.TotalBlocks > 0 {
		out.AvgBlockDurationSec = out.TotalActiveSec / int64(out.TotalBlocks)
	}
	out.CacheSavedTokens = out.TotalTokens.CacheRead
	out.CacheHitRate = knownCacheRate(out.TotalTokens)
	if out.TotalToolCalls > 0 {
		out.ToolSuccessRate = math.Max(0, float64(out.TotalToolCalls-out.TotalErrors)/float64(out.TotalToolCalls)*100)
	} else {
		// No tool telemetry: 100% or 0% would be a false reading.
		out.ToolSuccessRate = -1
	}
	points := a.points
	sort.Slice(points, func(i, j int) bool {
		if points[i].ts == points[j].ts {
			return points[i].delta < points[j].delta
		}
		return points[i].ts < points[j].ts
	})
	current := 0
	for _, p := range points {
		current += p.delta
		if current > out.ParallelismPeak {
			out.ParallelismPeak = current
		}
	}
	for _, am := range a.agents {
		am.CacheHitRate = knownCacheRate(am.Tokens)
		switch {
		case out.TotalTokens.Total() > 0:
			am.SharePct = float64(am.Tokens.Total()) / float64(out.TotalTokens.Total()) * 100
		case out.TotalActiveSec > 0:
			am.SharePct = float64(am.ActiveSec) / float64(out.TotalActiveSec) * 100
		case out.TotalBlocks > 0:
			am.SharePct = float64(am.Blocks) / float64(out.TotalBlocks) * 100
		}
		out.AgentEfficiency = append(out.AgentEfficiency, *am)
	}
	sort.Slice(out.AgentEfficiency, func(i, j int) bool {
		x, y := out.AgentEfficiency[i], out.AgentEfficiency[j]
		if x.SharePct == y.SharePct {
			return x.Agent < y.Agent
		}
		return x.SharePct > y.SharePct
	})
	for id, in := range a.infra {
		for h, s := range a.seconds[id] {
			in.HourlyMinutes[h] = int(s / 60)
		}
		out.InfraHourly = append(out.InfraHourly, *in)
	}
	sort.Slice(out.InfraHourly, func(i, j int) bool { return out.InfraHourly[i].CollectorID < out.InfraHourly[j].CollectorID })
	for name, p := range a.projects {
		for ag := range a.projectAgents[name] {
			p.Agents = append(p.Agents, ag)
		}
		sort.Strings(p.Agents)
		out.ProjectMetrics = append(out.ProjectMetrics, *p)
	}
	sort.Slice(out.ProjectMetrics, func(i, j int) bool {
		x, y := out.ProjectMetrics[i], out.ProjectMetrics[j]
		if x.Tokens.Total() == y.Tokens.Total() {
			return x.Project < y.Project
		}
		return x.Tokens.Total() > y.Tokens.Total()
	})
	if len(out.ProjectMetrics) > 30 {
		out.ProjectMetrics = out.ProjectMetrics[:30]
	}
	return out
}
