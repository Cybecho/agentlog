package store

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"

	"github.com/Cybecho/agentlog/pkg/protocol"
)

// Hermes reports cumulative session totals. Collectors emit
//
//	snap:I:O:CR:CW:R          - delta since the collector's last snapshot, the
//	                            cumulative total it was taken at is in the ID
//	hermes-backfill:<sid>:<b> - the full cumulative total apportioned over buckets
//
// A full or --since rescan, or a collector that lost its snapshots, re-reports
// the whole total (backfill buckets, or a full-size snap for sessions without
// message timestamps) while earlier deltas stay stored, so usage counted twice.
// Old collectors keep sending this, so the server reconciles per
// (collector, agent=hermes, thread):
//
//	B        = per-field sum of hermes-backfill events (as reported)
//	covered  = B
//	(per group: prompt = input+cache_read+cache_write, output = output+reasoning)
//	for snaps ordered by cumulative total:
//	    effective = max(0, cum - max(covered, cum - reported_delta))
//	    covered   = max(covered, cum)
//
// The result never exceeds what was reported and never exceeds max(B, max cum).
// Reported values live in hermes_reported_events; usage_events holds the
// effective values. Recomputing is idempotent, and copying the reported values
// back reverts it. Rows are never deleted.
//
// Assumes counters only grow. A session whose totals went down (rewind or reset)
// is under-counted, and a since-filtered backfill that covers only recent
// buckets is treated as if it covered the start of the session.

const (
	hermesSnapPrefix     = "snap:"
	hermesBackfillPrefix = "hermes-backfill:"
)

// HermesReconcileStats reports what a reconciliation pass changed.
type HermesReconcileStats struct {
	Threads     int                 // threads examined
	RowsChanged int                 // usage_events rows whose tokens changed
	Before      protocol.TokenUsage // stored totals of the changed rows before
	After       protocol.TokenUsage // ... and after
}

func parseHermesSnapID(id string) (protocol.TokenUsage, bool) {
	if !strings.HasPrefix(id, hermesSnapPrefix) {
		return protocol.TokenUsage{}, false
	}
	parts := strings.Split(id[len(hermesSnapPrefix):], ":")
	if len(parts) != 5 {
		return protocol.TokenUsage{}, false
	}
	var v [5]int64
	for i, p := range parts {
		n, err := strconv.ParseInt(p, 10, 64)
		if err != nil || n < 0 {
			return protocol.TokenUsage{}, false
		}
		v[i] = n
	}
	return protocol.TokenUsage{Input: v[0], Output: v[1], CacheRead: v[2], CacheWrite: v[3], Reasoning: v[4]}, true
}

type hermesRow struct {
	id       string
	reported protocol.TokenUsage
}

type hermesSnap struct {
	id       string
	cum, rep protocol.TokenUsage
}

// effectiveHermes computes the effective tokens per source_event_id. Rows that
// are neither snap: nor hermes-backfill: keep their reported value.
func effectiveHermes(rows []hermesRow) map[string]protocol.TokenUsage {
	out := make(map[string]protocol.TokenUsage, len(rows))
	var covered protocol.TokenUsage
	var snaps []hermesSnap
	for _, r := range rows {
		out[r.id] = r.reported
		if strings.HasPrefix(r.id, hermesBackfillPrefix) {
			covered.Add(r.reported)
		} else if cum, ok := parseHermesSnapID(r.id); ok {
			snaps = append(snaps, hermesSnap{r.id, cum, r.reported})
		}
	}
	sort.Slice(snaps, func(i, j int) bool {
		a, b := snaps[i].cum, snaps[j].cum
		if a.Total() != b.Total() {
			return a.Total() < b.Total()
		}
		return snaps[i].id < snaps[j].id
	})
	// Older collectors split a session differently (cache reads inside input,
	// reasoning inside output), so coverage is tracked per group, not per field.
	coveredPrompt := covered.Input + covered.CacheRead + covered.CacheWrite
	coveredOutput := covered.Output + covered.Reasoning
	for _, s := range snaps {
		eff := s.rep
		group(s.cum.Input+s.cum.CacheRead+s.cum.CacheWrite, &coveredPrompt, &eff.Input, &eff.CacheRead, &eff.CacheWrite)
		group(s.cum.Output+s.cum.Reasoning, &coveredOutput, &eff.Output, &eff.Reasoning)
		out[s.id] = eff
	}
	capHermesThread(out, covered, snaps)
	return out
}

// capMeasure is the all-counters size used by the thread cap: I+O+CR+CW.
func capMeasure(u protocol.TokenUsage) int64 {
	return u.Input + u.Output + u.CacheRead + u.CacheWrite
}

// capHermesThread is a final per-thread backstop for threads with backfill
// rows. Hermes sometimes moves tokens between categories between a snapshot
// and a later backfill, so coverage tracked by category can leave overlap. The
// thread's total (backfill B plus effective snaps) must not exceed
// max(B, largest snapshot cumulative), both measured as I+O+CR+CW. Only snap
// rows are reduced, lowest cumulative first (they overlap the range the
// backfill covers), counters in the order input, cache_read, cache_write,
// output. Backfill rows and reasoning are never reduced. Threads without
// backfill are left unchanged. The result depends only on the reported rows,
// so recomputing from originals stays idempotent.
func capHermesThread(out map[string]protocol.TokenUsage, backfill protocol.TokenUsage, snaps []hermesSnap) {
	if len(snaps) == 0 || !hasBackfill(out) {
		return
	}
	limit := capMeasure(backfill)
	total := limit
	for _, s := range snaps {
		limit = max(limit, capMeasure(s.cum))
		total += capMeasure(out[s.id])
	}
	excess := total - limit
	for _, s := range snaps { // already sorted by cumulative total, ascending
		if excess <= 0 {
			break
		}
		eff := out[s.id]
		for _, f := range []*int64{&eff.Input, &eff.CacheRead, &eff.CacheWrite, &eff.Output} {
			cut := min(*f, excess)
			*f -= cut
			excess -= cut
		}
		out[s.id] = eff
	}
}

func hasBackfill(out map[string]protocol.TokenUsage) bool {
	for id := range out {
		if strings.HasPrefix(id, hermesBackfillPrefix) {
			return true
		}
	}
	return false
}

// group lowers the reported fields of one snapshot, proportionally, to the part
// of the group's cumulative total cum that is not covered yet.
func group(cum int64, covered *int64, fields ...*int64) {
	var rep int64
	for _, f := range fields {
		rep += *f
	}
	eff := max(0, cum-max(*covered, cum-rep))
	*covered = max(*covered, cum)
	if eff >= rep {
		return
	}
	left := eff
	for _, f := range fields {
		v := int64(float64(*f) * float64(eff) / float64(rep))
		v = min(v, *f, left)
		*f = v
		left -= v
	}
	for _, f := range fields { // rounding remainder
		if left > 0 && *f > 0 {
			*f += left
			left = 0
		}
	}
}

type queryExecer interface {
	execer
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

const upsertHermesReportedSQL = `INSERT INTO hermes_reported_events(collector_id, agent, thread_id, source_event_id,
	input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens, reported_at)
	VALUES (?,?,?,?,?,?,?,?,?,?)
	ON CONFLICT(collector_id, agent, thread_id, source_event_id) DO UPDATE SET
		input_tokens = excluded.input_tokens, output_tokens = excluded.output_tokens,
		cache_read_tokens = excluded.cache_read_tokens, cache_write_tokens = excluded.cache_write_tokens,
		reasoning_tokens = excluded.reasoning_tokens, reported_at = excluded.reported_at`

// reconcileHermesIngest records the reported Hermes values of a batch and
// reconciles every touched thread. It runs in the ingest transaction, after
// upsertEvents has written the reported values to usage_events.
func reconcileHermesIngest(ctx context.Context, tx queryExecer, collectorID string, events []protocol.UsageEvent, now int64) (HermesReconcileStats, error) {
	var st HermesReconcileStats
	threads := map[string]struct{}{}
	for _, e := range events {
		if e.Agent != protocol.AgentHermes {
			continue
		}
		t := e.Tokens
		if _, err := tx.ExecContext(ctx, upsertHermesReportedSQL, collectorID, e.Agent, e.ThreadID, e.SourceEventID,
			t.Input, t.Output, t.CacheRead, t.CacheWrite, t.Reasoning, now); err != nil {
			return st, fmt.Errorf("record hermes reported event: %w", err)
		}
		threads[e.ThreadID] = struct{}{}
	}
	ids := make([]string, 0, len(threads))
	for id := range threads {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if err := reconcileHermesThread(ctx, tx, collectorID, id, &st); err != nil {
			return st, err
		}
	}
	return st, nil
}

func reconcileHermesThread(ctx context.Context, tx queryExecer, collectorID, threadID string, st *HermesReconcileStats) error {
	rows, err := tx.QueryContext(ctx, `SELECT r.source_event_id,
		r.input_tokens, r.output_tokens, r.cache_read_tokens, r.cache_write_tokens, r.reasoning_tokens,
		u.input_tokens, u.output_tokens, u.cache_read_tokens, u.cache_write_tokens, u.reasoning_tokens
		FROM hermes_reported_events r
		JOIN usage_events u ON u.collector_id = r.collector_id AND u.agent = r.agent
			AND u.thread_id = r.thread_id AND u.source_event_id = r.source_event_id
		WHERE r.collector_id = ? AND r.agent = ? AND r.thread_id = ?`, collectorID, protocol.AgentHermes, threadID)
	if err != nil {
		return fmt.Errorf("load hermes thread: %w", err)
	}
	var reported []hermesRow
	stored := map[string]protocol.TokenUsage{}
	for rows.Next() {
		var r hermesRow
		var u protocol.TokenUsage
		if err := rows.Scan(&r.id, &r.reported.Input, &r.reported.Output, &r.reported.CacheRead, &r.reported.CacheWrite, &r.reported.Reasoning,
			&u.Input, &u.Output, &u.CacheRead, &u.CacheWrite, &u.Reasoning); err != nil {
			rows.Close()
			return err
		}
		reported = append(reported, r)
		stored[r.id] = u
	}
	if err := rows.Close(); err != nil {
		return err
	}
	st.Threads++
	eff := effectiveHermes(reported)
	ids := make([]string, 0, len(eff))
	for id := range eff {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		want, have := eff[id], stored[id]
		if want == have {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE usage_events SET input_tokens = ?, output_tokens = ?,
			cache_read_tokens = ?, cache_write_tokens = ?, reasoning_tokens = ?
			WHERE collector_id = ? AND agent = ? AND thread_id = ? AND source_event_id = ?`,
			want.Input, want.Output, want.CacheRead, want.CacheWrite, want.Reasoning,
			collectorID, protocol.AgentHermes, threadID, id); err != nil {
			return fmt.Errorf("update hermes effective tokens: %w", err)
		}
		st.RowsChanged++
		st.Before.Add(have)
		st.After.Add(want)
	}
	return nil
}

// ReconcileHermesUsage recomputes effective Hermes tokens for every stored
// thread. It is idempotent: after the first pass it changes nothing. OpenSQLite
// runs it at startup and logs what changed.
func (s *SQLiteStore) ReconcileHermesUsage(ctx context.Context) (HermesReconcileStats, error) {
	var st HermesReconcileStats
	var recovered int64
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		// Rows stored while a pre-v6 binary ran (rollback) hold reported values.
		// INSERT OR IGNORE adds only missing keys; existing reported rows are kept.
		res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO hermes_reported_events(collector_id, agent, thread_id, source_event_id,
			input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens, reported_at)
			SELECT collector_id, agent, thread_id, source_event_id,
			input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens, 0
			FROM usage_events WHERE agent = ?`, protocol.AgentHermes)
		if err != nil {
			return err
		}
		recovered, _ = res.RowsAffected()
		rows, err := tx.QueryContext(ctx, `SELECT DISTINCT collector_id, thread_id FROM hermes_reported_events WHERE agent = ? ORDER BY 1, 2`, protocol.AgentHermes)
		if err != nil {
			return err
		}
		type key struct{ collector, thread string }
		var keys []key
		for rows.Next() {
			var k key
			if err := rows.Scan(&k.collector, &k.thread); err != nil {
				rows.Close()
				return err
			}
			keys = append(keys, k)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, k := range keys {
			if err := reconcileHermesThread(ctx, tx, k.collector, k.thread, &st); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return HermesReconcileStats{}, fmt.Errorf("store: reconcile hermes usage: %w", err)
	}
	level := slog.LevelDebug
	if st.RowsChanged > 0 || recovered > 0 {
		level = slog.LevelInfo
	}
	slog.Default().Log(ctx, level, "hermes usage reconciled",
		"threads", st.Threads, "reported_rows_recovered", recovered, "rows_changed", st.RowsChanged,
		"tokens_before", st.Before.Total(), "tokens_after", st.After.Total(),
		"tokens_removed", st.Before.Total()-st.After.Total())
	return st, nil
}
