package adapters

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cybecho/agentlog/pkg/protocol"
)

const (
	obAgent  = "agent-aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa"
	obGemini = "66666666-6666-4666-8666-666666666666"
	obCop    = "77777777-7777-4777-8777-777777777777"
	obHelper = "88888888-8888-4888-8888-888888888888"
	obClaude = "99999999-9999-4999-8999-999999999999"
	obCodex  = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
)

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func openBotHome(t *testing.T, withDB bool) string {
	t.Helper()
	home := t.TempDir()
	ws := "/home/tester/OpenBot/Agents/" + obAgent
	writeFile(t, filepath.Join(home, ".gemini", "antigravity-acp", "brain", obGemini, ".system_generated", "logs", TranscriptName),
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-12-20T01:00:00Z","content":"<USER_REQUEST><openbot_agent_context>secret context</openbot_agent_context>draw a map</USER_REQUEST>"}
{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-12-20T01:00:05Z","model":"gemini-x","content":"ok","input_tokens":10,"cache_read_tokens":20,"output_tokens":3,"tool_calls":[{"name":"run_command","args":{"Cwd":"`+ws+`","CommandLine":"ls"}}]}
`)
	copilot := func(id, cwd string) {
		writeFile(t, filepath.Join(home, ".copilot", "session-state", id, "events.jsonl"),
			`{"type":"session.start","id":"e1","timestamp":"2026-12-20T02:00:00Z","data":{"startTime":"2026-12-20T02:00:00Z","context":{"cwd":"`+cwd+`"}}}
{"type":"user.message","id":"e2","timestamp":"2026-12-20T02:00:01Z","data":{"content":"<openbot_saved_memories>private</openbot_saved_memories>\nfind the bug"}}
{"type":"session.usage_record","id":"e3","timestamp":"2026-12-20T02:00:04Z","data":{"usage":{"model":"gpt-x","inputTokens":100,"cacheReadTokens":60,"cacheWriteTokens":10,"outputTokens":9,"reasoningTokens":4}}}
{"type":"session.usage_record","id":"e3","timestamp":"2026-12-20T02:00:04Z","data":{"usage":{"model":"gpt-x","inputTokens":100,"cacheReadTokens":60,"cacheWriteTokens":10,"outputTokens":9,"reasoningTokens":4}}}
{"type":"tool.execution_start","id":"e4","timestamp":"2026-12-20T02:00:05Z","data":{"toolName":"apply_patch","arguments":"*** Begin Patch\n*** Update File: main.go\n*** End Patch"}}
{"type":"tool.execution_complete","id":"e5","timestamp":"2026-12-20T02:00:06Z","data":{"success":false}}
{"type":"session.usage_record","id":"e6","timestamp":"2026-12-20T02:00:09Z","data":{"usage":{"model":"mai-y","inputTokens":5,"outputTokens":1}}}
{"type":"assistant.message","id":"e7","timestamp":"2026-12-20T02:00:09Z","data":{"content":"done"}}
`)
	}
	copilot(obCop, ws)
	copilot(obHelper, "/tmp/openbot-profile-abc123")
	writeFile(t, filepath.Join(home, ".claude", "projects", "p", obClaude+".jsonl"),
		`{"type":"user","uuid":"u1","timestamp":"2026-12-20T03:00:00Z","cwd":"/home/tester/code/shop","entrypoint":"openbot","message":{"role":"user","content":"hello"}}
{"type":"assistant","uuid":"u2","timestamp":"2026-12-20T03:00:03Z","cwd":"/home/tester/code/shop","entrypoint":"openbot","message":{"id":"m1","role":"assistant","model":"claude-x","content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":1,"output_tokens":2}}}
`)
	writeFile(t, filepath.Join(home, ".codex", "sessions", "2026", "12", "20", "rollout-"+obCodex+".jsonl"),
		`{"type":"session_meta","timestamp":"2026-12-20T04:00:00Z","payload":{"id":"`+obCodex+`","cwd":"`+ws+`","originator":"openbot"}}
{"type":"token_usage_record","timestamp":"2026-12-20T04:00:03Z","payload":{"response_id":"r1","model":"gpt-z","usage":{"input_tokens":5,"output_tokens":2}}}
`)
	if !withDB {
		return home
	}
	dbPath := filepath.Join(home, ".config", "OpenBot", "openbot.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE projection_agents(agent_id TEXT, agent_json TEXT)`,
		`CREATE TABLE projection_threads(thread_id TEXT, agent_id TEXT, title TEXT)`,
		`CREATE TABLE projection_provider_sessions(thread_id TEXT, provider TEXT, external_session_id TEXT, created_at TEXT)`,
		`CREATE TABLE projection_thread_messages(thread_id TEXT, author TEXT, created_at TEXT, ordinal INTEGER, message_json TEXT)`,
		`INSERT INTO projection_agents VALUES('` + obAgent + `','{"name":"테스트 봇"}')`,
		`INSERT INTO projection_threads VALUES('t1','` + obAgent + `','Map @[다른 봇](agent:agent-b) work')`,
		`INSERT INTO projection_provider_sessions VALUES('t1','antigravity','` + obGemini + `','2026-12-20T01:00:00.500Z'),('t1','copilot','` + obCop + `','2026-12-20T02:00:00.500Z'),('t1','claude','` + obClaude + `','2026-12-20T03:00:00.500Z')`,
		`INSERT INTO projection_thread_messages VALUES
			('t1','user','2026-12-20T00:00:00.000Z',1,'{"text":"older"}'),
			('t1','user','2026-12-20T01:00:00.000Z',2,'{"text":"ask @[다른 봇](agent:agent-b) to draw, password=hunter2secret"}'),
			('t1','agent','2026-12-20T01:00:00.400Z',3,'{"text":"not a user"}'),
			('t1','user','2026-12-20T02:00:00.100Z',4,'{"text":"fix the bug"}')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return home
}

func scanAll(t *testing.T, home string) (map[string]protocol.SessionMeta, []protocol.UsageEvent) {
	t.Helper()
	got := map[string]protocol.SessionMeta{}
	var evs []protocol.UsageEvent
	for _, a := range All(Options{Home: home}) {
		res := scan(t, a, 0)
		if res.Health.ParseErrors != 0 {
			t.Fatalf("%s: %+v", a.Name(), res.Health)
		}
		for _, s := range res.Sessions {
			got[s.ThreadID] = s
		}
		evs = append(evs, res.Events...)
	}
	return got, evs
}

func TestOpenBotSessionsKeepRuntimeModelAndBot(t *testing.T) {
	got, evs := scanAll(t, openBotHome(t, true))
	for _, tc := range []struct{ id, agent, project, title, request string }{
		{obGemini, "antigravity", "OpenBot · 테스트 봇", "Map @다른 봇 work", "ask @다른 봇 to draw, password=" + Redacted},
		{obCop, "copilot", "OpenBot · 테스트 봇", "Map @다른 봇 work", "fix the bug"},
		{obHelper, "copilot", "OpenBot · 내부 점검", "OpenBot 자동 점검", ""},
		{obClaude, "claude", "shop", "Map @다른 봇 work", "fix the bug"},
		{obCodex, "codex", "OpenBot · 테스트 봇", "", ""},
	} {
		s := got[tc.id]
		if s.Agent != tc.agent || s.Gateway != GatewayOpenBot || s.Project != tc.project || s.Title != tc.title || s.Evidence.FirstRequest != tc.request {
			t.Errorf("%s: %+v", tc.id, s)
		}
	}
	models := map[string]string{}
	for _, e := range evs {
		models[e.ThreadID+" "+e.SourceEventID] = e.Model
		if e.ThreadID == obCop && e.SourceEventID == "usage:e3" {
			if e.Tokens != (protocol.TokenUsage{Input: 30, CacheRead: 60, CacheWrite: 10, Output: 5, Reasoning: 4}) || e.ToolCounts["apply_patch"] != 1 {
				t.Errorf("copilot event: %+v", e)
			}
		}
	}
	if len(evs) != 7 || models[obCop+" usage:e6"] != "mai-y" || models[obGemini+" step:1"] != "gemini-x" {
		t.Errorf("events=%d models=%v", len(evs), models)
	}
	cop := got[obCop].Evidence
	if cop.Errors != 1 || cop.LastReplyTail != "done" || len(cop.FilesTouched) != 1 || cop.FilesTouched[0] != "main.go" {
		t.Errorf("copilot evidence: %+v", cop)
	}
}

func TestOpenBotWithoutDatabase(t *testing.T) {
	got, _ := scanAll(t, openBotHome(t, false))
	s := got[obGemini]
	if s.Gateway != GatewayOpenBot || s.Project != obAgent || s.Evidence.FirstRequest != "draw a map" {
		t.Errorf("gemini: %+v", s)
	}
	if got[obCop].Evidence.FirstRequest != "find the bug" || got[obCop].Gateway != GatewayOpenBot {
		t.Errorf("copilot: %+v", got[obCop])
	}
	if got[obCodex].Gateway != GatewayOpenBot || got[obClaude].Gateway != GatewayOpenBot {
		t.Error("codex/claude must be recognised from their own logs")
	}
}

func TestCleanOpenBotRequest(t *testing.T) {
	for in, want := range map[string]string{
		"<openbot_a>x</openbot_a> hi":       "hi",
		"hi <openbot_section_teammates>cut": "hi",
		"plain <b>text</b>":                 "plain <b>text</b>",
	} {
		if got := cleanOpenBotRequest(in); strings.TrimSpace(got) != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

func TestOpenBotContextNeverBecomesTitle(t *testing.T) {
	x := newOpenBotIndex(Options{Home: t.TempDir()})
	sm := protocol.SessionMeta{Agent: "codex", ThreadID: "gone", Gateway: GatewayOpenBot, Title: "<openbot_saved_memories> The following"}
	x.label(&sm, openBotSession{}, false, nil)
	if sm.Title != openBotFallbackTitle {
		t.Errorf("title=%q", sm.Title)
	}
}
