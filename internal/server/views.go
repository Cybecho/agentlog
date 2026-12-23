package server

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Cybecho/agentlog/internal/blocks"
	"github.com/Cybecho/agentlog/internal/store"
	"github.com/Cybecho/agentlog/pkg/protocol"
)

// View endpoint limits and defaults.
const (
	viewTimelineDays       = 1  // Infra Gantt defaults to today
	viewProjectsDays       = 30 // Project explorer defaults to the last 30 days
	folderTreeMaxDepth     = 5  // levels kept in the folder tree (after root compression)
	folderTreeMaxChildren  = 50 // nodes kept per tree level
	folderSegmentsCap      = 16 // bound on path segments considered per folder
	projectTopFoldersLimit = 8
	// longRangeProjectBlocks caps each project's blocks list (most recent
	// first kept) for ranges longer than chunkThresholdDays so all-time
	// responses stay bounded; block_count and the totals remain exact.
	longRangeProjectBlocks = 60
	unspecifiedProject     = "(미지정)"
)

type viewKind string

const (
	viewTimeline viewKind = "timeline"
	viewProjects viewKind = "projects"
)

// viewParams are the query parameters shared by the /views/* endpoints.
type viewParams struct {
	blocksParams
	Date, Days, Merge string
}

// genericDirs are wrapper directories skipped when inferring a project name
// from file paths, as long as a more specific child directory follows.
var genericDirs = map[string]bool{
	"sbu": true, "src": true, "work": true, "workspace": true, "workspaces": true,
	"projects": true, "project": true, "repos": true, "repo": true, "code": true,
	"git": true, "github": true, "dev": true, "documents": true, "desktop": true,
	"downloads": true, "home": true, "users": true, "opt": true, "srv": true,
	"mnt": true, "tmp": true, "var": true, "data": true,
}

// ---------------------------------------------------------------- params

func parseMergeParam(v string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	}
	return false, errBadRequest("merge_projects must be true or false")
}

// resolveViewRange turns date | from/to | days into [from, to). Precedence is
// date, then from/to, then days, then the per-view default (defaultDays ending
// tomorrow midnight). live reports a range anchored to the current instant
// (from without to), which must not be cached. There is no maximum range;
// days=all and from=all start at allFrom() (the earliest data day).
func resolveViewRange(p viewParams, defaultDays int, loc *time.Location, now time.Time, allFrom func() (int64, error)) (from, to int64, live bool, err error) {
	date := strings.TrimSpace(p.Date)
	rawFrom, rawTo := strings.TrimSpace(p.From), strings.TrimSpace(p.To)
	switch {
	case date != "":
		day, perr := time.ParseInLocation("2006-01-02", date, loc)
		if perr != nil {
			return 0, 0, false, errBadRequest("date must be YYYY-MM-DD")
		}
		from, to = day.Unix(), day.AddDate(0, 0, 1).Unix()
	case rawFrom != "" || rawTo != "":
		if isAllToken(rawFrom) {
			if from, err = allFrom(); err != nil {
				return 0, 0, false, err
			}
		} else if from, err = parseTimeParam(rawFrom, loc, false); err != nil {
			return 0, 0, false, errBadRequest("from: " + err.Error())
		}
		if to, err = parseTimeParam(rawTo, loc, true); err != nil {
			return 0, 0, false, errBadRequest("to: " + err.Error())
		}
		if to == 0 {
			to, live = now.Unix()+1, true
		}
		if from == 0 {
			from = to - 86400
		}
	default:
		days, all, derr := parseDaysParam(p.Days, int64(defaultDays))
		if derr != nil {
			return 0, 0, false, derr
		}
		today := localMidnight(now, loc)
		to = today.AddDate(0, 0, 1).Unix()
		if all {
			if from, err = allFrom(); err != nil {
				return 0, 0, false, err
			}
		} else {
			from = today.AddDate(0, 0, 1-int(days)).Unix()
		}
	}
	if from >= to {
		return 0, 0, false, errBadRequest("from must be before to")
	}
	return from, to, live, nil
}

// ---------------------------------------------------------------- service

// projectsResult is the /views/projects payload with range metadata.
type projectsResult struct {
	protocol.ProjectsExplorerResponse
	// ProjectBlocksLimit is 0 when every project's blocks list is complete;
	// otherwise each list holds at most this many most recent blocks
	// (compare len(blocks) with block_count).
	ProjectBlocksLimit int `json:"project_blocks_limit"`
}

// viewJSON serves GET /views/timeline and /views/projects through the
// response cache. Keys use the resolved bounds, so "today" rolls over
// naturally; ranges anchored to now bypass the cache like /metrics.
func (sv *service) viewJSON(ctx context.Context, kind viewKind, p viewParams) (*jsonBody, error) {
	st, loc, err := sv.settings(ctx)
	if err != nil {
		return nil, err
	}
	merge, err := parseMergeParam(p.Merge)
	if err != nil {
		return nil, err
	}
	defaultDays := viewProjectsDays
	if kind == viewTimeline {
		defaultDays = viewTimelineDays
	}
	from, to, live, err := resolveViewRange(p, defaultDays, loc, sv.now(), func() (int64, error) { return sv.allTimeFrom(ctx, loc) })
	if err != nil {
		return nil, err
	}
	gap, err := sv.idleGap(p.IdleGap, st)
	if err != nil {
		return nil, err
	}
	// Project filtering happens after normalization (quotes, inferred names),
	// so the engine only receives the collector/agent/q filters.
	q := blocks.Query{FromTS: from, ToTS: to, IdleGapMin: gap, Timezone: st.Timezone,
		CollectorID: strings.TrimSpace(p.Collector), Agent: strings.TrimSpace(p.Agent), Q: strings.TrimSpace(p.Q)}
	project := strings.TrimSpace(p.Project)
	compute := func() (any, error) {
		var res protocol.BlocksResponse
		var err error
		switch {
		case calendarDays(q.FromTS, q.ToTS, loc) > chunkThresholdDays:
			res.Blocks, err = sv.collectBlocks(ctx, q, loc)
		case live:
			res, err = sv.queryBlocks(ctx, q, false)
		default:
			res, err = sv.computeBlocks(ctx, q)
		}
		if err != nil {
			return nil, err
		}
		cols, err := sv.repo.ListCollectors(ctx)
		if err != nil {
			return nil, err
		}
		vd := prepareView(res.Blocks, cols, st, sv.now().Unix(), project)
		if kind == viewTimeline {
			return newJSONBody(buildTimeline(vd, from, to, st.Timezone, gap, merge, q.CollectorID))
		}
		res2 := projectsResult{ProjectsExplorerResponse: buildProjectsExplorer(vd, from, to, st.Timezone, merge)}
		if calendarDays(from, to, loc) > chunkThresholdDays {
			res2.ProjectBlocksLimit = longRangeProjectBlocks
			for i := range res2.Projects {
				if bs := res2.Projects[i].Blocks; len(bs) > longRangeProjectBlocks {
					res2.Projects[i].Blocks = bs[len(bs)-longRangeProjectBlocks:] // sorted by start
				}
			}
		}
		return newJSONBody(res2)
	}
	if live {
		v, err := compute()
		if err != nil {
			return nil, err
		}
		return v.(*jsonBody), nil
	}
	key := fmt.Sprintf("view.%s|%d|%d|%q|%d|%q|%q|%q|%q|%t", kind, from, to, st.Timezone, gap,
		q.CollectorID, q.Agent, strings.ToLower(project), strings.ToLower(q.Q), merge)
	v, err := sv.cached(key, sv.blockViewTTL(), compute)
	if err != nil {
		return nil, err
	}
	return v.(*jsonBody), nil
}

// ---------------------------------------------------------------- normalization

// cleanProject trims whitespace and stray surrounding quotes (legacy values
// such as `sbu"`).
func cleanProject(s string) string {
	return strings.Trim(s, " \t\r\n\"'`")
}

// normalizePath canonicalizes a file path: forward slashes, no duplicate or
// trailing slashes, and home directories (/home/<u>, /Users/<u>, /root,
// C:/Users/<u>) folded into "~" so the same repo lines up across machines.
func normalizePath(p string) string {
	p = blocks.CleanFilePath(p)
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	for strings.Contains(p, "//") {
		p = strings.ReplaceAll(p, "//", "/")
	}
	p = strings.TrimPrefix(p, "./")
	if len(p) > 1 {
		p = strings.TrimRight(p, "/")
	}
	if p == "" {
		return ""
	}
	segs := strings.Split(p, "/")
	switch {
	case p == "/root" || strings.HasPrefix(p, "/root/"):
		return "~" + strings.TrimPrefix(p, "/root")
	case len(segs) >= 3 && segs[0] == "" && (segs[1] == "home" || segs[1] == "Users") && segs[2] != "":
		return strings.Join(append([]string{"~"}, segs[3:]...), "/")
	case len(segs) >= 3 && isDrive(segs[0]) && strings.EqualFold(segs[1], "Users") && segs[2] != "":
		return strings.Join(append([]string{"~"}, segs[3:]...), "/")
	}
	return p
}

func isDrive(s string) bool {
	return len(s) == 2 && s[1] == ':' && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z'))
}

// folderOf returns the normalized parent directory of a touched path, or ""
// when the path has no meaningful directory.
func folderOf(file string) string {
	p := normalizePath(file)
	if p == "" || p == "/" || p == "~" {
		return ""
	}
	i := strings.LastIndex(p, "/")
	switch {
	case i < 0:
		return ""
	case i == 0:
		return "" // file directly under "/"
	}
	return p[:i]
}

// extractFolders returns the unique, sorted parent folders of files.
func extractFolders(files []string) []string {
	seen := map[string]bool{}
	for _, f := range files {
		if d := folderOf(f); d != "" {
			seen[d] = true
		}
	}
	out := make([]string, 0, len(seen))
	for d := range seen {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

// folderSegments splits a normalized folder into tree segments together with
// the cumulative path of each segment.
func folderSegments(folder string) (names, paths []string) {
	abs := strings.HasPrefix(folder, "/")
	cur := ""
	for i, seg := range strings.Split(strings.TrimPrefix(folder, "/"), "/") {
		if seg == "" {
			continue
		}
		if i == 0 && abs {
			cur = "/" + seg
		} else if cur == "" {
			cur = seg
		} else {
			cur += "/" + seg
		}
		names = append(names, seg)
		paths = append(paths, cur)
		if len(names) >= folderSegmentsCap {
			break
		}
	}
	return names, paths
}

// inferProjectFromFiles votes on the first meaningful directory below the
// home/root of each absolute path. Relative paths are ignored: their first
// segment is usually a sub-directory of the repo, not the repo itself.
func inferProjectFromFiles(files []string) string {
	counts := map[string]int{}
	var order []string
	for _, f := range files {
		dir := folderOf(f)
		if dir == "" {
			continue
		}
		var segs []string
		switch {
		case strings.HasPrefix(dir, "~/"):
			segs = strings.Split(dir[2:], "/")
		case strings.HasPrefix(dir, "/"):
			segs = strings.Split(dir[1:], "/")
		default:
			parts := strings.Split(dir, "/")
			if !isDrive(parts[0]) || len(parts) < 2 {
				continue
			}
			segs = parts[1:]
		}
		cand := ""
		for i, s := range segs {
			if s == "" {
				continue
			}
			generic := genericDirs[strings.ToLower(s)] || strings.HasPrefix(s, ".")
			if generic && i < len(segs)-1 {
				continue
			}
			cand = s
			break
		}
		if cand == "" {
			continue
		}
		if counts[cand] == 0 {
			order = append(order, cand)
		}
		counts[cand]++
	}
	best := ""
	for _, c := range order {
		if best == "" || counts[c] > counts[best] {
			best = c
		}
	}
	return best
}

// normalizeProject returns the cleaned project name of b, inferring it from
// touched files when missing, or unspecifiedProject.
func normalizeProject(b protocol.WorkBlock) string {
	p := blocks.ResolveProject(cleanProject(b.Project), b.FilesTouched)
	if p == "" {
		return unspecifiedProject
	}
	return p
}

// ---------------------------------------------------------------- aggregation

type viewBlock struct {
	b       protocol.WorkBlock // Project rewritten to the canonical display name
	key     string             // lower-cased normalized project
	sec     int64
	files   []string // normalized, unique
	folders []string // normalized, unique parent folders
}

type viewData struct {
	blocks   []viewBlock
	cols     []store.Collector
	refs     map[string]protocol.InfraRef
	statuses map[string]string
}

// prepareView normalizes projects/files once and resolves canonical project
// casing and collector display metadata shared by both views.
func prepareView(bs []protocol.WorkBlock, cols []store.Collector, st protocol.ServerSettings, now int64, projectFilter string) viewData {
	vd := viewData{cols: cols, refs: map[string]protocol.InfraRef{}, statuses: map[string]string{}}
	for _, c := range cols {
		name := c.Name
		if name == "" {
			name = c.Hostname
		}
		status := collectorStatus(c, st, now)
		vd.statuses[c.ID] = status
		vd.refs[c.ID] = protocol.InfraRef{CollectorID: c.ID, CollectorName: name, CollectorColor: c.Color, CollectorIP: c.LastIP, OS: c.OS, Status: status}
	}
	filterKey := strings.ToLower(cleanProject(projectFilter))
	variants := map[string]map[string]int{}
	for _, b := range bs {
		name := normalizeProject(b)
		key := strings.ToLower(name)
		if filterKey != "" && key != filterKey {
			continue
		}
		if variants[key] == nil {
			variants[key] = map[string]int{}
		}
		variants[key][name]++
		if _, ok := vd.refs[b.CollectorID]; !ok {
			vd.refs[b.CollectorID] = protocol.InfraRef{CollectorID: b.CollectorID, CollectorName: b.CollectorName, CollectorColor: b.CollectorColor, CollectorIP: b.CollectorIP}
		}
		files := map[string]bool{}
		for _, f := range b.FilesTouched {
			if n := normalizePath(f); n != "" {
				files[n] = true
			}
		}
		vb := viewBlock{b: b, key: key, sec: blockSeconds(b), folders: extractFolders(b.FilesTouched)}
		for f := range files {
			vb.files = append(vb.files, f)
		}
		sort.Strings(vb.files)
		vd.blocks = append(vd.blocks, vb)
	}
	display := make(map[string]string, len(variants))
	for key, vs := range variants {
		display[key] = canonicalCasing(vs)
	}
	for i := range vd.blocks {
		vb := &vd.blocks[i]
		if d := display[vb.key]; d != unspecifiedProject {
			vb.b.Project = d
		} else {
			vb.b.Project = ""
		}
	}
	return vd
}

// canonicalCasing prefers variants with upper-case letters ("AgentLog" over
// "agentlog"), then the most frequent, then the lexicographically smallest.
func canonicalCasing(vs map[string]int) string {
	best := ""
	for v, n := range vs {
		if best == "" {
			best = v
			continue
		}
		hu, bu := v != strings.ToLower(v), best != strings.ToLower(best)
		switch {
		case hu != bu:
			if hu {
				best = v
			}
		case n != vs[best]:
			if n > vs[best] {
				best = v
			}
		case v < best:
			best = v
		}
	}
	return best
}

func displayProject(vb viewBlock) string {
	if vb.b.Project == "" {
		return unspecifiedProject
	}
	return vb.b.Project
}

func toolCalls(b protocol.WorkBlock) int {
	n := 0
	for _, v := range b.Tools {
		n += v
	}
	return n
}

// parallelPeak is the sweep-line maximum of concurrently open blocks, with
// the same 60s minimum width as aggregateMetrics.
func parallelPeak(bs []protocol.WorkBlock) int {
	type point struct {
		ts    int64
		delta int
	}
	points := make([]point, 0, len(bs)*2)
	for _, b := range bs {
		end := b.EndTS
		if end < b.StartTS+60 {
			end = b.StartTS + 60
		}
		points = append(points, point{b.StartTS, 1}, point{end, -1})
	}
	sort.Slice(points, func(i, j int) bool {
		if points[i].ts == points[j].ts {
			return points[i].delta < points[j].delta
		}
		return points[i].ts < points[j].ts
	})
	peak, cur := 0, 0
	for _, p := range points {
		cur += p.delta
		if cur > peak {
			peak = cur
		}
	}
	return peak
}

func sortBlocksByStart(bs []protocol.WorkBlock) {
	sort.Slice(bs, func(i, j int) bool {
		if bs[i].StartTS == bs[j].StartTS {
			return bs[i].BlockID < bs[j].BlockID
		}
		return bs[i].StartTS < bs[j].StartTS
	})
}

func sortedSet(m map[string]bool) []string {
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

// infraRefs orders collectors by activity so the primary host comes first.
func infraRefs(sec map[string]int64, refs map[string]protocol.InfraRef) []protocol.InfraRef {
	if len(sec) == 0 {
		return nil
	}
	out := make([]protocol.InfraRef, 0, len(sec))
	for id := range sec {
		r, ok := refs[id]
		if !ok {
			r = protocol.InfraRef{CollectorID: id}
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if sec[a.CollectorID] != sec[b.CollectorID] {
			return sec[a.CollectorID] > sec[b.CollectorID]
		}
		if a.CollectorName != b.CollectorName {
			return a.CollectorName < b.CollectorName
		}
		return a.CollectorID < b.CollectorID
	})
	return out
}

// folderAcc accumulates per-folder activity; blocks are counted once per
// folder by construction, files are distinct paths.
type folderAcc struct {
	name, path string
	blocks     int
	files      map[string]bool
	sec        int64
	tokens     int64
	colSec     map[string]int64
	agents     map[string]bool
	children   map[string]*folderAcc
}

func newFolderAcc(name, path string) *folderAcc {
	return &folderAcc{name: name, path: path, files: map[string]bool{}, colSec: map[string]int64{}, agents: map[string]bool{}}
}

func (f *folderAcc) addBlock(vb viewBlock) {
	f.blocks++
	f.sec += vb.sec
	f.tokens += vb.b.Tokens.Total()
	f.colSec[vb.b.CollectorID] += vb.sec
	f.agents[vb.b.Agent] = true
}

func (f *folderAcc) stat(refs map[string]protocol.InfraRef) protocol.FolderStat {
	return protocol.FolderStat{Path: f.path, Blocks: f.blocks, Files: len(f.files), ActiveSec: f.sec, Tokens: f.tokens,
		Collectors: infraRefs(f.colSec, refs), Agents: sortedSet(f.agents)}
}

// addFolderStats records vb in the exact (leaf) folders it touched.
func addFolderStats(dst map[string]*folderAcc, vb viewBlock) {
	for _, d := range vb.folders {
		f := dst[d]
		if f == nil {
			f = newFolderAcc(d, d)
			dst[d] = f
		}
		f.addBlock(vb)
	}
	for _, file := range vb.files {
		if f := dst[folderOf(file)]; f != nil {
			f.files[file] = true
		}
	}
}

func topFolders(m map[string]*folderAcc, refs map[string]protocol.InfraRef, limit int) []protocol.FolderStat {
	if len(m) == 0 {
		return nil
	}
	out := make([]protocol.FolderStat, 0, len(m))
	for _, f := range m {
		out = append(out, f.stat(refs))
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		switch {
		case a.ActiveSec != b.ActiveSec:
			return a.ActiveSec > b.ActiveSec
		case a.Files != b.Files:
			return a.Files > b.Files
		case a.Blocks != b.Blocks:
			return a.Blocks > b.Blocks
		}
		return a.Path < b.Path
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

type projectAcc struct {
	sum     protocol.ProjectSummary
	colSec  map[string]int64
	agents  map[string]bool
	folders map[string]*folderAcc
}

// groupProjects aggregates blocks per project: merged case-insensitively
// across machines, or split per collector when merge is false.
func groupProjects(vd viewData, merge bool) []protocol.ProjectSummary {
	accs := map[string]*projectAcc{}
	for _, vb := range vd.blocks {
		key := vb.key
		if !merge {
			key = vb.b.CollectorID + "::" + vb.key
		}
		a := accs[key]
		if a == nil {
			a = &projectAcc{
				sum:    protocol.ProjectSummary{Key: key, Project: displayProject(vb), AgentSec: map[string]int64{}, FirstTS: vb.b.StartTS, LastTS: vb.b.EndTS},
				colSec: map[string]int64{}, agents: map[string]bool{}, folders: map[string]*folderAcc{},
			}
			accs[key] = a
		}
		s := &a.sum
		b := vb.b
		s.TotalActiveSec += vb.sec
		s.TotalTokens.Add(b.Tokens)
		s.ToolCalls += toolCalls(b)
		s.Errors += b.Errors
		s.BlockCount++
		s.AgentSec[b.Agent] += vb.sec
		s.FirstTS = min(s.FirstTS, b.StartTS)
		s.LastTS = max(s.LastTS, b.EndTS, b.StartTS)
		s.Blocks = append(s.Blocks, b)
		a.colSec[b.CollectorID] += vb.sec
		a.agents[b.Agent] = true
		addFolderStats(a.folders, vb)
	}
	out := make([]protocol.ProjectSummary, 0, len(accs))
	for _, a := range accs {
		s := a.sum
		s.Collectors = infraRefs(a.colSec, vd.refs)
		s.Agents = sortedSet(a.agents)
		s.CacheHitRate = knownCacheRate(s.TotalTokens)
		s.TopFolders = topFolders(a.folders, vd.refs, projectTopFoldersLimit)
		sortBlocksByStart(s.Blocks)
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		au, bu := a.Project == unspecifiedProject, b.Project == unspecifiedProject
		switch {
		case au != bu:
			return bu // named projects first
		case a.TotalActiveSec != b.TotalActiveSec:
			return a.TotalActiveSec > b.TotalActiveSec
		case a.TotalTokens.Total() != b.TotalTokens.Total():
			return a.TotalTokens.Total() > b.TotalTokens.Total()
		case a.Project != b.Project:
			return a.Project < b.Project
		}
		return a.Key < b.Key
	})
	return out
}

// buildFolderTree aggregates blocks into a recursive directory tree. Each
// node counts a block once even when the block touches several descendants,
// so ancestors never double-count sibling sub-folders.
func buildFolderTree(vd viewData) []protocol.FolderNode {
	roots := map[string]*folderAcc{}
	for _, vb := range vd.blocks {
		touched := map[*folderAcc]bool{}
		for _, file := range vb.files {
			dir := folderOf(file)
			if dir == "" {
				continue
			}
			names, paths := folderSegments(dir)
			level := roots
			for i := range names {
				n := level[names[i]]
				if n == nil {
					n = newFolderAcc(names[i], paths[i])
					level[names[i]] = n
				}
				n.files[file] = true
				touched[n] = true
				if n.children == nil {
					n.children = map[string]*folderAcc{}
				}
				level = n.children
			}
		}
		for n := range touched {
			n.addBlock(vb)
		}
	}
	// Collapse trivial single-child wrapper roots ("~" -> "SBU" -> "AgentLog").
	compressed := make(map[string]*folderAcc, len(roots))
	for _, r := range roots {
		for len(r.children) == 1 {
			var child *folderAcc
			for _, c := range r.children {
				child = c
			}
			if child.blocks != r.blocks || len(child.files) != len(r.files) {
				break // the wrapper has activity of its own
			}
			child.name = r.name + "/" + child.name
			r = child
		}
		compressed[r.path] = r
	}
	return folderNodes(compressed, vd.refs, 0)
}

func folderNodes(level map[string]*folderAcc, refs map[string]protocol.InfraRef, depth int) []protocol.FolderNode {
	if len(level) == 0 || depth >= folderTreeMaxDepth {
		return nil
	}
	accs := make([]*folderAcc, 0, len(level))
	for _, f := range level {
		accs = append(accs, f)
	}
	sort.Slice(accs, func(i, j int) bool {
		a, b := accs[i], accs[j]
		switch {
		case a.sec != b.sec:
			return a.sec > b.sec
		case a.tokens != b.tokens:
			return a.tokens > b.tokens
		case a.blocks != b.blocks:
			return a.blocks > b.blocks
		}
		return a.name < b.name
	})
	if len(accs) > folderTreeMaxChildren {
		accs = accs[:folderTreeMaxChildren]
	}
	out := make([]protocol.FolderNode, 0, len(accs))
	for _, f := range accs {
		out = append(out, protocol.FolderNode{
			Path: f.path, Name: f.name, Depth: depth, Blocks: f.blocks, Files: len(f.files),
			ActiveSec: f.sec, Tokens: f.tokens, Collectors: infraRefs(f.colSec, refs), Agents: sortedSet(f.agents),
			Children: folderNodes(f.children, refs, depth+1),
		})
	}
	return out
}

func buildTimeline(vd viewData, from, to int64, zone string, gap int, merge bool, collectorFilter string) protocol.TimelineResponse {
	out := protocol.TimelineResponse{FromTS: from, ToTS: to, Timezone: zone, IdleGapMin: gap, MergeProjects: merge,
		InfraLanes: []protocol.InfraTimelineLane{}, ProjectLanes: []protocol.ProjectTimelineLane{}}
	lanes := map[string]*protocol.InfraTimelineLane{}
	laneProjects := map[string]map[string]bool{}
	laneAgents := map[string]map[string]bool{}
	newLane := func(id string) *protocol.InfraTimelineLane {
		r := vd.refs[id]
		l := &protocol.InfraTimelineLane{CollectorID: id, CollectorName: r.CollectorName, CollectorColor: r.CollectorColor,
			CollectorIP: r.CollectorIP, OS: r.OS, Status: vd.statuses[id], Blocks: []protocol.WorkBlock{}}
		if l.Status == "" {
			l.Status = protocol.CollectorStatusOffline
		}
		lanes[id] = l
		laneProjects[id] = map[string]bool{}
		laneAgents[id] = map[string]bool{}
		return l
	}
	for _, c := range vd.cols {
		if !c.Approved || c.Revoked || (collectorFilter != "" && c.ID != collectorFilter) {
			continue
		}
		l := newLane(c.ID)
		l.Hostname, l.Arch = c.Hostname, c.Arch
	}
	hosts := map[string]store.Collector{}
	for _, c := range vd.cols {
		hosts[c.ID] = c
	}
	for _, vb := range vd.blocks {
		b := vb.b
		out.TotalBlocks++
		out.TotalActiveSec += vb.sec
		out.TotalTokens.Add(b.Tokens)
		l := lanes[b.CollectorID]
		if l == nil {
			l = newLane(b.CollectorID)
			if c, ok := hosts[b.CollectorID]; ok {
				l.Hostname, l.Arch = c.Hostname, c.Arch
			}
		}
		l.TotalActiveSec += vb.sec
		l.TotalTokens.Add(b.Tokens)
		l.BlockCount++
		l.Blocks = append(l.Blocks, b)
		laneAgents[b.CollectorID][b.Agent] = true
		laneProjects[b.CollectorID][displayProject(vb)] = true
	}
	for id, l := range lanes {
		l.Agents = sortedSet(laneAgents[id])
		l.Projects = sortedSet(laneProjects[id])
		l.ParallelPeak = parallelPeak(l.Blocks)
		sortBlocksByStart(l.Blocks)
		out.InfraLanes = append(out.InfraLanes, *l)
	}
	sort.Slice(out.InfraLanes, func(i, j int) bool {
		a, b := out.InfraLanes[i], out.InfraLanes[j]
		aa, ba := a.BlockCount > 0, b.BlockCount > 0
		switch {
		case aa != ba:
			return aa
		case a.TotalActiveSec != b.TotalActiveSec:
			return a.TotalActiveSec > b.TotalActiveSec
		case a.TotalTokens.Total() != b.TotalTokens.Total():
			return a.TotalTokens.Total() > b.TotalTokens.Total()
		case a.CollectorName != b.CollectorName:
			return a.CollectorName < b.CollectorName
		}
		return a.CollectorID < b.CollectorID
	})
	for _, s := range groupProjects(vd, merge) {
		out.ProjectLanes = append(out.ProjectLanes, protocol.ProjectTimelineLane{
			Key: s.Key, Project: s.Project, Collectors: s.Collectors, Agents: s.Agents, AgentSec: s.AgentSec,
			TotalActiveSec: s.TotalActiveSec, TotalTokens: s.TotalTokens, CacheHitRate: s.CacheHitRate, Errors: s.Errors,
			BlockCount: s.BlockCount, FirstTS: s.FirstTS, LastTS: s.LastTS, TopFolders: s.TopFolders, Blocks: s.Blocks,
		})
	}
	return out
}

func buildProjectsExplorer(vd viewData, from, to int64, zone string, merge bool) protocol.ProjectsExplorerResponse {
	out := protocol.ProjectsExplorerResponse{FromTS: from, ToTS: to, Timezone: zone, MergeProjects: merge,
		Projects: groupProjects(vd, merge), FolderTree: buildFolderTree(vd)}
	for _, vb := range vd.blocks {
		out.TotalBlocks++
		out.TotalActiveSec += vb.sec
		out.TotalTokens.Add(vb.b.Tokens)
	}
	if out.FolderTree == nil {
		out.FolderTree = []protocol.FolderNode{}
	}
	return out
}
