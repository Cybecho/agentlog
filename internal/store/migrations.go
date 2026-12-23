package store

// migrations are applied in order; each entry's index+1 is its version.
// Never edit an applied migration: append a new one instead.
var migrations = []string{
	// v1: initial schema
	`
CREATE TABLE collectors (
	id                TEXT PRIMARY KEY,
	name              TEXT NOT NULL DEFAULT '',
	color             TEXT NOT NULL DEFAULT '',
	hostname          TEXT NOT NULL DEFAULT '',
	os                TEXT NOT NULL DEFAULT '',
	arch              TEXT NOT NULL DEFAULT '',
	collector_version TEXT NOT NULL DEFAULT '',
	token_hash        TEXT NOT NULL UNIQUE,
	approved          INTEGER NOT NULL DEFAULT 0,
	revoked           INTEGER NOT NULL DEFAULT 0,
	paused            INTEGER NOT NULL DEFAULT 0,
	outbox_pending    INTEGER NOT NULL DEFAULT 0,
	last_heartbeat_at INTEGER NOT NULL DEFAULT 0,
	last_ingest_at    INTEGER NOT NULL DEFAULT 0,
	last_error        TEXT NOT NULL DEFAULT '',
	runtimes_json     TEXT NOT NULL DEFAULT '{}',
	created_at        INTEGER NOT NULL
);

CREATE TABLE pairing_codes (
	code       TEXT PRIMARY KEY,
	expires_at INTEGER NOT NULL,
	used_at    INTEGER
);

CREATE TABLE sessions (
	collector_id     TEXT NOT NULL REFERENCES collectors(id) ON DELETE CASCADE,
	agent            TEXT NOT NULL,
	thread_id        TEXT NOT NULL,
	parent_ref       TEXT NOT NULL DEFAULT '',
	source_seq       INTEGER NOT NULL DEFAULT 0,
	parser_version   TEXT NOT NULL DEFAULT '',
	project          TEXT NOT NULL DEFAULT '',
	title            TEXT NOT NULL DEFAULT '',
	gateway          TEXT NOT NULL DEFAULT '',
	started_at       INTEGER NOT NULL DEFAULT 0,
	last_activity_at INTEGER NOT NULL DEFAULT 0,
	evidence_json    TEXT NOT NULL DEFAULT '{}',
	updated_at       INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (collector_id, agent, thread_id)
);

CREATE TABLE usage_events (
	collector_id       TEXT NOT NULL REFERENCES collectors(id) ON DELETE CASCADE,
	agent              TEXT NOT NULL,
	thread_id          TEXT NOT NULL,
	source_event_id    TEXT NOT NULL,
	event_ts           INTEGER NOT NULL,
	model              TEXT NOT NULL DEFAULT '',
	input_tokens       INTEGER NOT NULL DEFAULT 0,
	output_tokens      INTEGER NOT NULL DEFAULT 0,
	cache_read_tokens  INTEGER NOT NULL DEFAULT 0,
	cache_write_tokens INTEGER NOT NULL DEFAULT 0,
	reasoning_tokens   INTEGER NOT NULL DEFAULT 0,
	tool_counts_json   TEXT NOT NULL DEFAULT '{}',
	error_count        INTEGER NOT NULL DEFAULT 0,
	snippet            TEXT NOT NULL DEFAULT '',
	parser_version     TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (collector_id, agent, thread_id, source_event_id)
);
CREATE INDEX idx_usage_events_ts ON usage_events(event_ts);
CREATE INDEX idx_usage_events_collector_ts ON usage_events(collector_id, event_ts);

CREATE TABLE block_summaries (
	block_id      TEXT PRIMARY KEY,
	evidence_hash TEXT NOT NULL DEFAULT '',
	llm_summary   TEXT NOT NULL DEFAULT '',
	llm_notes     TEXT NOT NULL DEFAULT '',
	status        TEXT NOT NULL DEFAULT 'none',
	model         TEXT NOT NULL DEFAULT '',
	updated_at    INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE settings (
	key        TEXT PRIMARY KEY,
	value_json TEXT NOT NULL,
	updated_at INTEGER NOT NULL
);
`,
	// v2: pairing code defaults also apply to codes created before upgrade.
	`
ALTER TABLE pairing_codes ADD COLUMN name TEXT NOT NULL DEFAULT '';
ALTER TABLE pairing_codes ADD COLUMN color TEXT NOT NULL DEFAULT '';
ALTER TABLE pairing_codes ADD COLUMN auto_approve INTEGER NOT NULL DEFAULT 1;
`,
	// v3: track each collector's last seen remote IP address.
	`
ALTER TABLE collectors ADD COLUMN last_ip TEXT NOT NULL DEFAULT '';
`,
	// v4: read-path indexes. idx_usage_events_ts_agg is a covering index for
	// the bucketed ActivityDays aggregation (no table lookups needed).
	`
CREATE INDEX IF NOT EXISTS idx_sessions_activity ON sessions(last_activity_at);
CREATE INDEX IF NOT EXISTS idx_sessions_collector_activity ON sessions(collector_id, last_activity_at);
CREATE INDEX IF NOT EXISTS idx_usage_events_ts_agg ON usage_events(event_ts, collector_id, agent, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens);
`,
	// v5: block outcome overrides, anomaly triage, LLM usage, session outcome.
	// ALTER is applied once (schema_migrations). New tables use IF NOT EXISTS
	// so a partially applied file is safe to retry only via a new version.
	`
ALTER TABLE sessions ADD COLUMN outcome TEXT NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS block_outcomes (
	block_id   TEXT PRIMARY KEY,
	outcome    TEXT NOT NULL,
	updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS anomaly_triage (
	block_id   TEXT NOT NULL,
	code       TEXT NOT NULL,
	state      TEXT NOT NULL,
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (block_id, code)
);

CREATE TABLE IF NOT EXISTS llm_usage (
	id                 INTEGER PRIMARY KEY AUTOINCREMENT,
	kind               TEXT NOT NULL DEFAULT '',
	model              TEXT NOT NULL DEFAULT '',
	prompt_tokens      INTEGER NOT NULL DEFAULT 0,
	completion_tokens  INTEGER NOT NULL DEFAULT 0,
	created_at         INTEGER NOT NULL
);
`,
	// v6: Hermes cumulative-usage reconciliation. hermes_reported_events keeps
	// exactly what collectors reported for Hermes events; usage_events holds the
	// reconciled (effective) values derived from it, so the adjustment is
	// recomputable and reversible. Existing rows are copied as reported.
	`
CREATE TABLE IF NOT EXISTS hermes_reported_events (
	collector_id       TEXT NOT NULL REFERENCES collectors(id) ON DELETE CASCADE,
	agent              TEXT NOT NULL,
	thread_id          TEXT NOT NULL,
	source_event_id    TEXT NOT NULL,
	input_tokens       INTEGER NOT NULL DEFAULT 0,
	output_tokens      INTEGER NOT NULL DEFAULT 0,
	cache_read_tokens  INTEGER NOT NULL DEFAULT 0,
	cache_write_tokens INTEGER NOT NULL DEFAULT 0,
	reasoning_tokens   INTEGER NOT NULL DEFAULT 0,
	reported_at        INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (collector_id, agent, thread_id, source_event_id)
);
INSERT OR IGNORE INTO hermes_reported_events(collector_id, agent, thread_id, source_event_id,
	input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens, reported_at)
SELECT collector_id, agent, thread_id, source_event_id,
	input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens, 0
FROM usage_events WHERE agent = 'hermes';
`,
	// v7: LLM topic analysis of first requests. Everything here is derived and
	// can be dropped: labels are rebuilt from sessions, topics from labels.
	`
CREATE TABLE IF NOT EXISTS request_labels (
	req_key    TEXT PRIMARY KEY,
	area       TEXT NOT NULL DEFAULT '',
	kind       TEXT NOT NULL DEFAULT '',
	mood       TEXT NOT NULL DEFAULT '',
	label      TEXT NOT NULL DEFAULT '',
	model      TEXT NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS topic_groups (
	area   TEXT NOT NULL,
	topic  TEXT NOT NULL,
	detail TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (area, topic)
);
CREATE TABLE IF NOT EXISTS topic_members (
	area  TEXT NOT NULL,
	label TEXT NOT NULL,
	topic TEXT NOT NULL,
	PRIMARY KEY (area, label)
);
CREATE TABLE IF NOT EXISTS insight_stories (
	cache_key  TEXT PRIMARY KEY,
	body       TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
`,
}
