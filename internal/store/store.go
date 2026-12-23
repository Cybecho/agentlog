// Package store implements the AgentLog server persistence layer.
//
// The Repository interface is the only data-access surface used by the
// service layer; SQLite (modernc.org/sqlite, WAL mode) is the default
// implementation.
package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/Cybecho/agentlog/pkg/protocol"
)

// Sentinel errors returned by Repository implementations.
var (
	ErrNotFound     = errors.New("store: not found")
	ErrInvalidCode  = errors.New("store: invalid pairing code")
	ErrCodeExpired  = errors.New("store: pairing code expired")
	ErrCodeUsed     = errors.New("store: pairing code already used")
	ErrDuplicateKey = errors.New("store: duplicate key")
)

// Collector is the persisted representation of an edge collector.
type Collector struct {
	ID               string
	Name             string
	Color            string
	Hostname         string
	LastIP           string
	OS               string
	Arch             string
	CollectorVersion string
	TokenHash        string
	Approved         bool
	Revoked          bool
	Paused           bool
	OutboxPending    int
	LastHeartbeatAt  int64
	LastIngestAt     int64
	LastError        string
	Runtimes         map[string]protocol.RuntimeHealth
	CreatedAt        int64
}

// BlockSummary is a cached LLM summary keyed by deterministic block ID.
type BlockSummary struct {
	BlockID      string
	EvidenceHash string
	LLMSummary   string
	LLMNotes     string
	Status       string
	Model        string
	UpdatedAt    int64
}

// EventFilter narrows usage event queries. Zero values mean "no filter".
// FromTS is inclusive, ToTS is exclusive.
type EventFilter struct {
	FromTS      int64
	ToTS        int64
	CollectorID string
	Agent       string
}

// SessionFilter narrows session queries. Zero values mean "no filter".
type SessionFilter struct {
	CollectorID string
	Agent       string
}

// IngestResult reports the outcome of a single ingest batch.
type IngestResult struct {
	AcceptedSessions     int
	IgnoredStaleSessions int
	AcceptedEvents       int
}

// TokenTotal is an aggregated token counter for one (collector, agent) pair.
type TokenTotal struct {
	CollectorID string
	Agent       string
	Tokens      protocol.TokenUsage
	EventCount  int
}

// AdminAuth holds Web-UI-managed admin credentials. When present it takes
// precedence over the AGENTLOG_ADMIN_PASSWORD environment variable.
type AdminAuth struct {
	PasswordHash string `json:"password_hash"` // see HashPassword
	CookieSecret string `json:"cookie_secret"` // hex, signs session cookies
	UpdatedAt    int64  `json:"updated_at"`
}

type PairingOptions struct {
	Name        string
	Color       string
	AutoApprove bool
}

// Repository is the data-access contract of the AgentLog server.
type Repository interface {
	Ping(ctx context.Context) error
	Close() error

	// Collectors
	GetCollector(ctx context.Context, id string) (Collector, error)
	GetCollectorByTokenHash(ctx context.Context, tokenHash string) (Collector, error)
	ListCollectors(ctx context.Context) ([]Collector, error)
	ApproveCollector(ctx context.Context, id, name, color string) (Collector, error)
	UpdateCollector(ctx context.Context, id, name, color string) (Collector, error)
	UpdateCollectorIP(ctx context.Context, id, ip string) error
	RevokeCollector(ctx context.Context, id string) error
	RotateCollectorToken(ctx context.Context, id, newTokenHash string) error
	DeleteCollector(ctx context.Context, id string) error

	// Pairing
	CreatePairingCode(ctx context.Context, code string, expiresAt int64, options ...PairingOptions) error
	// RegisterCollectorWithCode atomically consumes a pairing code (one-time,
	// not expired at now) and inserts the collector.
	RegisterCollectorWithCode(ctx context.Context, code string, now int64, c Collector) error

	// Ingest
	// Ingest applies heartbeat, sessions and events of one batch in a single
	// transaction. CollectorID fields are forced to collectorID.
	Ingest(ctx context.Context, collectorID string, hb *protocol.HeartbeatPayload, sessions []protocol.SessionMeta, events []protocol.UsageEvent, now int64) (IngestResult, error)
	UpsertSessions(ctx context.Context, collectorID string, sessions []protocol.SessionMeta) (accepted, stale int, err error)
	UpsertEvents(ctx context.Context, collectorID string, events []protocol.UsageEvent) (int, error)

	// Queries
	ListSessions(ctx context.Context, f SessionFilter) ([]protocol.SessionMeta, error)
	// ListSessionsByThreads returns the sessions whose thread_id is in
	// threadIDs (optionally narrowed by collectorID/agent) plus every ancestor
	// reachable through parent_ref, so parent roll-up over the result is
	// identical to roll-up over the full ListSessions output.
	ListSessionsByThreads(ctx context.Context, collectorID, agent string, threadIDs []string) ([]protocol.SessionMeta, error)
	ListEvents(ctx context.Context, f EventFilter) ([]protocol.UsageEvent, error)
	TokenTotals(ctx context.Context, f EventFilter) ([]TokenTotal, error)
	ActivityDays(ctx context.Context, from, to int64, loc *time.Location) (int64, int64, []protocol.ActivityDay, error)
	// GatewayModelUsage totals usage per agent, model and project for the
	// sessions of one gateway. See gateway.go.
	GatewayModelUsage(ctx context.Context, gateway string, f EventFilter) ([]GatewayModelTotal, error)
	// EarliestEventTS returns the earliest usage event timestamp (0 when
	// there is no data); index-backed. See range.go.
	EarliestEventTS(ctx context.Context) (int64, error)

	// Block summaries
	GetBlockSummaries(ctx context.Context, blockIDs []string) (map[string]BlockSummary, error)
	UpsertBlockSummary(ctx context.Context, s BlockSummary) error

	// Block outcome overrides and anomaly triage. An empty outcome deletes the override.
	GetBlockOutcomes(ctx context.Context, blockIDs []string) (map[string]string, error)
	UpsertBlockOutcome(ctx context.Context, blockID, outcome string, now int64) error
	// GetAnomalyTriage returns state keyed by blockID+"\t"+code.
	GetAnomalyTriage(ctx context.Context, blockIDs []string) (map[string]string, error)
	UpsertAnomalyTriage(ctx context.Context, blockID, code, state string, now int64) error

	AddLLMUsage(ctx context.Context, kind, model string, promptTokens, completionTokens int, now int64) error
	LLMUsageTotals(ctx context.Context) (protocol.LLMUsageStats, error)

	// LLM topic analysis (see topics.go)
	ListRequestLabels(ctx context.Context) ([]RequestLabel, error)
	UpsertRequestLabels(ctx context.Context, labels []RequestLabel) error
	ListTopics(ctx context.Context) ([]TopicGroup, []TopicMember, error)
	SaveTopics(ctx context.Context, groups []TopicGroup, members []TopicMember) error
	ResetTopics(ctx context.Context) error
	GetInsightStory(ctx context.Context, key string) (string, error)
	SaveInsightStory(ctx context.Context, key, body string, now int64) error

	// Settings
	GetSettings(ctx context.Context) (protocol.ServerSettings, error)
	SaveSettings(ctx context.Context, s protocol.ServerSettings) error

	// Admin credentials (settings key "admin_auth"). GetAdminAuth returns
	// ErrNotFound when no record exists.
	GetAdminAuth(ctx context.Context) (AdminAuth, error)
	SaveAdminAuth(ctx context.Context, a AdminAuth) error
	// DeleteAdminAuth removes the record; it returns ErrNotFound if none existed.
	DeleteAdminAuth(ctx context.Context) error

	// Maintenance
	BackupTo(ctx context.Context, dstPath string) error
}

// HashToken returns the SHA-256 hex digest of a bearer token.
func HashToken(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}
