package adapters

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Cybecho/agentlog/pkg/protocol"
)

// Hermes reads Hermes agent state databases (union, realpath-deduplicated):
//
//	~/.hermes/state.db
//	~/.hermes/profiles/*/state.db
//	<hermes_home>/state.db for every target in ~/.omh/targets.json
//
// Databases are opened with mode=ro and short queries (busy_timeout=3000) so
// a live WAL writer is never blocked. When messages.token_count is NULL
// (cumulative mode) usage is emitted as the difference between the
// session's running totals and the last committed snapshot.
type Hermes struct {
	opts  Options
	z     *Sanitizer
	home  string
	snaps SnapshotStore
}

// NewHermes creates the Hermes adapter. RuntimePaths["hermes"] lists Hermes homes or state.db files.
func NewHermes(opts Options) *Hermes {
	s := opts.Snapshots
	if s == nil {
		s = NewMemorySnapshots()
	}
	home := opts.home()
	return &Hermes{opts: opts, z: NewSanitizer(home), home: home, snaps: s}
}

// Name implements Adapter.
func (a *Hermes) Name() string { return protocol.AgentHermes }

// DBPaths returns the de-duplicated (realpath) list of state databases.
func (a *Hermes) DBPaths() []string {
	var cands []string
	addHome := func(h string) {
		if h == "" {
			return
		}
		h = expandHome(h, a.home)
		if strings.HasSuffix(h, ".db") {
			cands = append(cands, h)
			return
		}
		cands = append(cands, filepath.Join(h, "state.db"))
		if m, _ := filepath.Glob(filepath.Join(h, "profiles", "*", "state.db")); len(m) > 0 {
			sort.Strings(m)
			cands = append(cands, m...)
		}
	}
	if ps, ok := a.opts.RuntimePaths[protocol.AgentHermes]; ok && len(ps) > 0 {
		for _, p := range ps {
			addHome(p)
		}
	} else {
		addHome(filepath.Join(a.home, ".hermes"))
	}
	// Targets registered by oh-my-hermes.
	if b, err := os.ReadFile(filepath.Join(a.home, ".omh", "targets.json")); err == nil {
		var reg struct {
			Targets map[string]struct {
				HermesHome string `json:"hermes_home"`
			} `json:"targets"`
		}
		if json.Unmarshal(b, &reg) == nil {
			keys := make([]string, 0, len(reg.Targets))
			for k := range reg.Targets {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				if h := reg.Targets[k].HermesHome; h != "" {
					cands = append(cands, filepath.Join(expandHome(h, a.home), "state.db"))
				}
			}
		}
	}
	seen := map[string]struct{}{}
	var out []string
	for _, c := range cands {
		if !exists(c) {
			continue
		}
		real, err := filepath.EvalSymlinks(c)
		if err != nil {
			real = c
		}
		if abs, err := filepath.Abs(real); err == nil {
			real = abs
		}
		if _, ok := seen[real]; ok {
			continue
		}
		seen[real] = struct{}{}
		out = append(out, real)
	}
	return out
}

// Detect implements Adapter.
func (a *Hermes) Detect(context.Context) (bool, []string, string) {
	dbs := a.DBPaths()
	if len(dbs) == 0 {
		return false, []string{filepath.Join(a.home, ".hermes", "state.db")}, ModeNone
	}
	return true, dbs, ModeSQLite
}

type hermesSession struct {
	id, source, model, parent, title, cwd, branch, displayName string
	started, ended, lastActivity                               float64
	totals                                                     protocol.TokenUsage
}

func (s hermesSession) activity() int64 {
	for _, v := range []float64{s.lastActivity, s.ended, s.started} {
		if ts := epochFromFloat(v); ts > 0 {
			return ts
		}
	}
	return 0
}

// Scan implements Adapter.
func (a *Hermes) Scan(ctx context.Context, sinceTS int64) (ScanResult, error) {
	return a.scan(ctx, sinceTS, false)
}

// ScanBackfill reconstructs cumulative usage even when a snapshot exists.
func (a *Hermes) ScanBackfill(ctx context.Context, sinceTS int64) (ScanResult, error) {
	return a.scan(ctx, sinceTS, true)
}

func (a *Hermes) scan(ctx context.Context, sinceTS int64, backfill bool) (ScanResult, error) {
	var h health
	installed, dbs, mode := a.Detect(ctx)
	h.Installed, h.Mode = installed, mode
	res := ScanResult{}
	if !installed {
		res.Health = h.RuntimeHealth
		return res, nil
	}
	modes := map[string]bool{}
	for _, dbPath := range dbs {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if err := a.scanDB(ctx, dbPath, sinceTS, backfill, &res, &h, modes); err != nil {
			h.fail(errorf("hermes %s: %v", a.z.HomePath(dbPath), err))
		}
	}
	switch {
	case modes["cumulative"] && modes["per-message"]:
		h.Mode = "sqlite+mixed"
	case modes["per-message"]:
		h.Mode = "sqlite+per-message"
	case modes["cumulative"]:
		h.Mode = "sqlite+" + ModeCumulative
	}
	res.Events = finalizeEvents(res.Events)
	res.Health = h.RuntimeHealth
	return res, nil
}

func (a *Hermes) scanDB(ctx context.Context, dbPath string, sinceTS int64, backfill bool, res *ScanResult, h *health, modes map[string]bool) error {
	db, err := openReadOnly(dbPath)
	if err != nil {
		return err
	}
	defer db.Close()

	scols := tableColumns(ctx, db, "sessions")
	if !scols["id"] {
		return fmt.Errorf("sessions table missing")
	}
	mcols := tableColumns(ctx, db, "messages")
	ucols := tableColumns(ctx, db, "session_model_usage")

	q := fmt.Sprintf(`SELECT id, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s FROM sessions`,
		colOrNull(scols, "source"), colOrNull(scols, "model"), colOrNull(scols, "parent_session_id"),
		colOrNull(scols, "title"), colOrNull(scols, "cwd"), colOrNull(scols, "git_branch"), colOrNull(scols, "display_name"),
		colOrNull(scols, "started_at"), colOrNull(scols, "ended_at"), colOrNull(scols, "last_activity_at"),
		colOrNull(scols, "input_tokens"), colOrNull(scols, "output_tokens"), colOrNull(scols, "cache_read_tokens"),
		colOrNull(scols, "cache_write_tokens"), colOrNull(scols, "reasoning_tokens"))
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return err
	}
	var sessions []hermesSession
	for rows.Next() {
		var s hermesSession
		var source, model, parent, title, cwd, branch, display sql.NullString
		var started, ended, last sql.NullFloat64
		var in, out, cr, cw, rs sql.NullInt64
		if err := rows.Scan(&s.id, &source, &model, &parent, &title, &cwd, &branch, &display, &started, &ended, &last, &in, &out, &cr, &cw, &rs); err != nil {
			h.fail(errorf("hermes session row: %v", err))
			continue
		}
		s.source, s.model, s.parent, s.title = source.String, model.String, parent.String, title.String
		s.cwd, s.branch, s.displayName = cwd.String, branch.String, display.String
		s.started, s.ended, s.lastActivity = started.Float64, ended.Float64, last.Float64
		s.totals = protocol.TokenUsage{Input: nonNeg(in.Int64), Output: nonNeg(out.Int64), CacheRead: nonNeg(cr.Int64), CacheWrite: nonNeg(cw.Int64), Reasoning: nonNeg(rs.Int64)}
		sessions = append(sessions, s)
	}
	rows.Close()
	h.SessionCount += len(sessions)

	// Pre-aggregate message counts and latest timestamps in one covering-index pass
	// over idx_messages_session(session_id, timestamp), avoiding per-session table scans.
	type msgStat struct {
		count  int64
		lastTS float64
	}
	msgStats := map[string]msgStat{}
	if mcols["session_id"] && mcols["timestamp"] {
		if mrows, err := db.QueryContext(ctx, `SELECT session_id, COUNT(*), COALESCE(MAX(timestamp), 0) FROM messages GROUP BY session_id`); err == nil {
			for mrows.Next() {
				var sid string
				var cnt int64
				var last float64
				if mrows.Scan(&sid, &cnt, &last) == nil {
					msgStats[sid] = msgStat{count: cnt, lastTS: last}
				}
			}
			mrows.Close()
		}
	}

	// Pre-load latest model per session in one pass to avoid N+1 queries.
	latestModels := map[string]string{}
	if ucols["session_id"] && ucols["model"] {
		order := "rowid"
		if ucols["last_seen"] {
			order = "last_seen"
		}
		if urows, err := db.QueryContext(ctx, `SELECT session_id, model FROM session_model_usage ORDER BY `+order+` DESC`); err == nil {
			for urows.Next() {
				var sid string
				var m sql.NullString
				if urows.Scan(&sid, &m) == nil && m.String != "" {
					if _, exists := latestModels[sid]; !exists {
						latestModels[sid] = m.String
					}
				}
			}
			urows.Close()
		}
	}

	for _, s := range sessions {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		st := msgStats[s.id]
		if err := a.sessionEvidence(ctx, db, dbPath, s, st.count, st.lastTS, latestModels[s.id], mcols, sinceTS, backfill, res, modes); err != nil {
			h.fail(errorf("hermes session %s: %v", s.id, err))
		}
	}
	return nil
}

func (a *Hermes) sessionEvidence(ctx context.Context, db *sql.DB, dbPath string, s hermesSession, msgCount int64, lastMsgTS float64, preloadedModel string, mcols map[string]bool, sinceTS int64, backfill bool, res *ScanResult, modes map[string]bool) error {
	acc := newAccumulator(protocol.AgentHermes, ParserHermes)
	acc.threadID = s.id
	acc.parentRef = s.parent
	acc.gateway = strings.ToLower(strings.TrimSpace(s.source))
	acc.title = firstNonEmpty(s.title, s.displayName)
	acc.gitBranch = s.branch
	if s.cwd != "" {
		acc.project = a.z.Project(s.cwd)
	}
	acc.touch(epochFromFloat(s.started))
	acc.touch(s.activity())
	if lastMsgTS > 0 {
		acc.touch(epochFromFloat(lastMsgTS))
	}
	activity := acc.last

	// Cumulative snapshot (always consulted so we can tell whether totals moved).
	prev, seq, havePrev, err := a.snaps.GetSnapshot(ctx, dbPath, s.id)
	if err != nil {
		return err
	}
	totalsChanged := !havePrev || prev != s.totals
	if activity < sinceTS && !totalsChanged && !backfill {
		return nil
	}

	model := firstNonEmpty(preloadedModel, s.model)

	if mcols["session_id"] && msgCount > 0 {
		a.messageEvidence(ctx, db, s.id, mcols, acc)
	}

	// Only probe per-message token_count when session totals are zero; avoids
	// scanning large message pages for cumulative sessions (99%+ of Hermes DBs).
	perMessage := false
	if s.totals.Total() == 0 && msgCount > 0 && mcols["session_id"] && mcols["token_count"] {
		var hasTC int
		if err := db.QueryRowContext(ctx, `SELECT 1 FROM messages WHERE session_id = ? AND token_count IS NOT NULL AND token_count > 0 LIMIT 1`, s.id).Scan(&hasTC); err == nil && hasTC == 1 {
			perMessage = true
		}
	}
	if perMessage {
		modes["per-message"] = true
		a.perMessageEvents(ctx, db, s.id, model, sinceTS, res)
	} else {
		modes["cumulative"] = true
		if totalsChanged || backfill {
			diff := protocol.TokenUsage{
				Input: s.totals.Input - prev.Input, Output: s.totals.Output - prev.Output,
				CacheRead: s.totals.CacheRead - prev.CacheRead, CacheWrite: s.totals.CacheWrite - prev.CacheWrite,
				Reasoning: s.totals.Reasoning - prev.Reasoning,
			}
			// Counters only grow; a decrease means a rewind/reset: never emit negatives.
			diff.Input, diff.Output, diff.CacheRead, diff.CacheWrite, diff.Reasoning =
				nonNeg(diff.Input), nonNeg(diff.Output), nonNeg(diff.CacheRead), nonNeg(diff.CacheWrite), nonNeg(diff.Reasoning)
			newSeq := seq + 1
			if !havePrev || backfill {
				diff = s.totals
			}
			if diff.Total() > 0 && (!havePrev || backfill) && mcols["session_id"] && mcols["timestamp"] {
				events, err := hermesBackfillEvents(ctx, db, s.id, model, diff, sinceTS)
				if err != nil {
					return err
				}
				if events != nil {
					res.Events = append(res.Events, events...)
					diff = protocol.TokenUsage{}
				}
			}
			if diff.Total() > 0 {
				ts := activity
				if ts <= 0 {
					ts = fileMTime(dbPath)
				}
				if ts >= sinceTS || (havePrev && !backfill) {
					res.Events = append(res.Events, protocol.UsageEvent{
						Agent:    protocol.AgentHermes,
						ThreadID: s.id,
						// Deterministic from the cumulative total: replaying the same snapshot is idempotent.
						SourceEventID: fmt.Sprintf("snap:%d:%d:%d:%d:%d", s.totals.Input, s.totals.Output, s.totals.CacheRead, s.totals.CacheWrite, s.totals.Reasoning),
						EventTS:       ts,
						Model:         model,
						Tokens:        diff,
						ParserVersion: ParserHermes,
					})
				}
			}
			res.Snapshots = append(res.Snapshots, HermesSnapshot{DBPath: dbPath, SessionID: s.id, Tokens: s.totals, Seq: newSeq})
		}
	}
	acc.seq = activity*1000 + msgCount%1000
	res.Sessions = append(res.Sessions, acc.meta(a.z))
	return nil
}

// hermesBackfillEvents apportions each counter across activity buckets. A nil
// result indicates no usable timestamps; an empty non-nil result means filtered.
func hermesBackfillEvents(ctx context.Context, db *sql.DB, sid, model string, total protocol.TokenUsage, since int64) ([]protocol.UsageEvent, error) {
	rows, err := db.QueryContext(ctx, `SELECT timestamp FROM messages WHERE session_id = ? AND timestamp IS NOT NULL ORDER BY timestamp`, sid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type bucket struct {
		start, end int64
		count      int64
	}
	var buckets []bucket
	var count int64
	for rows.Next() {
		var value sql.NullFloat64
		if err := rows.Scan(&value); err != nil {
			continue
		}
		ts := epochFromFloat(value.Float64)
		if !value.Valid || ts <= 0 {
			continue
		}
		n := len(buckets)
		if n == 0 || ts-buckets[n-1].end > 900 || time.Unix(ts, 0).In(time.Local).Format("2006-01-02") != time.Unix(buckets[n-1].end, 0).In(time.Local).Format("2006-01-02") || time.Unix(ts, 0).UTC().Format("2006-01-02") != time.Unix(buckets[n-1].end, 0).UTC().Format("2006-01-02") {
			buckets = append(buckets, bucket{start: ts})
		}
		b := &buckets[len(buckets)-1]
		b.end = ts
		b.count++
		count++
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if count == 0 {
		return nil, nil
	}
	events := make([]protocol.UsageEvent, 0, len(buckets))
	left := total
	share := func(v, n int64) int64 { return (v/count)*n + (v%count)*n/count }
	for i, b := range buckets {
		u := left
		if i != len(buckets)-1 {
			u = protocol.TokenUsage{Input: share(total.Input, b.count), Output: share(total.Output, b.count), CacheRead: share(total.CacheRead, b.count), CacheWrite: share(total.CacheWrite, b.count), Reasoning: share(total.Reasoning, b.count)}
		}
		left.Input -= u.Input
		left.Output -= u.Output
		left.CacheRead -= u.CacheRead
		left.CacheWrite -= u.CacheWrite
		left.Reasoning -= u.Reasoning
		if b.end >= since {
			events = append(events, protocol.UsageEvent{Agent: protocol.AgentHermes, ThreadID: sid, SourceEventID: fmt.Sprintf("hermes-backfill:%s:%d", sid, b.start), EventTS: b.end, Model: model, Tokens: u, ParserVersion: ParserHermes})
		}
	}
	return events, nil
}

var hermesWriteTools = map[string]bool{"write_file": true, "edit_file": true, "patch": true, "apply_patch": true, "replace_in_file": true, "create_file": true, "str_replace": true, "write": true, "edit": true}

func (a *Hermes) messageEvidence(ctx context.Context, db *sql.DB, sid string, mcols map[string]bool, acc *accumulator) {
	if mcols["role"] && mcols["content"] {
		var first, last sql.NullString
		_ = db.QueryRowContext(ctx, `SELECT SUBSTR(content, 1, 2000) FROM messages WHERE session_id = ? AND role = 'user' AND content IS NOT NULL AND content <> '' ORDER BY id ASC LIMIT 1`, sid).Scan(&first)
		_ = db.QueryRowContext(ctx, `SELECT SUBSTR(content, -2000) FROM messages WHERE session_id = ? AND role = 'assistant' AND content IS NOT NULL AND content <> '' ORDER BY id DESC LIMIT 1`, sid).Scan(&last)
		acc.firstReq = hermesText(first.String)
		acc.lastReply = hermesText(last.String)
	}
	if mcols["role"] && mcols["tool_name"] {
		if rows, err := db.QueryContext(ctx, `SELECT tool_name, COUNT(*) FROM (SELECT tool_name FROM messages WHERE session_id = ? AND role = 'tool' AND tool_name IS NOT NULL ORDER BY id DESC LIMIT 100) GROUP BY tool_name`, sid); err == nil {
			for rows.Next() {
				var name string
				var n int
				if rows.Scan(&name, &n) == nil {
					acc.tools[name] += n
				}
			}
			rows.Close()
		}
	}
	callTools := map[string]int{}
	if mcols["tool_calls"] {
		// Include role = 'assistant' when available so SQLite hits the partial index
		// idx_messages_assistant_calls_by_session instead of scanning tool-output pages.
		q := `SELECT tool_calls FROM messages WHERE session_id = ? AND tool_calls IS NOT NULL AND tool_calls <> '' ORDER BY id DESC LIMIT 50`
		if mcols["role"] {
			q = `SELECT tool_calls FROM messages WHERE session_id = ? AND role = 'assistant' AND tool_calls IS NOT NULL AND tool_calls <> '' ORDER BY id DESC LIMIT 50`
		}
		if rows, err := db.QueryContext(ctx, q, sid); err == nil {
			for rows.Next() {
				var raw string
				if rows.Scan(&raw) != nil {
					continue
				}
				var calls []struct {
					Name     string `json:"name"`
					Function struct {
						Name      string `json:"name"`
						Arguments any    `json:"arguments"`
					} `json:"function"`
					Arguments any `json:"arguments"`
				}
				if json.Unmarshal([]byte(raw), &calls) != nil {
					continue
				}
				for _, c := range calls {
					name := firstNonEmpty(c.Function.Name, c.Name)
					if name != "" {
						callTools[name]++
					}
					if !hermesWriteTools[name] {
						continue
					}
					args := parseArgs(c.Function.Arguments)
					if args == nil {
						args = parseArgs(c.Arguments)
					}
					for _, p := range pathArgs(args) {
						acc.file(p)
					}
				}
			}
			rows.Close()
		}
	}
	if len(acc.tools) == 0 {
		for k, v := range callTools {
			acc.tools[k] += v
		}
	}
}

func (a *Hermes) perMessageEvents(ctx context.Context, db *sql.DB, sid, model string, sinceTS int64, res *ScanResult) {
	rows, err := db.QueryContext(ctx, `SELECT id, role, timestamp, token_count FROM messages WHERE session_id = ? AND token_count IS NOT NULL AND timestamp >= ? ORDER BY id`, sid, sinceTS)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var role string
		var ts float64
		var tc int64
		if rows.Scan(&id, &role, &ts, &tc) != nil || tc <= 0 {
			continue
		}
		u := protocol.TokenUsage{}
		if role == "assistant" {
			u.Output = tc
		} else {
			u.Input = tc
		}
		res.Events = append(res.Events, protocol.UsageEvent{
			Agent: protocol.AgentHermes, ThreadID: sid, SourceEventID: fmt.Sprintf("msg:%d", id),
			EventTS: epochFromFloat(ts), Model: model, Tokens: u, ParserVersion: ParserHermes,
		})
	}
}

// hermesText unwraps JSON-encoded content arrays when present.
func hermesText(s string) string {
	t := strings.TrimSpace(s)
	if strings.HasPrefix(t, "[") {
		if txt := textOf(json.RawMessage(t)); txt != "" {
			return txt
		}
	}
	return s
}
