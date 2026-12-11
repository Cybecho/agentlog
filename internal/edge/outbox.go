package edge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // SQLite driver

	"github.com/Cybecho/agentlog/internal/adapters"
	"github.com/Cybecho/agentlog/pkg/protocol"
)

const schemaSQL = `
CREATE TABLE IF NOT EXISTS checkpoints (
	key        TEXT PRIMARY KEY,
	value_json TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS hermes_snapshots (
	db_path          TEXT NOT NULL,
	session_id       TEXT NOT NULL,
	last_tokens_json TEXT NOT NULL,
	seq              INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (db_path, session_id)
);
CREATE TABLE IF NOT EXISTS outbox (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	payload_json TEXT NOT NULL,
	created_at   INTEGER NOT NULL,
	attempts     INTEGER NOT NULL DEFAULT 0,
	last_error   TEXT
);
`

// Store is the local SQLite checkpoint + outbox database.
type Store struct {
	db   *sql.DB
	path string
}

// OutboxRow is one pending ingest payload.
type OutboxRow struct {
	ID        int64
	Payload   []byte
	CreatedAt int64
	Attempts  int
	LastError string
}

// OpenStore opens (creating if needed) the edge database at path.
func OpenStore(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	u := url.URL{Scheme: "file", Path: path}
	dsn := u.String() + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schemaSQL); err != nil {
		db.Close()
		return nil, fmt.Errorf("init edge db: %w", err)
	}
	_ = os.Chmod(path, 0o600)
	return &Store{db: db, path: path}, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Path returns the database file path.
func (s *Store) Path() string { return s.path }

// GetCheckpoint decodes checkpoint key into v. ok=false when absent.
func (s *Store) GetCheckpoint(ctx context.Context, key string, v any) (bool, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT value_json FROM checkpoints WHERE key = ?`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal([]byte(raw), v)
}

// SetCheckpoint upserts a checkpoint.
func (s *Store) SetCheckpoint(ctx context.Context, key string, v any) error {
	return withTx(ctx, s.db, func(tx *sql.Tx) error { return setCheckpointTx(ctx, tx, key, v) })
}

func setCheckpointTx(ctx context.Context, tx *sql.Tx, key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO checkpoints(key, value_json) VALUES(?, ?)
		ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json`, key, string(b))
	return err
}

// GetSnapshot implements adapters.SnapshotStore.
func (s *Store) GetSnapshot(ctx context.Context, dbPath, sessionID string) (protocol.TokenUsage, int64, bool, error) {
	var raw string
	var seq int64
	err := s.db.QueryRowContext(ctx, `SELECT last_tokens_json, seq FROM hermes_snapshots WHERE db_path = ? AND session_id = ?`, dbPath, sessionID).Scan(&raw, &seq)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.TokenUsage{}, 0, false, nil
	}
	if err != nil {
		return protocol.TokenUsage{}, 0, false, err
	}
	var t protocol.TokenUsage
	if err := json.Unmarshal([]byte(raw), &t); err != nil {
		return protocol.TokenUsage{}, 0, false, err
	}
	return t, seq, true, nil
}

// Commit atomically enqueues payloads, advances checkpoints and stores Hermes
// snapshots, so a crash can never lose or double-count cumulative usage.
func (s *Store) Commit(ctx context.Context, payloads [][]byte, checkpoints map[string]any, snaps []adapters.HermesSnapshot) error {
	now := time.Now().Unix()
	return withTx(ctx, s.db, func(tx *sql.Tx) error {
		for _, p := range payloads {
			if _, err := tx.ExecContext(ctx, `INSERT INTO outbox(payload_json, created_at) VALUES(?, ?)`, string(p), now); err != nil {
				return err
			}
		}
		for k, v := range checkpoints {
			if err := setCheckpointTx(ctx, tx, k, v); err != nil {
				return err
			}
		}
		for _, sn := range snaps {
			b, err := json.Marshal(sn.Tokens)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO hermes_snapshots(db_path, session_id, last_tokens_json, seq) VALUES(?, ?, ?, ?)
				ON CONFLICT(db_path, session_id) DO UPDATE SET last_tokens_json = excluded.last_tokens_json, seq = excluded.seq`,
				sn.DBPath, sn.SessionID, string(b), sn.Seq); err != nil {
				return err
			}
		}
		return nil
	})
}

// Enqueue adds payloads to the outbox.
func (s *Store) Enqueue(ctx context.Context, payloads ...[]byte) error {
	return s.Commit(ctx, payloads, nil, nil)
}

// Pending returns up to limit outbox rows, oldest first.
func (s *Store) Pending(ctx context.Context, limit int) ([]OutboxRow, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, payload_json, created_at, attempts, COALESCE(last_error, '') FROM outbox ORDER BY id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OutboxRow
	for rows.Next() {
		var r OutboxRow
		var p string
		if err := rows.Scan(&r.ID, &p, &r.CreatedAt, &r.Attempts, &r.LastError); err != nil {
			return nil, err
		}
		r.Payload = []byte(p)
		out = append(out, r)
	}
	return out, rows.Err()
}

// Ack deletes an outbox row after the server acknowledged it.
func (s *Store) Ack(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM outbox WHERE id = ?`, id)
	return err
}

// MarkFailed records a failed delivery attempt; the row is kept for retry.
func (s *Store) MarkFailed(ctx context.Context, id int64, cause error) error {
	msg := ""
	if cause != nil {
		msg = adapters.TruncateRunes(adapters.Redact(cause.Error()), 500)
	}
	_, err := s.db.ExecContext(ctx, `UPDATE outbox SET attempts = attempts + 1, last_error = ? WHERE id = ?`, msg, id)
	return err
}

// PendingCount returns the number of rows waiting for ACK.
func (s *Store) PendingCount(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM outbox`).Scan(&n)
	return n, err
}

func withTx(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}
