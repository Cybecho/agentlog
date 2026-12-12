package store

import (
	"context"
	"strings"

	"github.com/Cybecho/agentlog/pkg/protocol"
)

func normalizeOutcome(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if protocol.ValidOutcome(s) {
		return s
	}
	return ""
}

func (s *SQLiteStore) GetBlockOutcomes(ctx context.Context, blockIDs []string) (map[string]string, error) {
	out := map[string]string{}
	err := s.forIDChunks(ctx, blockIDs, func(ctx context.Context, ids []string) error {
		ph := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
		args := make([]any, len(ids))
		for i, id := range ids {
			args[i] = id
		}
		rows, err := s.db.QueryContext(ctx, `SELECT block_id, outcome FROM block_outcomes WHERE block_id IN (`+ph+`)`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, outcome string
			if err := rows.Scan(&id, &outcome); err != nil {
				return err
			}
			out[id] = outcome
		}
		return rows.Err()
	})
	return out, err
}

func (s *SQLiteStore) UpsertBlockOutcome(ctx context.Context, blockID, outcome string, now int64) error {
	blockID = strings.TrimSpace(blockID)
	if blockID == "" {
		return ErrNotFound
	}
	outcome = normalizeOutcome(outcome)
	if outcome == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM block_outcomes WHERE block_id = ?`, blockID)
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO block_outcomes(block_id, outcome, updated_at) VALUES (?,?,?)
		ON CONFLICT(block_id) DO UPDATE SET outcome = excluded.outcome, updated_at = excluded.updated_at`,
		blockID, outcome, now)
	return err
}

func (s *SQLiteStore) GetAnomalyTriage(ctx context.Context, blockIDs []string) (map[string]string, error) {
	out := map[string]string{}
	err := s.forIDChunks(ctx, blockIDs, func(ctx context.Context, ids []string) error {
		ph := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
		args := make([]any, len(ids))
		for i, id := range ids {
			args[i] = id
		}
		rows, err := s.db.QueryContext(ctx, `SELECT block_id, code, state FROM anomaly_triage WHERE block_id IN (`+ph+`)`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, code, state string
			if err := rows.Scan(&id, &code, &state); err != nil {
				return err
			}
			out[id+"\t"+code] = state
		}
		return rows.Err()
	})
	return out, err
}

func (s *SQLiteStore) UpsertAnomalyTriage(ctx context.Context, blockID, code, state string, now int64) error {
	blockID = strings.TrimSpace(blockID)
	code = strings.TrimSpace(code)
	state = strings.ToLower(strings.TrimSpace(state))
	if blockID == "" || code == "" || !protocol.ValidTriage(state) {
		return ErrNotFound
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO anomaly_triage(block_id, code, state, updated_at) VALUES (?,?,?,?)
		ON CONFLICT(block_id, code) DO UPDATE SET state = excluded.state, updated_at = excluded.updated_at`,
		blockID, code, state, now)
	return err
}

func (s *SQLiteStore) AddLLMUsage(ctx context.Context, kind, model string, promptTokens, completionTokens int, now int64) error {
	if promptTokens < 0 {
		promptTokens = 0
	}
	if completionTokens < 0 {
		completionTokens = 0
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO llm_usage(kind, model, prompt_tokens, completion_tokens, created_at) VALUES (?,?,?,?,?)`,
		kind, model, promptTokens, completionTokens, now)
	return err
}

func (s *SQLiteStore) LLMUsageTotals(ctx context.Context) (protocol.LLMUsageStats, error) {
	var st protocol.LLMUsageStats
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(prompt_tokens),0), COALESCE(SUM(completion_tokens),0) FROM llm_usage`).
		Scan(&st.Calls, &st.PromptTokens, &st.CompletionTokens)
	if err != nil {
		return st, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT model FROM llm_usage WHERE model <> '' ORDER BY model`)
	if err != nil {
		return st, err
	}
	defer rows.Close()
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			return st, err
		}
		st.Models = append(st.Models, m)
	}
	return st, rows.Err()
}

func (s *SQLiteStore) forIDChunks(ctx context.Context, ids []string, fn func(context.Context, []string) error) error {
	seen := map[string]bool{}
	var uniq []string
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		uniq = append(uniq, id)
	}
	if len(uniq) == 0 {
		return nil
	}
	for start := 0; start < len(uniq); start += sessionLookupChunk {
		end := start + sessionLookupChunk
		if end > len(uniq) {
			end = len(uniq)
		}
		if err := fn(ctx, uniq[start:end]); err != nil {
			return err
		}
	}
	return nil
}
