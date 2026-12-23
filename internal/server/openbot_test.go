package server

import (
	"testing"

	"github.com/Cybecho/agentlog/pkg/protocol"
)

func TestMetricsOpenBotModels(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthNone}, nil)
	pr := e.namedCollector("pc", "pc", "#3b82f6")
	ts := e.now.Load() - 3600
	ob := func(agent, thread, project string) protocol.SessionMeta {
		s := sess(agent, thread, project)
		s.Gateway = "openbot"
		return s
	}
	ev := func(agent, thread, id, model string, in int64) protocol.UsageEvent {
		x := agentEv(agent, thread, id, ts, in)
		x.Model = model
		return x
	}
	e.ingestFrom(pr, "203.0.113.9",
		[]protocol.SessionMeta{ob("codex", "a", "OpenBot · A"), ob("codex", "b", "OpenBot · B"), ob("antigravity", "c", "OpenBot · A"), sess("codex", "cli", "repo")},
		[]protocol.UsageEvent{
			ev("codex", "a", "1", "gpt-x", 10), ev("codex", "a", "2", "gpt-x", 10), ev("codex", "b", "1", "gpt-x", 30),
			ev("antigravity", "c", "1", "gemini-x", 100), ev("antigravity", "c", "2", "gemini-y", 5),
			ev("codex", "cli", "1", "gpt-x", 9999),
		})
	get := func(q string) []openBotModel {
		var m metricsResult
		e.mustCode(e.do("GET", "/api/v1/metrics?days=2"+q, nil, nil), 200).decode(t, &m)
		return m.OpenBotModels
	}
	rows := get("")
	if len(rows) != 3 || rows[0].Model != "gemini-x" || rows[1].Model != "gpt-x" || rows[2].Model != "gemini-y" {
		t.Fatalf("rows=%+v", rows)
	}
	if r := rows[1]; r.Sessions != 2 || r.Requests != 3 || r.Tokens.Input != 50 || len(r.Projects) != 2 || r.Projects[0] != "OpenBot · B" {
		t.Errorf("gpt-x=%+v", r)
	}
	if rows := get("&agent=codex"); len(rows) != 1 || rows[0].Agent != "codex" {
		t.Errorf("filtered=%+v", rows)
	}
}
