package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/Cybecho/agentlog/pkg/protocol"

	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

const (
	settingsKey  = "server_settings"
	adminAuthKey = "admin_auth"
)

// SQLiteStore is the SQLite (WAL) implementation of Repository.
type SQLiteStore struct {
	db  *sql.DB
	now func() time.Time
}

var _ Repository = (*SQLiteStore)(nil)

// OpenSQLite opens (or creates) the database at path with WAL mode,
// busy_timeout=5000, foreign_keys=ON, synchronous=NORMAL, a 32 MB page cache,
// in-memory temp storage and 128 MB mmap, then applies pending migrations.
func OpenSQLite(ctx context.Context, path string) (*SQLiteStore, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("store: empty database path")
	}
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "foreign_keys(ON)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "cache_size(-32000)")   // ~32 MB page cache per connection
	q.Add("_pragma", "temp_store(MEMORY)")   // sorts / temp b-trees in RAM
	q.Add("_pragma", "mmap_size(134217728)") // 128 MB memory-mapped reads
	q.Set("_txlock", "immediate")
	dsn := "file:" + path + "?" + q.Encode()

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open: %w", err)
	}
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(8)
	db.SetConnMaxIdleTime(5 * time.Minute)

	s := &SQLiteStore{db: db, now: time.Now}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("store: ping: %w", err)
	}
	if err := s.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	if _, err := s.ReconcileHermesUsage(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *SQLiteStore) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version    INTEGER PRIMARY KEY,
		applied_at INTEGER NOT NULL
	)`); err != nil {
		return fmt.Errorf("store: create schema_migrations: %w", err)
	}
	for i, stmt := range migrations {
		version := i + 1
		err := s.withTx(ctx, func(tx *sql.Tx) error {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, version).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				return nil
			}
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version, applied_at) VALUES (?, ?)`, version, s.now().Unix())
			return err
		})
		if err != nil {
			return fmt.Errorf("store: migration v%d: %w", version, err)
		}
	}
	return nil
}

// SchemaVersion returns the highest applied migration version.
func (s *SQLiteStore) SchemaVersion(ctx context.Context) (int, error) {
	var v sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&v)
	return int(v.Int64), err
}

func (s *SQLiteStore) withTx(ctx context.Context, fn func(tx *sql.Tx) error) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback()
			panic(p)
		}
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Ping checks database connectivity.
func (s *SQLiteStore) Ping(ctx context.Context) error {
	var one int
	return s.db.QueryRowContext(ctx, `SELECT 1`).Scan(&one)
}

// Close closes the database.
func (s *SQLiteStore) Close() error { return s.db.Close() }

// ---------------------------------------------------------------- collectors

const collectorCols = `id, name, color, hostname, last_ip, os, arch, collector_version, token_hash,
	approved, revoked, paused, outbox_pending, last_heartbeat_at, last_ingest_at,
	last_error, runtimes_json, created_at`

type rowScanner interface{ Scan(dest ...any) error }

func scanCollector(r rowScanner) (Collector, error) {
	var c Collector
	var approved, revoked, paused int
	var runtimes string
	if err := r.Scan(&c.ID, &c.Name, &c.Color, &c.Hostname, &c.LastIP, &c.OS, &c.Arch, &c.CollectorVersion,
		&c.TokenHash, &approved, &revoked, &paused, &c.OutboxPending, &c.LastHeartbeatAt,
		&c.LastIngestAt, &c.LastError, &runtimes, &c.CreatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return c, ErrNotFound
		}
		return c, err
	}
	c.Approved, c.Revoked, c.Paused = approved != 0, revoked != 0, paused != 0
	if runtimes != "" && runtimes != "{}" && runtimes != "null" {
		_ = json.Unmarshal([]byte(runtimes), &c.Runtimes)
	}
	return c, nil
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil || string(b) == "null" {
		return "{}"
	}
	return string(b)
}

// GetCollector returns a collector by ID.
func (s *SQLiteStore) GetCollector(ctx context.Context, id string) (Collector, error) {
	return scanCollector(s.db.QueryRowContext(ctx, `SELECT `+collectorCols+` FROM collectors WHERE id = ?`, id))
}

// GetCollectorByTokenHash returns the collector owning the given token hash.
func (s *SQLiteStore) GetCollectorByTokenHash(ctx context.Context, tokenHash string) (Collector, error) {
	if tokenHash == "" {
		return Collector{}, ErrNotFound
	}
	return scanCollector(s.db.QueryRowContext(ctx, `SELECT `+collectorCols+` FROM collectors WHERE token_hash = ?`, tokenHash))
}

// ListCollectors returns all collectors ordered by creation time.
func (s *SQLiteStore) ListCollectors(ctx context.Context) ([]Collector, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+collectorCols+` FROM collectors ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Collector
	for rows.Next() {
		c, err := scanCollector(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ApproveCollector marks a collector approved and sets its display name/color.
// Empty name or color keeps the current value.
func (s *SQLiteStore) ApproveCollector(ctx context.Context, id, name, color string) (Collector, error) {
	var out Collector
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE collectors SET approved = 1,
			name = CASE WHEN ? <> '' THEN ? ELSE name END,
			color = CASE WHEN ? <> '' THEN ? ELSE color END
			WHERE id = ?`, name, name, color, color, id)
		if err != nil {
			return err
		}
		if err := requireAffected(res); err != nil {
			return err
		}
		out, err = scanCollector(tx.QueryRowContext(ctx, `SELECT `+collectorCols+` FROM collectors WHERE id = ?`, id))
		return err
	})
	return out, err
}

// UpdateCollector updates a collector's display name and color.
// Empty name or color keeps the current value.
func (s *SQLiteStore) UpdateCollector(ctx context.Context, id, name, color string) (Collector, error) {
	var out Collector
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE collectors SET
			name = CASE WHEN ? <> '' THEN ? ELSE name END,
			color = CASE WHEN ? <> '' THEN ? ELSE color END
			WHERE id = ?`, name, name, color, color, id)
		if err != nil {
			return err
		}
		if err := requireAffected(res); err != nil {
			return err
		}
		out, err = scanCollector(tx.QueryRowContext(ctx, `SELECT `+collectorCols+` FROM collectors WHERE id = ?`, id))
		return err
	})
	return out, err
}

// UpdateCollectorIP records the collector's most recently observed remote IP.
func (s *SQLiteStore) UpdateCollectorIP(ctx context.Context, id, ip string) error {
	if ip == "" {
		return nil
	}
	res, err := s.db.ExecContext(ctx, `UPDATE collectors SET last_ip = ? WHERE id = ?`, ip, id)
	if err != nil {
		return err
	}
	return requireAffected(res)
}

func requireAffected(res sql.Result) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// RevokeCollector permanently revokes a collector's token.
func (s *SQLiteStore) RevokeCollector(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE collectors SET revoked = 1 WHERE id = ?`, id)
	if err != nil {
		return err
	}
	return requireAffected(res)
}

// RotateCollectorToken replaces the token hash of a collector.
func (s *SQLiteStore) RotateCollectorToken(ctx context.Context, id, newTokenHash string) error {
	if newTokenHash == "" {
		return errors.New("store: empty token hash")
	}
	res, err := s.db.ExecContext(ctx, `UPDATE collectors SET token_hash = ? WHERE id = ?`, newTokenHash, id)
	if err != nil {
		return err
	}
	return requireAffected(res)
}

// DeleteCollector removes a collector and (via cascade) its sessions/events.
func (s *SQLiteStore) DeleteCollector(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM collectors WHERE id = ?`, id)
	if err != nil {
		return err
	}
	return requireAffected(res)
}

// ---------------------------------------------------------------- pairing

// CreatePairingCode stores a new pairing code. Expired codes are purged.
func (s *SQLiteStore) CreatePairingCode(ctx context.Context, code string, expiresAt int64, options ...PairingOptions) error {
	opt := PairingOptions{AutoApprove: true}
	if len(options) > 0 {
		opt = options[0]
	}
	return s.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM pairing_codes WHERE expires_at < ?`, s.now().Add(-24*time.Hour).Unix()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO pairing_codes(code, expires_at, name, color, auto_approve) VALUES (?, ?, ?, ?, ?)`, code, expiresAt, opt.Name, opt.Color, b2i(opt.AutoApprove))
		if err != nil && isConstraintErr(err) {
			return ErrDuplicateKey
		}
		return err
	})
}

func isConstraintErr(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "constraint")
}

// RegisterCollectorWithCode consumes a one-time pairing code and inserts the collector.
func (s *SQLiteStore) RegisterCollectorWithCode(ctx context.Context, code string, now int64, c Collector) error {
	if c.ID == "" || c.TokenHash == "" {
		return errors.New("store: collector id and token hash are required")
	}
	return s.withTx(ctx, func(tx *sql.Tx) error {
		var expiresAt int64
		var usedAt sql.NullInt64
		var name, color string
		var autoApprove bool
		err := tx.QueryRowContext(ctx, `SELECT expires_at, used_at, name, color, auto_approve FROM pairing_codes WHERE code = ?`, code).Scan(&expiresAt, &usedAt, &name, &color, &autoApprove)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrInvalidCode
		}
		if err != nil {
			return err
		}
		if usedAt.Valid {
			return ErrCodeUsed
		}
		if now >= expiresAt {
			return ErrCodeExpired
		}
		res, err := tx.ExecContext(ctx, `UPDATE pairing_codes SET used_at = ? WHERE code = ? AND used_at IS NULL`, now, code)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrCodeUsed
		}
		if name != "" {
			c.Name = name
		}
		if color != "" {
			c.Color = color
		}
		c.Approved = c.Approved || autoApprove
		if c.CreatedAt == 0 {
			c.CreatedAt = now
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO collectors(`+collectorCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			c.ID, c.Name, c.Color, c.Hostname, c.LastIP, c.OS, c.Arch, c.CollectorVersion, c.TokenHash,
			b2i(c.Approved), b2i(c.Revoked), b2i(c.Paused), c.OutboxPending, c.LastHeartbeatAt,
			c.LastIngestAt, c.LastError, mustJSON(c.Runtimes), c.CreatedAt)
		if isConstraintErr(err) {
			return ErrDuplicateKey
		}
		return err
	})
}

// ---------------------------------------------------------------- ingest

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// preparer is implemented by *sql.Tx (and *sql.DB).
type preparer interface {
	PrepareContext(ctx context.Context, query string) (*sql.Stmt, error)
}

// batchExec returns an exec function for query. For batches (n > 1) on an
// execer that supports PrepareContext the statement is prepared once and
// reused; the returned closer must always be called.
func batchExec(ctx context.Context, x execer, query string, n int) (func(args ...any) (sql.Result, error), func(), error) {
	if p, ok := x.(preparer); ok && n > 1 {
		stmt, err := p.PrepareContext(ctx, query)
		if err != nil {
			return nil, nil, err
		}
		return func(args ...any) (sql.Result, error) { return stmt.ExecContext(ctx, args...) },
			func() { _ = stmt.Close() }, nil
	}
	return func(args ...any) (sql.Result, error) { return x.ExecContext(ctx, query, args...) }, func() {}, nil
}

const upsertSessionSQL = `INSERT INTO sessions(collector_id, agent, thread_id, parent_ref, source_seq,
	parser_version, project, title, gateway, started_at, last_activity_at, evidence_json, outcome, updated_at)
	VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)
	ON CONFLICT(collector_id, agent, thread_id) DO UPDATE SET
		parent_ref = excluded.parent_ref,
		source_seq = excluded.source_seq,
		parser_version = excluded.parser_version,
		project = excluded.project,
		title = excluded.title,
		gateway = excluded.gateway,
		started_at = excluded.started_at,
		last_activity_at = excluded.last_activity_at,
		evidence_json = excluded.evidence_json,
		outcome = CASE WHEN excluded.outcome <> '' THEN excluded.outcome ELSE sessions.outcome END,
		updated_at = excluded.updated_at
	WHERE excluded.source_seq >= sessions.source_seq`

func upsertSessions(ctx context.Context, x execer, collectorID string, sessions []protocol.SessionMeta, now int64) (accepted, stale int, err error) {
	if len(sessions) == 0 {
		return 0, 0, nil
	}
	exec, done, err := batchExec(ctx, x, upsertSessionSQL, len(sessions))
	if err != nil {
		return 0, 0, err
	}
	defer done()
	for _, m := range sessions {
		if err := m.Validate(); err != nil {
			return 0, 0, err
		}
		res, err := exec(collectorID, m.Agent, m.ThreadID, m.ParentRef,
			m.SourceSeq, m.ParserVersion, m.Project, m.Title, m.Gateway, m.StartedAt, m.LastActivityAt,
			mustJSON(m.Evidence), normalizeOutcome(m.Outcome), now)
		if err != nil {
			return 0, 0, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, 0, err
		}
		if n == 0 {
			stale++
		} else {
			accepted++
		}
	}
	return accepted, stale, nil
}

const upsertEventSQL = `INSERT INTO usage_events(collector_id, agent, thread_id, source_event_id, event_ts,
	model, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens,
	tool_counts_json, error_count, snippet, parser_version)
	VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
	ON CONFLICT(collector_id, agent, thread_id, source_event_id) DO UPDATE SET
		event_ts = excluded.event_ts,
		model = excluded.model,
		input_tokens = excluded.input_tokens,
		output_tokens = excluded.output_tokens,
		cache_read_tokens = excluded.cache_read_tokens,
		cache_write_tokens = excluded.cache_write_tokens,
		reasoning_tokens = excluded.reasoning_tokens,
		tool_counts_json = excluded.tool_counts_json,
		error_count = excluded.error_count,
		snippet = excluded.snippet,
		parser_version = excluded.parser_version`

func upsertEvents(ctx context.Context, x execer, collectorID string, events []protocol.UsageEvent) (int, error) {
	if len(events) == 0 {
		return 0, nil
	}
	exec, done, err := batchExec(ctx, x, upsertEventSQL, len(events))
	if err != nil {
		return 0, err
	}
	defer done()
	n := 0
	for _, e := range events {
		if err := e.Validate(); err != nil {
			return 0, err
		}
		t := e.Tokens
		if _, err := exec(collectorID, e.Agent, e.ThreadID, e.SourceEventID,
			e.EventTS, e.Model, t.Input, t.Output, t.CacheRead, t.CacheWrite, t.Reasoning,
			mustJSON(e.ToolCounts), e.ErrorCount, e.Snippet, e.ParserVersion); err != nil {
			return 0, err
		}
		n++
	}
	return n, nil
}

// UpsertSessions upserts sessions, ignoring stale ones (existing source_seq > new).
func (s *SQLiteStore) UpsertSessions(ctx context.Context, collectorID string, sessions []protocol.SessionMeta) (accepted, stale int, err error) {
	err = s.withTx(ctx, func(tx *sql.Tx) error {
		accepted, stale, err = upsertSessions(ctx, tx, collectorID, sessions, s.now().Unix())
		return err
	})
	if err != nil {
		return 0, 0, err
	}
	return accepted, stale, nil
}

// UpsertEvents idempotently upserts usage events.
func (s *SQLiteStore) UpsertEvents(ctx context.Context, collectorID string, events []protocol.UsageEvent) (int, error) {
	var n int
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var err error
		if n, err = upsertEvents(ctx, tx, collectorID, events); err != nil {
			return err
		}
		_, err = reconcileHermesIngest(ctx, tx, collectorID, events, s.now().Unix())
		return err
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// Ingest applies one collector batch atomically.
func (s *SQLiteStore) Ingest(ctx context.Context, collectorID string, hb *protocol.HeartbeatPayload,
	sessions []protocol.SessionMeta, events []protocol.UsageEvent, now int64) (IngestResult, error) {
	var r IngestResult
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var res sql.Result
		var err error
		if hb != nil {
			res, err = tx.ExecContext(ctx, `UPDATE collectors SET
				collector_version = CASE WHEN ? <> '' THEN ? ELSE collector_version END,
				hostname = CASE WHEN ? <> '' THEN ? ELSE hostname END,
				os = CASE WHEN ? <> '' THEN ? ELSE os END,
				arch = CASE WHEN ? <> '' THEN ? ELSE arch END,
				outbox_pending = ?, paused = ?, last_error = ?, runtimes_json = ?,
				last_heartbeat_at = ?, last_ingest_at = ?
				WHERE id = ?`,
				hb.CollectorVersion, hb.CollectorVersion, hb.Hostname, hb.Hostname, hb.OS, hb.OS,
				hb.Arch, hb.Arch, hb.OutboxPending, b2i(hb.Paused), hb.LastError, mustJSON(hb.Runtimes),
				now, now, collectorID)
		} else {
			res, err = tx.ExecContext(ctx, `UPDATE collectors SET last_ingest_at = ? WHERE id = ?`, now, collectorID)
		}
		if err != nil {
			return err
		}
		if err := requireAffected(res); err != nil {
			return err
		}
		r.AcceptedSessions, r.IgnoredStaleSessions, err = upsertSessions(ctx, tx, collectorID, sessions, now)
		if err != nil {
			return err
		}
		if r.AcceptedEvents, err = upsertEvents(ctx, tx, collectorID, events); err != nil {
			return err
		}
		_, err = reconcileHermesIngest(ctx, tx, collectorID, events, now)
		return err
	})
	if err != nil {
		return IngestResult{}, err
	}
	return r, nil
}

// ---------------------------------------------------------------- queries

const sessionCols = `collector_id, agent, thread_id, parent_ref, source_seq, parser_version, project, title,
		gateway, started_at, last_activity_at, evidence_json, outcome`

func scanSessions(rows *sql.Rows, out []protocol.SessionMeta) ([]protocol.SessionMeta, error) {
	defer rows.Close()
	for rows.Next() {
		var m protocol.SessionMeta
		var ev string
		if err := rows.Scan(&m.CollectorID, &m.Agent, &m.ThreadID, &m.ParentRef, &m.SourceSeq,
			&m.ParserVersion, &m.Project, &m.Title, &m.Gateway, &m.StartedAt, &m.LastActivityAt, &ev, &m.Outcome); err != nil {
			return nil, err
		}
		m.Schema = protocol.SchemaVersion
		_ = json.Unmarshal([]byte(ev), &m.Evidence)
		out = append(out, m)
	}
	return out, rows.Err()
}

// ListSessions returns sessions matching the filter.
func (s *SQLiteStore) ListSessions(ctx context.Context, f SessionFilter) ([]protocol.SessionMeta, error) {
	q := `SELECT ` + sessionCols + ` FROM sessions WHERE 1=1`
	var args []any
	if f.CollectorID != "" {
		q += ` AND collector_id = ?`
		args = append(args, f.CollectorID)
	}
	if f.Agent != "" {
		q += ` AND agent = ?`
		args = append(args, f.Agent)
	}
	q += ` ORDER BY collector_id, agent, thread_id`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	return scanSessions(rows, nil)
}

const (
	// sessionLookupChunk keeps IN (...) lists well below SQLite's bound
	// parameter limit.
	sessionLookupChunk = 500
	// maxParentHops bounds parent_ref chasing. The visited set already
	// guarantees termination (cycles included); this is only a safety net and
	// is far deeper than any real subagent nesting.
	maxParentHops = 256
)

type sessionPair struct{ collector, agent string }

// ListSessionsByThreads loads the sessions for threadIDs plus all of their
// parent_ref ancestors (same collector and agent), chunked and keyed by the
// (collector_id, agent, thread_id) primary key. Results are ordered like
// ListSessions.
func (s *SQLiteStore) ListSessionsByThreads(ctx context.Context, collectorID, agent string, threadIDs []string) ([]protocol.SessionMeta, error) {
	want := uniqueNonEmpty(threadIDs)
	if len(want) == 0 {
		return []protocol.SessionMeta{}, nil
	}
	// Resolve the (collector, agent) pairs first so every lookup below is a
	// primary-key probe instead of a scan on the non-leading thread_id column.
	pq := `SELECT DISTINCT collector_id, agent FROM sessions WHERE 1=1`
	var pargs []any
	if collectorID != "" {
		pq += ` AND collector_id = ?`
		pargs = append(pargs, collectorID)
	}
	if agent != "" {
		pq += ` AND agent = ?`
		pargs = append(pargs, agent)
	}
	rows, err := s.db.QueryContext(ctx, pq, pargs...)
	if err != nil {
		return nil, err
	}
	var pairs []sessionPair
	for rows.Next() {
		var p sessionPair
		if err := rows.Scan(&p.collector, &p.agent); err != nil {
			rows.Close()
			return nil, err
		}
		pairs = append(pairs, p)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}

	var out []protocol.SessionMeta
	for _, p := range pairs {
		queried := make(map[string]bool, len(want))
		for _, t := range want {
			queried[t] = true
		}
		frontier := want
		for hop := 0; len(frontier) > 0 && hop <= maxParentHops; hop++ {
			start := len(out)
			out, err = s.sessionsByPair(ctx, p, frontier, out)
			if err != nil {
				return nil, err
			}
			var next []string
			for _, m := range out[start:] {
				parent := strings.TrimSpace(m.ParentRef)
				if parent == "" || parent == m.ThreadID || queried[parent] {
					continue
				}
				queried[parent] = true // visited set: cycles terminate
				next = append(next, parent)
			}
			frontier = next
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.CollectorID != b.CollectorID {
			return a.CollectorID < b.CollectorID
		}
		if a.Agent != b.Agent {
			return a.Agent < b.Agent
		}
		return a.ThreadID < b.ThreadID
	})
	if out == nil {
		out = []protocol.SessionMeta{}
	}
	return out, nil
}

func (s *SQLiteStore) sessionsByPair(ctx context.Context, p sessionPair, threadIDs []string, out []protocol.SessionMeta) ([]protocol.SessionMeta, error) {
	for start := 0; start < len(threadIDs); start += sessionLookupChunk {
		ids := threadIDs[start:min(start+sessionLookupChunk, len(threadIDs))]
		args := make([]any, 0, len(ids)+2)
		args = append(args, p.collector, p.agent)
		for _, id := range ids {
			args = append(args, id)
		}
		ph := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
		rows, err := s.db.QueryContext(ctx, `SELECT `+sessionCols+` FROM sessions
			WHERE collector_id = ? AND agent = ? AND thread_id IN (`+ph+`)`, args...)
		if err != nil {
			return nil, err
		}
		if out, err = scanSessions(rows, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func uniqueNonEmpty(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, v := range in {
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

func eventWhere(f EventFilter) (string, []any) {
	w := ` WHERE 1=1`
	var args []any
	if f.FromTS > 0 {
		w += ` AND event_ts >= ?`
		args = append(args, f.FromTS)
	}
	if f.ToTS > 0 {
		w += ` AND event_ts < ?`
		args = append(args, f.ToTS)
	}
	if f.CollectorID != "" {
		w += ` AND collector_id = ?`
		args = append(args, f.CollectorID)
	}
	if f.Agent != "" {
		w += ` AND agent = ?`
		args = append(args, f.Agent)
	}
	return w, args
}

// ListEvents returns events matching the filter ordered by event_ts.
func (s *SQLiteStore) ListEvents(ctx context.Context, f EventFilter) ([]protocol.UsageEvent, error) {
	w, args := eventWhere(f)
	rows, err := s.db.QueryContext(ctx, `SELECT collector_id, agent, thread_id, source_event_id, event_ts,
		model, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens,
		tool_counts_json, error_count, snippet, parser_version FROM usage_events`+w+
		` ORDER BY event_ts, collector_id, agent, thread_id, source_event_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []protocol.UsageEvent
	for rows.Next() {
		var e protocol.UsageEvent
		var tools string
		if err := rows.Scan(&e.CollectorID, &e.Agent, &e.ThreadID, &e.SourceEventID, &e.EventTS, &e.Model,
			&e.Tokens.Input, &e.Tokens.Output, &e.Tokens.CacheRead, &e.Tokens.CacheWrite, &e.Tokens.Reasoning,
			&tools, &e.ErrorCount, &e.Snippet, &e.ParserVersion); err != nil {
			return nil, err
		}
		if tools != "" && tools != "{}" {
			_ = json.Unmarshal([]byte(tools), &e.ToolCounts)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// TokenTotals aggregates tokens per (collector, agent) for the filter.
func (s *SQLiteStore) TokenTotals(ctx context.Context, f EventFilter) ([]TokenTotal, error) {
	w, args := eventWhere(f)
	rows, err := s.db.QueryContext(ctx, `SELECT collector_id, agent,
		COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0), COALESCE(SUM(cache_read_tokens),0),
		COALESCE(SUM(cache_write_tokens),0), COALESCE(SUM(reasoning_tokens),0), COUNT(*)
		FROM usage_events`+w+` GROUP BY collector_id, agent ORDER BY collector_id, agent`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TokenTotal
	for rows.Next() {
		var t TokenTotal
		if err := rows.Scan(&t.CollectorID, &t.Agent, &t.Tokens.Input, &t.Tokens.Output, &t.Tokens.CacheRead,
			&t.Tokens.CacheWrite, &t.Tokens.Reasoning, &t.EventCount); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------- block summaries

// GetBlockSummaries returns cached summaries for the given block IDs.
func (s *SQLiteStore) GetBlockSummaries(ctx context.Context, blockIDs []string) (map[string]BlockSummary, error) {
	out := make(map[string]BlockSummary, len(blockIDs))
	const chunk = 500
	for start := 0; start < len(blockIDs); start += chunk {
		end := min(start+chunk, len(blockIDs))
		ids := blockIDs[start:end]
		args := make([]any, len(ids))
		for i, id := range ids {
			args[i] = id
		}
		ph := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
		rows, err := s.db.QueryContext(ctx, `SELECT block_id, evidence_hash, llm_summary, llm_notes, status, model, updated_at
			FROM block_summaries WHERE block_id IN (`+ph+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var b BlockSummary
			if err := rows.Scan(&b.BlockID, &b.EvidenceHash, &b.LLMSummary, &b.LLMNotes, &b.Status, &b.Model, &b.UpdatedAt); err != nil {
				rows.Close()
				return nil, err
			}
			out[b.BlockID] = b
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// UpsertBlockSummary stores a block summary.
func (s *SQLiteStore) UpsertBlockSummary(ctx context.Context, b BlockSummary) error {
	if b.BlockID == "" {
		return errors.New("store: block_id is required")
	}
	if b.UpdatedAt == 0 {
		b.UpdatedAt = s.now().Unix()
	}
	if b.Status == "" {
		b.Status = protocol.LLMStatusNone
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO block_summaries(block_id, evidence_hash, llm_summary, llm_notes, status, model, updated_at)
		VALUES (?,?,?,?,?,?,?)
		ON CONFLICT(block_id) DO UPDATE SET evidence_hash = excluded.evidence_hash, llm_summary = excluded.llm_summary,
		llm_notes = excluded.llm_notes, status = excluded.status, model = excluded.model, updated_at = excluded.updated_at`,
		b.BlockID, b.EvidenceHash, b.LLMSummary, b.LLMNotes, b.Status, b.Model, b.UpdatedAt)
	return err
}

// ---------------------------------------------------------------- settings

// GetSettings returns stored settings merged over defaults.
func (s *SQLiteStore) GetSettings(ctx context.Context) (protocol.ServerSettings, error) {
	st := protocol.DefaultServerSettings()
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT value_json FROM settings WHERE key = ?`, settingsKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		return protocol.DefaultServerSettings(), fmt.Errorf("store: decode settings: %w", err)
	}
	st.LLM.HasAPIKey = st.LLM.APIKey != ""
	return st, nil
}

// SaveSettings persists settings (including the API key).
func (s *SQLiteStore) SaveSettings(ctx context.Context, st protocol.ServerSettings) error {
	st.LLM.HasAPIKey = st.LLM.APIKey != ""
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO settings(key, value_json, updated_at) VALUES (?,?,?)
		ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
		settingsKey, string(b), s.now().Unix())
	return err
}

// ---------------------------------------------------------------- admin auth

// GetAdminAuth returns the stored admin credentials or ErrNotFound.
func (s *SQLiteStore) GetAdminAuth(ctx context.Context) (AdminAuth, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT value_json FROM settings WHERE key = ?`, adminAuthKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return AdminAuth{}, ErrNotFound
	}
	if err != nil {
		return AdminAuth{}, err
	}
	var a AdminAuth
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		return AdminAuth{}, fmt.Errorf("store: decode admin auth: %w", err)
	}
	return a, nil
}

// SaveAdminAuth stores admin credentials, replacing any previous record.
func (s *SQLiteStore) SaveAdminAuth(ctx context.Context, a AdminAuth) error {
	if a.PasswordHash == "" || a.CookieSecret == "" {
		return errors.New("store: admin auth requires password hash and cookie secret")
	}
	if a.UpdatedAt == 0 {
		a.UpdatedAt = s.now().Unix()
	}
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO settings(key, value_json, updated_at) VALUES (?,?,?)
		ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
		adminAuthKey, string(b), a.UpdatedAt)
	return err
}

// DeleteAdminAuth removes stored admin credentials (env password applies again).
func (s *SQLiteStore) DeleteAdminAuth(ctx context.Context) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, adminAuthKey)
	if err != nil {
		return err
	}
	return requireAffected(res)
}

// ---------------------------------------------------------------- backup

// BackupTo writes a consistent online snapshot of the database to dstPath
// using VACUUM INTO. dstPath must not already exist.
func (s *SQLiteStore) BackupTo(ctx context.Context, dstPath string) error {
	if strings.TrimSpace(dstPath) == "" {
		return errors.New("store: empty backup path")
	}
	if _, err := os.Stat(dstPath); err == nil {
		return fmt.Errorf("store: backup destination %q already exists", dstPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, dstPath); err != nil {
		return fmt.Errorf("store: backup: %w", err)
	}
	return nil
}

// activityBucketSec is the default aggregation bucket for ActivityDays.
const activityBucketSec = 1800

// activityBucket returns the largest bucket size (dividing 1800 s) such that
// no local-date boundary and no UTC-offset transition of loc within
// [from, to) falls strictly inside a bucket. Every zone with a whole- or
// half-hour offset keeps 1800 s; zones such as Asia/Kathmandu (+05:45) or
// historical LMT offsets degrade to a finer bucket, so the result is always
// exactly equal to per-event date assignment.
func activityBucket(from, to int64, loc *time.Location) int64 {
	b := int64(activityBucketSec)
	t := time.Unix(from, 0).In(loc)
	for range 4096 { // zone periods within the range; a few per year at most
		_, off := t.Zone()
		b = gcd64(b, int64(off))
		_, end := t.ZoneBounds()
		if end.IsZero() || end.Unix() >= to {
			break
		}
		b = gcd64(b, end.Unix())
		t = end.In(loc)
	}
	if b <= 0 {
		return 1
	}
	return b
}

func gcd64(a, b int64) int64 {
	if a < 0 {
		a = -a
	}
	if b < 0 {
		b = -b
	}
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// ActivityDays aggregates usage per local calendar day in loc. SQLite groups
// events into fixed UTC buckets (normally 30 minutes, via the covering index
// idx_usage_events_ts_agg); Go then maps each bucket to its local date, which
// keeps IANA timezone and DST rules exact (see activityBucket).
func (s *SQLiteStore) ActivityDays(ctx context.Context, from, to int64, loc *time.Location) (int64, int64, []protocol.ActivityDay, error) {
	if loc == nil {
		loc = time.UTC
	}
	var first, last int64
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MIN(event_ts),0), COALESCE(MAX(event_ts),0) FROM usage_events`).Scan(&first, &last); err != nil {
		return 0, 0, nil, err
	}
	if from >= to {
		return first, last, []protocol.ActivityDay{}, nil
	}
	bucket := activityBucket(from, to, loc)
	rows, err := s.db.QueryContext(ctx, `SELECT (event_ts / ?) * ? AS bucket_ts, agent, COUNT(*),
		COALESCE(SUM(input_tokens + output_tokens + reasoning_tokens),0),
		COALESCE(SUM(input_tokens + output_tokens + reasoning_tokens + cache_read_tokens + cache_write_tokens),0)
		FROM usage_events WHERE event_ts >= ? AND event_ts < ? GROUP BY bucket_ts, agent`, bucket, bucket, from, to)
	if err != nil {
		return 0, 0, nil, err
	}
	defer rows.Close()
	days := map[string]*protocol.ActivityDay{}
	agents := map[string]map[string]bool{}
	for rows.Next() {
		var ts, count, non, total int64
		var agent string
		if err := rows.Scan(&ts, &agent, &count, &non, &total); err != nil {
			return 0, 0, nil, err
		}
		date := time.Unix(ts, 0).In(loc).Format("2006-01-02")
		d := days[date]
		if d == nil {
			d = &protocol.ActivityDay{Date: date}
			days[date] = d
			agents[date] = map[string]bool{}
		}
		d.Events += int(count)
		d.NonCacheTokens += non
		d.TotalTokens += total
		agents[date][agent] = true
	}
	if err := rows.Err(); err != nil {
		return 0, 0, nil, err
	}
	out := make([]protocol.ActivityDay, 0, len(days))
	for date, d := range days {
		for a := range agents[date] {
			d.Agents = append(d.Agents, a)
		}
		sort.Strings(d.Agents)
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Date < out[j].Date })
	return first, last, out, nil
}
