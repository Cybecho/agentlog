package server

import (
	"context"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/Cybecho/agentlog/internal/blocks"
	"github.com/Cybecho/agentlog/pkg/protocol"
)

func (sv *service) metrics(ctx context.Context, p blocksParams, daysParam string) (protocol.MetricsResponse, error) {
	st, loc, err := sv.settings(ctx)
	if err != nil {
		return protocol.MetricsResponse{}, err
	}
	var from, to int64
	explicitRange := strings.TrimSpace(p.From) != "" || strings.TrimSpace(p.To) != ""
	if explicitRange {
		from, err = parseTimeParam(p.From, loc, false)
		if err != nil {
			return protocol.MetricsResponse{}, errBadRequest("from: " + err.Error())
		}
		to, err = parseTimeParam(p.To, loc, true)
		if err != nil {
			return protocol.MetricsResponse{}, errBadRequest("to: " + err.Error())
		}
		if to == 0 {
			to = sv.now().Unix() + 1
		}
		if from == 0 {
			from = to - 86400
		}
	} else {
		days := int64(14)
		if strings.TrimSpace(daysParam) != "" {
			days, err = parseInt64(strings.TrimSpace(daysParam))
			if err != nil || days < 1 || days > 180 {
				return protocol.MetricsResponse{}, errBadRequest("days must be an integer between 1 and 180")
			}
		}
		now := sv.now().In(loc)
		today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
		from = today.AddDate(0, 0, 1-int(days)).Unix()
		to = today.AddDate(0, 0, 1).Unix()
	}
	if from >= to {
		return protocol.MetricsResponse{}, errBadRequest("from must be before to")
	}
	if to-from > 180*86400 { // Permit a default calendar range crossing a DST fall-back.
		if explicitRange {
			return protocol.MetricsResponse{}, errBadRequest("range must not exceed 180 days")
		}
		f, t := time.Unix(from, 0).In(loc), time.Unix(to-1, 0).In(loc)
		fd := time.Date(f.Year(), f.Month(), f.Day(), 0, 0, 0, 0, time.UTC)
		td := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
		if td.Sub(fd) >= 180*24*time.Hour || to-from > 181*86400 {
			return protocol.MetricsResponse{}, errBadRequest("range must not exceed 180 days")
		}
	}
	gap, err := sv.idleGap(p.IdleGap, st)
	if err != nil {
		return protocol.MetricsResponse{}, err
	}
	result, err := sv.queryBlocks(ctx, blocks.Query{FromTS: from, ToTS: to, IdleGapMin: gap, Timezone: st.Timezone, CollectorID: strings.TrimSpace(p.Collector), Agent: strings.TrimSpace(p.Agent)}, false)
	if err != nil {
		return protocol.MetricsResponse{}, err
	}
	collectors, err := sv.repo.ListCollectors(ctx)
	if err != nil {
		return protocol.MetricsResponse{}, err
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
	return aggregateMetrics(from, to, st.Timezone, loc, result.Blocks, infos), nil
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
func aggregateMetrics(from, to int64, zone string, loc *time.Location, bs []protocol.WorkBlock, collectors []protocol.CollectorInfo) protocol.MetricsResponse {
	out := protocol.MetricsResponse{FromTS: from, ToTS: to, Timezone: zone, TotalBlocks: len(bs), DailyTrend: []protocol.DailyMetric{}, AgentEfficiency: []protocol.AgentMetric{}, InfraHourly: []protocol.InfraHourlyMetric{}, ProjectMetrics: []protocol.ProjectMetric{}}
	daily := map[string]*protocol.DailyMetric{}
	start := time.Unix(from, 0).In(loc)
	day := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, loc)
	for day.Unix() < to {
		d := protocol.DailyMetric{Date: day.Format("2006-01-02"), ByAgent: map[string]int64{}}
		out.DailyTrend = append(out.DailyTrend, d)
		day = day.AddDate(0, 0, 1)
	}
	out.Days = len(out.DailyTrend)
	for i := range out.DailyTrend {
		d := &out.DailyTrend[i]
		daily[d.Date] = d
	}
	agents := map[string]*protocol.AgentMetric{}
	infra := map[string]*protocol.InfraHourlyMetric{}
	projects := map[string]*protocol.ProjectMetric{}
	projectAgents := map[string]map[string]bool{}
	seconds := map[string]*[24]int64{}
	active := map[string]bool{}
	for _, c := range collectors {
		infra[c.ID] = &protocol.InfraHourlyMetric{CollectorID: c.ID, CollectorName: c.Name, CollectorColor: c.Color, CollectorIP: c.LastIP, Status: c.Status}
		seconds[c.ID] = &[24]int64{}
	}
	type point struct {
		ts    int64
		delta int
	}
	points := make([]point, 0, len(bs)*2)
	for _, b := range bs {
		dur := blockSeconds(b)
		out.TotalActiveSec += dur
		out.TotalTokens.Add(b.Tokens)
		out.TotalErrors += b.Errors
		out.AnomalyCount += len(b.Anomalies)
		active[b.CollectorID] = true
		tools := 0
		for _, v := range b.Tools {
			tools += v
		}
		out.TotalToolCalls += tools
		end := b.EndTS
		if end < b.StartTS+60 {
			end = b.StartTS + 60
		}
		points = append(points, point{b.StartTS, 1}, point{end, -1})
		d := daily[time.Unix(b.StartTS, 0).In(loc).Format("2006-01-02")]
		if d != nil {
			d.Blocks++
			d.ActiveSec += dur
			d.NonCacheTokens += b.Tokens.NonCacheTotal()
			d.CacheReadTokens += b.Tokens.CacheRead
			d.TotalTokens += b.Tokens.Total()
			d.ByAgent[b.Agent] += b.Tokens.Total()
		}
		a := agents[b.Agent]
		if a == nil {
			a = &protocol.AgentMetric{Agent: b.Agent}
			agents[b.Agent] = a
		}
		a.Blocks++
		a.ActiveSec += dur
		a.Tokens.Add(b.Tokens)
		a.ToolCalls += tools
		a.Errors += b.Errors
		in := infra[b.CollectorID]
		if in == nil {
			in = &protocol.InfraHourlyMetric{CollectorID: b.CollectorID, CollectorName: b.CollectorName, CollectorColor: b.CollectorColor, CollectorIP: b.CollectorIP}
			infra[b.CollectorID] = in
			seconds[b.CollectorID] = &[24]int64{}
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
			seconds[b.CollectorID][t.Hour()] += next - cursor
			cursor = next
		}
		name := blocks.ResolveProject(b.Project, b.FilesTouched)
		if name == "" {
			name = "(미지정)"
		}
		pr := projects[name]
		if pr == nil {
			pr = &protocol.ProjectMetric{Project: name}
			projects[name] = pr
			projectAgents[name] = map[string]bool{}
		}
		pr.Blocks++
		pr.ActiveSec += dur
		pr.Tokens.Add(b.Tokens)
		pr.ToolCalls += tools
		pr.Errors += b.Errors
		projectAgents[name][b.Agent] = true
	}
	out.ActiveCollectors = len(active)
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
	for _, a := range agents {
		a.CacheHitRate = knownCacheRate(a.Tokens)
		switch {
		case out.TotalTokens.Total() > 0:
			a.SharePct = float64(a.Tokens.Total()) / float64(out.TotalTokens.Total()) * 100
		case out.TotalActiveSec > 0:
			a.SharePct = float64(a.ActiveSec) / float64(out.TotalActiveSec) * 100
		case out.TotalBlocks > 0:
			a.SharePct = float64(a.Blocks) / float64(out.TotalBlocks) * 100
		}
		out.AgentEfficiency = append(out.AgentEfficiency, *a)
	}
	sort.Slice(out.AgentEfficiency, func(i, j int) bool {
		a, b := out.AgentEfficiency[i], out.AgentEfficiency[j]
		if a.SharePct == b.SharePct {
			return a.Agent < b.Agent
		}
		return a.SharePct > b.SharePct
	})
	for id, in := range infra {
		for h, s := range seconds[id] {
			in.HourlyMinutes[h] = int(s / 60)
		}
		out.InfraHourly = append(out.InfraHourly, *in)
	}
	sort.Slice(out.InfraHourly, func(i, j int) bool { return out.InfraHourly[i].CollectorID < out.InfraHourly[j].CollectorID })
	for name, p := range projects {
		for a := range projectAgents[name] {
			p.Agents = append(p.Agents, a)
		}
		sort.Strings(p.Agents)
		out.ProjectMetrics = append(out.ProjectMetrics, *p)
	}
	sort.Slice(out.ProjectMetrics, func(i, j int) bool {
		a, b := out.ProjectMetrics[i], out.ProjectMetrics[j]
		if a.Tokens.Total() == b.Tokens.Total() {
			return a.Project < b.Project
		}
		return a.Tokens.Total() > b.Tokens.Total()
	})
	if len(out.ProjectMetrics) > 30 {
		out.ProjectMetrics = out.ProjectMetrics[:30]
	}
	return out
}
