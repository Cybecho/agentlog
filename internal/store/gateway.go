package store

import (
	"context"
	"math"
	"strings"

	"github.com/Cybecho/agentlog/pkg/protocol"
)

// GatewayModelTotal is the usage of one agent, model and project of a gateway.
type GatewayModelTotal struct {
	Agent    string
	Model    string
	Project  string
	Sessions int
	Requests int
	Tokens   protocol.TokenUsage
}

// GatewayModelUsage implements Repository. CROSS JOIN keeps the few sessions
// of the gateway outermost, so events are read through their primary key.
func (s *SQLiteStore) GatewayModelUsage(ctx context.Context, gateway string, f EventFilter) ([]GatewayModelTotal, error) {
	to := f.ToTS
	if to <= 0 {
		to = math.MaxInt64
	}
	var q strings.Builder
	q.WriteString(`SELECT s.agent, u.model, s.project, COUNT(DISTINCT s.collector_id || '/' || s.thread_id),
		SUM(u.input_tokens + u.output_tokens + u.cache_read_tokens + u.cache_write_tokens + u.reasoning_tokens > 0),
		SUM(u.input_tokens), SUM(u.output_tokens), SUM(u.cache_read_tokens), SUM(u.cache_write_tokens), SUM(u.reasoning_tokens)
		FROM sessions s CROSS JOIN usage_events u
		ON u.collector_id = s.collector_id AND u.agent = s.agent AND u.thread_id = s.thread_id
		WHERE s.gateway = ? AND u.event_ts >= ? AND u.event_ts < ?`)
	args := []any{gateway, f.FromTS, to}
	if f.CollectorID != "" {
		q.WriteString(` AND s.collector_id = ?`)
		args = append(args, f.CollectorID)
	}
	if f.Agent != "" {
		q.WriteString(` AND s.agent = ?`)
		args = append(args, f.Agent)
	}
	q.WriteString(` GROUP BY s.agent, u.model, s.project`)
	rows, err := s.db.QueryContext(ctx, q.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []GatewayModelTotal
	for rows.Next() {
		var t GatewayModelTotal
		if err := rows.Scan(&t.Agent, &t.Model, &t.Project, &t.Sessions, &t.Requests,
			&t.Tokens.Input, &t.Tokens.Output, &t.Tokens.CacheRead, &t.Tokens.CacheWrite, &t.Tokens.Reasoning); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
