package server

import (
	"sort"

	"github.com/Cybecho/agentlog/internal/store"
	"github.com/Cybecho/agentlog/pkg/protocol"
)

// openBotModel is the OpenBot usage of one model through one runtime.
type openBotModel struct {
	Agent    string              `json:"agent"`
	Model    string              `json:"model"`
	Sessions int                 `json:"sessions"`
	Requests int                 `json:"requests"`
	Tokens   protocol.TokenUsage `json:"tokens"`
	// Projects are the OpenBot agents (or repositories) that used the model,
	// busiest first.
	Projects []string `json:"projects"`
}

// openBotModels merges the per-project totals into one row per agent and model.
func openBotModels(totals []store.GatewayModelTotal) []openBotModel {
	sort.SliceStable(totals, func(i, j int) bool { return totals[i].Tokens.Total() > totals[j].Tokens.Total() })
	type key struct{ agent, model string }
	idx := map[key]int{}
	out := []openBotModel{}
	for _, t := range totals {
		k := key{t.Agent, t.Model}
		i, ok := idx[k]
		if !ok {
			i = len(out)
			idx[k] = i
			out = append(out, openBotModel{Agent: t.Agent, Model: t.Model})
		}
		r := &out[i]
		// A session has one project, so per-project counts add up exactly.
		r.Sessions += t.Sessions
		r.Requests += t.Requests
		r.Tokens.Input += t.Tokens.Input
		r.Tokens.Output += t.Tokens.Output
		r.Tokens.CacheRead += t.Tokens.CacheRead
		r.Tokens.CacheWrite += t.Tokens.CacheWrite
		r.Tokens.Reasoning += t.Tokens.Reasoning
		r.Projects = append(r.Projects, t.Project)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Tokens.Total() > out[j].Tokens.Total() })
	return out
}
