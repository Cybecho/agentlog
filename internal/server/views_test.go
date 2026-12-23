package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/Cybecho/agentlog/pkg/protocol"
)

func (e *env) namedCollector(host, name, color string) protocol.PairRegisterResponse {
	e.t.Helper()
	pr := e.pair(host)
	e.mustCode(e.do("POST", "/api/v1/collectors/"+pr.CollectorID+"/approve", protocol.PairApproveRequest{Name: name, Color: color}, nil), 200)
	return pr
}

func (e *env) ingestFrom(pr protocol.PairRegisterResponse, ip string, sessions []protocol.SessionMeta, events []protocol.UsageEvent) {
	e.t.Helper()
	hdr := bearer(pr.Token)
	hdr["X-Real-IP"] = ip
	e.mustCode(e.do("POST", "/api/v1/ingest", protocol.IngestRequest{Schema: protocol.SchemaVersion, Sessions: sessions, Events: events}, hdr), 200)
}

func sess(agent, thread, project string, files ...string) protocol.SessionMeta {
	return protocol.SessionMeta{Agent: agent, ThreadID: thread, SourceSeq: 1, Project: project, Evidence: protocol.SessionEvidence{FilesTouched: files}}
}

func agentEv(agent, thread, id string, ts, in int64) protocol.UsageEvent {
	return protocol.UsageEvent{Agent: agent, ThreadID: thread, SourceEventID: id, EventTS: ts, Tokens: protocol.TokenUsage{Input: in}}
}

func (e *env) timeline(path string) protocol.TimelineResponse {
	e.t.Helper()
	var tr protocol.TimelineResponse
	e.mustCode(e.do("GET", path, nil, nil), 200).decode(e.t, &tr)
	return tr
}

func (e *env) projects(path string) protocol.ProjectsExplorerResponse {
	e.t.Helper()
	var pr protocol.ProjectsExplorerResponse
	e.mustCode(e.do("GET", path, nil, nil), 200).decode(e.t, &pr)
	return pr
}

// seedFleet creates alpha (two overlapping blocks), beta (agentlog + an
// inferred project), an idle approved collector and a pending one.
func seedFleet(e *env) (alpha, beta, idle protocol.PairRegisterResponse) {
	alpha = e.namedCollector("alpha-host", "alpha", "#111111")
	beta = e.namedCollector("beta-host", "beta", "#222222")
	idle = e.namedCollector("idle-host", "idle", "#333333")
	_ = e.pair("pending-host") // never approved: must not get a lane
	now := e.now.Load()
	e.ingestFrom(alpha, "203.0.113.10",
		[]protocol.SessionMeta{
			sess("claude", "t1", "AgentLog", "/home/sbu/SBU/AgentLog/internal/server/a.go"),
			sess("codex", "t2", `sbu"`),
		},
		[]protocol.UsageEvent{
			agentEv("claude", "t1", "1", now-3600, 100), agentEv("claude", "t1", "2", now-3000, 100), agentEv("claude", "t1", "3", now-2400, 100),
			agentEv("codex", "t2", "4", now-3300, 10), agentEv("codex", "t2", "5", now-2700, 10),
		})
	e.ingestFrom(beta, "198.51.100.20",
		[]protocol.SessionMeta{
			sess("claude", "t3", " agentlog "),
			sess("claude", "t4", "", `C:\Users\bob\Documents\research_company\foo.py`, "/home/bob/research_company/bar.py"),
		},
		[]protocol.UsageEvent{
			agentEv("claude", "t3", "6", now-1200, 5), agentEv("claude", "t3", "7", now-900, 5),
			agentEv("claude", "t4", "8", now-600, 1),
		})
	return alpha, beta, idle
}

func TestTimelineView(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthNone}, nil)
	alpha, beta, idle := seedFleet(e)
	loc, _ := time.LoadLocation("Asia/Seoul")
	today := time.Date(2026, 12, 10, 0, 0, 0, 0, loc)

	tr := e.timeline("/api/v1/views/timeline")
	if tr.FromTS != today.Unix() || tr.ToTS != today.AddDate(0, 0, 1).Unix() || tr.Timezone != "Asia/Seoul" || !tr.MergeProjects || tr.IdleGapMin != 15 {
		t.Fatalf("default window: %+v", tr)
	}
	if tr.TotalBlocks != 4 || tr.TotalTokens.Input != 331 || tr.TotalActiveSec != 1200+600+300+60 {
		t.Fatalf("totals: blocks=%d tokens=%+v sec=%d", tr.TotalBlocks, tr.TotalTokens, tr.TotalActiveSec)
	}
	if len(tr.InfraLanes) != 3 {
		t.Fatalf("infra lanes: %+v", tr.InfraLanes)
	}
	a, b, i := tr.InfraLanes[0], tr.InfraLanes[1], tr.InfraLanes[2]
	if a.CollectorID != alpha.CollectorID || a.CollectorName != "alpha" || a.CollectorColor != "#111111" || a.CollectorIP != "203.0.113.10" || a.Hostname != "alpha-host" ||
		a.BlockCount != 2 || a.ParallelPeak != 2 || a.TotalActiveSec != 1800 || !reflect.DeepEqual(a.Agents, []string{"claude", "codex"}) ||
		!reflect.DeepEqual(a.Projects, []string{"AgentLog", "sbu"}) || len(a.Blocks) != 2 || a.Blocks[0].StartTS > a.Blocks[1].StartTS {
		t.Fatalf("alpha lane: %+v", a)
	}
	if b.CollectorID != beta.CollectorID || b.BlockCount != 2 || b.ParallelPeak != 1 || !reflect.DeepEqual(b.Projects, []string{"AgentLog", "research_company"}) {
		t.Fatalf("beta lane: %+v", b)
	}
	if i.CollectorID != idle.CollectorID || i.BlockCount != 0 || i.Blocks == nil || i.Status == "" {
		t.Fatalf("idle lane: %+v", i)
	}

	if len(tr.ProjectLanes) != 3 {
		t.Fatalf("project lanes: %+v", tr.ProjectLanes)
	}
	pl := tr.ProjectLanes[0]
	if pl.Key != "agentlog" || pl.Project != "AgentLog" || pl.BlockCount != 2 || pl.TotalActiveSec != 1500 || len(pl.Collectors) != 2 ||
		pl.Collectors[0].CollectorID != alpha.CollectorID || pl.Collectors[0].CollectorIP != "203.0.113.10" || pl.Collectors[0].CollectorColor != "#111111" ||
		pl.Collectors[1].CollectorID != beta.CollectorID || pl.Collectors[1].CollectorIP != "198.51.100.20" || pl.Collectors[1].CollectorColor != "#222222" ||
		pl.AgentSec["claude"] != 1500 || pl.Blocks[0].Project != "AgentLog" || pl.Blocks[1].Project != "AgentLog" {
		t.Fatalf("AgentLog lane: %+v", pl)
	}
	if len(pl.TopFolders) != 1 || pl.TopFolders[0].Path != "~/SBU/AgentLog/internal/server" || pl.TopFolders[0].Files != 1 {
		t.Fatalf("AgentLog folders: %+v", pl.TopFolders)
	}
	if tr.ProjectLanes[1].Project != "sbu" || tr.ProjectLanes[1].Blocks[0].Project != "sbu" || tr.ProjectLanes[2].Project != "research_company" {
		t.Fatalf("cleaned/inferred lanes: %+v / %+v", tr.ProjectLanes[1], tr.ProjectLanes[2])
	}

	// merge_projects=false splits AgentLog per machine.
	split := e.timeline("/api/v1/views/timeline?merge_projects=false")
	if split.MergeProjects || len(split.ProjectLanes) != 4 {
		t.Fatalf("split lanes: %+v", split.ProjectLanes)
	}
	keys := map[string]protocol.ProjectTimelineLane{}
	for _, l := range split.ProjectLanes {
		keys[l.Key] = l
	}
	if l := keys[alpha.CollectorID+"::agentlog"]; l.Project != "AgentLog" || len(l.Collectors) != 1 || l.Collectors[0].CollectorID != alpha.CollectorID {
		t.Fatalf("alpha split lane: %+v", l)
	}
	if l := keys[beta.CollectorID+"::agentlog"]; l.Project != "AgentLog" || len(l.Collectors) != 1 || l.Collectors[0].CollectorIP != "198.51.100.20" {
		t.Fatalf("beta split lane: %+v", l)
	}
	if e.timeline("/api/v1/views/timeline?merge_projects=1").MergeProjects != true {
		t.Fatal("merge_projects=1 should merge")
	}

	// Explicit windows.
	if d := e.timeline("/api/v1/views/timeline?date=2026-12-09"); d.TotalBlocks != 0 || len(d.InfraLanes) != 3 || d.FromTS != today.AddDate(0, 0, -1).Unix() || len(d.ProjectLanes) != 0 {
		t.Fatalf("date window: %+v", d)
	}
	if ft := e.timeline("/api/v1/views/timeline?from=2026-12-10&to=2026-12-10"); ft.FromTS != today.Unix() || ft.ToTS != today.AddDate(0, 0, 1).Unix() || ft.TotalBlocks != 4 {
		t.Fatalf("from/to window: %+v", ft)
	}
	if w := e.timeline("/api/v1/views/timeline?days=7"); w.FromTS != today.AddDate(0, 0, -6).Unix() || w.ToTS != today.AddDate(0, 0, 1).Unix() || w.TotalBlocks != 4 {
		t.Fatalf("days window: %+v", w)
	}
	if live := e.timeline("/api/v1/views/timeline?from=2026-12-10"); live.ToTS != e.now.Load()+1 || live.TotalBlocks != 4 {
		t.Fatalf("live window: %+v", live)
	}

	// Filters: normalized project (matches the stray-quote value) and collector.
	if f := e.timeline("/api/v1/views/timeline?project=SBU"); f.TotalBlocks != 1 || len(f.ProjectLanes) != 1 || f.ProjectLanes[0].Project != "sbu" {
		t.Fatalf("project filter: %+v", f.ProjectLanes)
	}
	if f := e.timeline("/api/v1/views/timeline?collector=" + beta.CollectorID); len(f.InfraLanes) != 1 || f.InfraLanes[0].CollectorID != beta.CollectorID || f.TotalBlocks != 2 {
		t.Fatalf("collector filter: %+v", f.InfraLanes)
	}

	for _, bad := range []string{"date=2026-13-01", "date=yesterday", "days=0", "days=abc", "merge_projects=maybe", "idle_gap=0", "from=2026-12-10&to=2026-12-01"} {
		e.mustCode(e.do("GET", "/api/v1/views/timeline?"+bad, nil, nil), 400)
	}
	for _, ok := range []string{"from=2026-06-14&to=2026-12-10", "days=181", "from=2026-01-01&to=2026-12-01", "days=all", "from=all"} {
		e.mustCode(e.do("GET", "/api/v1/views/timeline?"+ok, nil, nil), 200)
	}
}

func findFolder(nodes []protocol.FolderNode, path string) *protocol.FolderNode {
	for i := range nodes {
		if nodes[i].Path == path {
			return &nodes[i]
		}
		if n := findFolder(nodes[i].Children, path); n != nil {
			return n
		}
	}
	return nil
}

func TestProjectsView(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthNone}, nil)
	alpha := e.namedCollector("alpha-host", "alpha", "#111111")
	beta := e.namedCollector("beta-host", "beta", "#222222")
	now := e.now.Load()
	ctx := context.Background()
	e.ingestFrom(alpha, "203.0.113.10",
		[]protocol.SessionMeta{sess("claude", "t1", "AgentLog",
			"/home/sbu/SBU/AgentLog/internal/server/a.go",
			"/home/sbu/SBU/AgentLog/internal/web/b.js",
			`\home\sbu\SBU\AgentLog\internal\web\\c.js`)},
		[]protocol.UsageEvent{agentEv("claude", "t1", "1", now-7200, 100), agentEv("claude", "t1", "2", now-6600, 100)})
	e.ingestFrom(beta, "198.51.100.20",
		[]protocol.SessionMeta{sess("codex", "t2", "agentlog", "/Users/bob/SBU/AgentLog/README.md")},
		[]protocol.UsageEvent{agentEv("codex", "t2", "3", now-86400*3, 10)})

	pr := e.projects("/api/v1/views/projects")
	loc, _ := time.LoadLocation("Asia/Seoul")
	today := time.Date(2026, 12, 10, 0, 0, 0, 0, loc)
	if pr.FromTS != today.AddDate(0, 0, -29).Unix() || pr.ToTS != today.AddDate(0, 0, 1).Unix() || pr.TotalBlocks != 2 || !pr.MergeProjects {
		t.Fatalf("default window: %+v", pr)
	}
	if len(pr.Projects) != 1 {
		t.Fatalf("projects: %+v", pr.Projects)
	}
	p := pr.Projects[0]
	if p.Project != "AgentLog" || p.BlockCount != 2 || p.TotalActiveSec != 660 || len(p.Collectors) != 2 || p.Collectors[0].CollectorName != "alpha" ||
		p.Collectors[1].CollectorIP != "198.51.100.20" || !reflect.DeepEqual(p.Agents, []string{"claude", "codex"}) || p.AgentSec["codex"] != 60 ||
		p.FirstTS != now-86400*3 || p.LastTS != now-6600 || p.CacheHitRate != 0 {
		t.Fatalf("summary: %+v", p)
	}
	if len(p.TopFolders) != 3 || p.TopFolders[0].Path != "~/SBU/AgentLog/internal/web" || p.TopFolders[0].Files != 2 || p.TopFolders[0].Blocks != 1 {
		t.Fatalf("top folders: %+v", p.TopFolders)
	}

	// Single-child wrappers (~ -> SBU) collapse into the repo root.
	if len(pr.FolderTree) != 1 || pr.FolderTree[0].Path != "~/SBU/AgentLog" || pr.FolderTree[0].Name != "~/SBU/AgentLog" || pr.FolderTree[0].Depth != 0 {
		t.Fatalf("tree root: %+v", pr.FolderTree)
	}
	root := pr.FolderTree[0]
	if root.Blocks != 2 || root.Files != 4 || root.ActiveSec != 660 || root.Tokens != 210 || len(root.Collectors) != 2 || !reflect.DeepEqual(root.Agents, []string{"claude", "codex"}) {
		t.Fatalf("root aggregate: %+v", root)
	}
	internal := findFolder(pr.FolderTree, "~/SBU/AgentLog/internal")
	// One block touching two sibling folders counts once in the parent.
	if internal == nil || internal.Blocks != 1 || internal.Files != 3 || internal.ActiveSec != 600 || internal.Tokens != 200 || internal.Depth != 1 ||
		len(internal.Collectors) != 1 || internal.Collectors[0].CollectorColor != "#111111" || !reflect.DeepEqual(internal.Agents, []string{"claude"}) || len(internal.Children) != 2 {
		t.Fatalf("internal: %+v", internal)
	}
	if web := findFolder(pr.FolderTree, "~/SBU/AgentLog/internal/web"); web == nil || web.Blocks != 1 || web.Files != 2 || web.Depth != 2 || internal.Children[0].Name != "server" {
		t.Fatalf("web: %+v", web)
	}

	split := e.projects("/api/v1/views/projects?merge_projects=false&days=7")
	if len(split.Projects) != 2 || split.Projects[0].Key != alpha.CollectorID+"::agentlog" || split.Projects[1].Collectors[0].CollectorID != beta.CollectorID {
		t.Fatalf("split: %+v", split.Projects)
	}

	// Cache hit: a write that bypasses the service is invisible.
	if _, err := e.repo.UpdateCollector(ctx, alpha.CollectorID, "sneaky", ""); err != nil {
		t.Fatal(err)
	}
	if got := e.projects("/api/v1/views/projects").Projects[0].Collectors[0].CollectorName; got != "alpha" {
		t.Fatalf("expected cached name, got %q", got)
	}
	e.mustCode(e.do("PATCH", "/api/v1/collectors/"+alpha.CollectorID, map[string]string{"name": "renamed"}, nil), 200)
	if got := e.projects("/api/v1/views/projects").Projects[0].Collectors[0].CollectorName; got != "renamed" {
		t.Fatalf("after patch name=%q", got)
	}
	if _, err := e.repo.UpsertEvents(ctx, beta.CollectorID, []protocol.UsageEvent{agentEv("codex", "t2", "4", now-86400*3+30, 1000)}); err != nil {
		t.Fatal(err)
	}
	if got := e.projects("/api/v1/views/projects").TotalTokens.Input; got != 210 {
		t.Fatalf("expected cached tokens, got %d", got)
	}
	e.ingestFrom(beta, "198.51.100.20", nil, []protocol.UsageEvent{agentEv("codex", "t2", "5", now-86400*3+60, 1)})
	if got := e.projects("/api/v1/views/projects").TotalTokens.Input; got != 1211 {
		t.Fatalf("after ingest tokens=%d", got)
	}

	for _, ok := range []string{"days=181", "from=2026-01-01&to=2026-12-31", "days=all", "from=all&to=2026-12-10"} {
		e.mustCode(e.do("GET", "/api/v1/views/projects?"+ok, nil, nil), 200)
	}
	if got := e.projects("/api/v1/views/projects?days=all").TotalTokens.Input; got != 1211 {
		t.Fatalf("days=all tokens=%d", got)
	}
	for _, bad := range []string{"days=0", "date=2026-02-30", "merge_projects=nope"} {
		e.mustCode(e.do("GET", "/api/v1/views/projects?"+bad, nil, nil), 400)
	}

	protected := New(Config{AuthMode: AuthPassword, AdminPassword: "secret"}, e.repo, nil, nil, nil)
	for _, path := range []string{"/api/v1/views/timeline", "/api/v1/views/projects"} {
		r, _ := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		protected.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s status %d", path, w.Code)
		}
	}
}

func TestNormalizeProjectAndFolders(t *testing.T) {
	cases := []struct {
		project string
		files   []string
		want    string
	}{
		{`sbu"`, nil, "sbu"},
		{" `AgentLog' ", nil, "AgentLog"},
		{"", []string{"~/SBU/AgentLog/internal/web/app.js"}, "AgentLog"},
		{".", []string{"~/research_company/foo.py"}, "research_company"},
		{"/", []string{"/Users/kim/Documents/thesis/ch1.tex", "/Users/kim/Documents/thesis/ch2.tex", "/Users/kim/notes/a.md"}, "thesis"},
		{"", []string{`D:\work\proj-x\main.go`}, "proj-x"},
		{"", []string{"internal/server/x.go"}, unspecifiedProject},
		{"  ", nil, unspecifiedProject},
	}
	for _, c := range cases {
		if got := normalizeProject(protocol.WorkBlock{Project: c.project, FilesTouched: c.files}); got != c.want {
			t.Errorf("normalizeProject(%q, %v) = %q, want %q", c.project, c.files, got, c.want)
		}
	}
	got := extractFolders([]string{
		"/home/sbu/SBU/AgentLog/internal/server/cache.go",
		"~/SBU/AgentLog/internal/server/views.go",
		`C:\Users\sbu\SBU\AgentLog\internal\web\\app.js`,
		"README.md",
		"/etc.conf",
		"",
	})
	want := []string{"~/SBU/AgentLog/internal/server", "~/SBU/AgentLog/internal/web"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("extractFolders = %v, want %v", got, want)
	}
	if c := canonicalCasing(map[string]int{"agentlog": 5, "AgentLog": 1}); c != "AgentLog" {
		t.Fatalf("canonicalCasing = %q", c)
	}
}
