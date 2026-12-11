package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

const (
	SchemaVersion = "agentlog.v2"

	AgentClaude      = "claude"
	AgentCodex       = "codex"
	AgentHermes      = "hermes"
	AgentAntigravity = "antigravity"
	AgentPI          = "pi"
	AgentOMP         = "omp"
)

// Collector lifecycle status values shown on the dashboard.
const (
	CollectorStatusOnline  = "online"
	CollectorStatusDelayed = "delayed"
	CollectorStatusOffline = "offline"
	CollectorStatusError   = "error"
	CollectorStatusPaused  = "paused"
	CollectorStatusPending = "pending"
)

// LLM summary states for work blocks.
const (
	LLMStatusNone    = "none"
	LLMStatusPending = "pending"
	LLMStatusDone    = "done"
	LLMStatusFailed  = "failed"
)

// TokenUsage stores model token counters for an event, session, or rolled-up work block.
type TokenUsage struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cache_read"`
	CacheWrite int64 `json:"cache_write"`
	Reasoning  int64 `json:"reasoning"`
}

// NonCacheTotal returns billable non-cache tokens (used for anomaly baselines).
func (t TokenUsage) NonCacheTotal() int64 {
	return t.Input + t.Output + t.Reasoning
}

// Total returns the sum of all token categories.
func (t TokenUsage) Total() int64 {
	return t.Input + t.Output + t.CacheRead + t.CacheWrite + t.Reasoning
}

// Add accumulates another TokenUsage into t.
func (t *TokenUsage) Add(other TokenUsage) {
	t.Input += other.Input
	t.Output += other.Output
	t.CacheRead += other.CacheRead
	t.CacheWrite += other.CacheWrite
	t.Reasoning += other.Reasoning
}

// SessionEvidence carries sanitized minimal context (never full transcripts or secrets).
type SessionEvidence struct {
	FirstRequest  string         `json:"first_request,omitempty"`
	LastReplyTail string         `json:"last_reply_tail,omitempty"`
	FilesTouched  []string       `json:"files_touched,omitempty"`
	Tools         map[string]int `json:"tools,omitempty"`
	Errors        int            `json:"errors,omitempty"`
	GitBranch     string         `json:"git_branch,omitempty"`
	GitCommits    int            `json:"git_commits,omitempty"`
}

// SessionMeta describes one agent thread/session on a collector.
// Key: (CollectorID, Agent, ThreadID). Protected against stale outbox replays by SourceSeq.
type SessionMeta struct {
	Schema         string          `json:"schema"`
	CollectorID    string          `json:"collector_id,omitempty"`
	Agent          string          `json:"agent"`
	ThreadID       string          `json:"thread_id"`
	ParentRef      string          `json:"parent_ref,omitempty"`
	SourceSeq      int64           `json:"source_seq"`
	ParserVersion  string          `json:"parser_version"`
	Project        string          `json:"project,omitempty"`
	Title          string          `json:"title,omitempty"`
	Gateway        string          `json:"gateway,omitempty"`
	StartedAt      int64           `json:"started_at"`
	LastActivityAt int64           `json:"last_activity_at"`
	Evidence       SessionEvidence `json:"evidence"`
}

// Validate checks required SessionMeta fields.
func (s SessionMeta) Validate() error {
	if strings.TrimSpace(s.Agent) == "" {
		return fmt.Errorf("session agent is required")
	}
	if strings.TrimSpace(s.ThreadID) == "" {
		return fmt.Errorf("session thread_id is required")
	}
	if s.SourceSeq < 0 {
		return fmt.Errorf("session source_seq must be >= 0")
	}
	return nil
}

// UsageEvent is a normalized, idempotent activity record without raw conversation bodies.
// Natural key: (CollectorID, Agent, ThreadID, SourceEventID).
type UsageEvent struct {
	CollectorID   string         `json:"collector_id,omitempty"`
	Agent         string         `json:"agent"`
	ThreadID      string         `json:"thread_id"`
	SourceEventID string         `json:"source_event_id"`
	EventTS       int64          `json:"event_ts"`
	Model         string         `json:"model,omitempty"`
	Tokens        TokenUsage     `json:"tokens"`
	ToolCounts    map[string]int `json:"tool_counts,omitempty"`
	ErrorCount    int            `json:"error_count,omitempty"`
	Snippet       string         `json:"snippet,omitempty"`
	ParserVersion string         `json:"parser_version"`
}

// Validate checks required UsageEvent fields.
func (e UsageEvent) Validate() error {
	if strings.TrimSpace(e.Agent) == "" {
		return fmt.Errorf("event agent is required")
	}
	if strings.TrimSpace(e.ThreadID) == "" {
		return fmt.Errorf("event thread_id is required")
	}
	if strings.TrimSpace(e.SourceEventID) == "" {
		return fmt.Errorf("event source_event_id is required")
	}
	if e.EventTS <= 0 {
		return fmt.Errorf("event event_ts must be positive UTC epoch seconds")
	}
	return nil
}

// RuntimeHealth reports per-runtime scanner health in heartbeats.
type RuntimeHealth struct {
	Installed    bool   `json:"installed"`
	SessionCount int    `json:"session_count"`
	ParseErrors  int    `json:"parse_errors"`
	LastError    string `json:"last_error,omitempty"`
	Mode         string `json:"mode,omitempty"`
}

// HeartbeatPayload carries collector liveness and scanner health.
type HeartbeatPayload struct {
	CollectorVersion string                   `json:"collector_version"`
	Hostname         string                   `json:"hostname"`
	OS               string                   `json:"os"`
	Arch             string                   `json:"arch"`
	OutboxPending    int                      `json:"outbox_pending"`
	Paused           bool                     `json:"paused"`
	LastError        string                   `json:"last_error,omitempty"`
	Runtimes         map[string]RuntimeHealth `json:"runtimes,omitempty"`
}

// IngestRequest is posted by edge collectors to POST /api/v1/ingest.
type IngestRequest struct {
	Schema    string            `json:"schema"`
	Heartbeat *HeartbeatPayload `json:"heartbeat,omitempty"`
	Sessions  []SessionMeta     `json:"sessions,omitempty"`
	Events    []UsageEvent      `json:"events,omitempty"`
}

// IngestResponse is returned by POST /api/v1/ingest so the edge can ACK its outbox.
type IngestResponse struct {
	OK                   bool  `json:"ok"`
	AcceptedSessions     int   `json:"accepted_sessions"`
	IgnoredStaleSessions int   `json:"ignored_stale_sessions"`
	AcceptedEvents       int   `json:"accepted_events"`
	ServerTime           int64 `json:"server_time"`
}

// PairCodeRequest optionally customizes a one-time pairing code issued from the Web UI.
type PairCodeRequest struct {
	Name        string `json:"name,omitempty"`
	Color       string `json:"color,omitempty"`
	AutoApprove *bool  `json:"auto_approve,omitempty"`
}

// PairCodeResponse is returned by POST /api/v1/pairing/codes (admin UI).
type PairCodeResponse struct {
	Code        string `json:"code"`
	ExpiresAt   int64  `json:"expires_at"`
	Name        string `json:"name,omitempty"`
	Color       string `json:"color,omitempty"`
	AutoApprove bool   `json:"auto_approve"`
}

// PairRegisterRequest is sent by `agentlog pair <url> <code>`.
type PairRegisterRequest struct {
	Code             string `json:"code"`
	Hostname         string `json:"hostname"`
	OS               string `json:"os"`
	Arch             string `json:"arch"`
	CollectorVersion string `json:"collector_version"`
}

// PairRegisterResponse returns a collector ID and secret Bearer token once upon pairing.
// Until approved in the UI, status is "pending" (or immediately approved if auto-approve is enabled).
type PairRegisterResponse struct {
	CollectorID string `json:"collector_id"`
	Token       string `json:"token"`
	Approved    bool   `json:"approved"`
	Status      string `json:"status"`
}

// PairApproveRequest approves and customizes a paired collector from the UI.
type PairApproveRequest struct {
	Name  string `json:"name"`
	Color string `json:"color"`
}

// CollectorRotateResponse returns a newly minted Bearer token once.
type CollectorRotateResponse struct {
	CollectorID string `json:"collector_id"`
	Token       string `json:"token"`
}

// CollectorInfo represents a collector card on the dashboard and detail view.
type CollectorInfo struct {
	ID               string                   `json:"id"`
	Name             string                   `json:"name"`
	Color            string                   `json:"color"`
	Hostname         string                   `json:"hostname"`
	OS               string                   `json:"os"`
	Arch             string                   `json:"arch"`
	CollectorVersion string                   `json:"collector_version"`
	Status           string                   `json:"status"`
	Approved         bool                     `json:"approved"`
	Revoked          bool                     `json:"revoked"`
	Paused           bool                     `json:"paused"`
	OutboxPending    int                      `json:"outbox_pending"`
	LastHeartbeatAt  int64                    `json:"last_heartbeat_at"`
	LastIngestAt     int64                    `json:"last_ingest_at"`
	LastError        string                   `json:"last_error,omitempty"`
	TodayTokens      TokenUsage               `json:"today_tokens"`
	ActiveAgents     []string                 `json:"active_agents,omitempty"`
	Runtimes         map[string]RuntimeHealth `json:"runtimes,omitempty"`
	CreatedAt        int64                    `json:"created_at"`
}

// AnomalyFlag describes a rule-detected anomaly attached to a WorkBlock.
type AnomalyFlag struct {
	Code    string `json:"code"`
	Label   string `json:"label"`
	Details string `json:"details,omitempty"`
}

// WorkBlock is a deterministically computed work interval after rolling up child threads into their parent.
type WorkBlock struct {
	BlockID        string         `json:"block_id"`
	CollectorID    string         `json:"collector_id"`
	CollectorName  string         `json:"collector_name"`
	CollectorColor string         `json:"collector_color"`
	Agent          string         `json:"agent"`
	RootThreadID   string         `json:"root_thread_id"`
	ChildThreadIDs []string       `json:"child_thread_ids,omitempty"`
	Gateways       []string       `json:"gateways,omitempty"`
	Project        string         `json:"project,omitempty"`
	Title          string         `json:"title,omitempty"`
	StartTS        int64          `json:"start_ts"`
	EndTS          int64          `json:"end_ts"`
	DurationSec    int64          `json:"duration_sec"`
	EventCount     int            `json:"event_count"`
	Models         []string       `json:"models,omitempty"`
	Tokens         TokenUsage     `json:"tokens"`
	FilesTouched   []string       `json:"files_touched,omitempty"`
	Tools          map[string]int `json:"tools,omitempty"`
	Errors         int            `json:"errors,omitempty"`
	GitBranch      string         `json:"git_branch,omitempty"`
	Snippets       []string       `json:"snippets,omitempty"`
	Anomalies      []AnomalyFlag  `json:"anomalies,omitempty"`
	RuleSummary    string         `json:"rule_summary"`
	LLMSummary     string         `json:"llm_summary,omitempty"`
	LLMNotes       string         `json:"llm_notes,omitempty"`
	LLMStatus      string         `json:"llm_status"`
	EvidenceHash   string         `json:"evidence_hash"`
}

// DashboardSummary aggregates collector statuses and today's totals.
type DashboardSummary struct {
	OnlineCount   int                   `json:"online_count"`
	DelayedCount  int                   `json:"delayed_count"`
	OfflineCount  int                   `json:"offline_count"`
	ErrorCount    int                   `json:"error_count"`
	PausedCount   int                   `json:"paused_count"`
	PendingCount  int                   `json:"pending_count"`
	TodayTokens   TokenUsage            `json:"today_tokens"`
	TokensByAgent map[string]TokenUsage `json:"tokens_by_agent"`
	Collectors    []CollectorInfo       `json:"collectors"`
	RecentBlocks  []WorkBlock           `json:"recent_blocks,omitempty"`
}

// BlocksResponse is returned by GET /api/v1/blocks and /api/v1/journal.
type BlocksResponse struct {
	FromTS        int64                 `json:"from_ts"`
	ToTS          int64                 `json:"to_ts"`
	IdleGapMin    int                   `json:"idle_gap_minutes"`
	Timezone      string                `json:"timezone"`
	TotalTokens   TokenUsage            `json:"total_tokens"`
	TokensByAgent map[string]TokenUsage `json:"tokens_by_agent"`
	Anomalies     []WorkBlock           `json:"anomalies,omitempty"`
	Blocks        []WorkBlock           `json:"blocks"`
}

// ActivityDay summarizes recorded agent activity on a single calendar day (in requested timezone).
type ActivityDay struct {
	Date           string   `json:"date"`
	Events         int      `json:"events"`
	NonCacheTokens int64    `json:"non_cache_tokens"`
	TotalTokens    int64    `json:"total_tokens"`
	Agents         []string `json:"agents,omitempty"`
}

// ActivityDaysResponse is returned by GET /api/v1/activity-days for historical navigation & heatmap.
type ActivityDaysResponse struct {
	Timezone string        `json:"timezone"`
	FirstTS  int64         `json:"first_ts"`
	LastTS   int64         `json:"last_ts"`
	Days     []ActivityDay `json:"days"`
}

// LLMConfig configures the optional OpenAI-compatible async summarizer.
type LLMConfig struct {
	Enabled         bool   `json:"enabled"`
	BaseURL         string `json:"base_url"`
	APIKey          string `json:"api_key,omitempty"`
	HasAPIKey       bool   `json:"has_api_key"`
	Model           string `json:"model"`
	Schedule        string `json:"schedule"` // hourly | daily | manual
	CustomPrompt    string `json:"custom_prompt,omitempty"`
	IncludeSnippets bool   `json:"include_snippets"`
}

// ServerSettings holds configurable runtime server settings stored in SQLite.
type ServerSettings struct {
	Timezone             string    `json:"timezone"`
	IdleGapMinutes       int       `json:"idle_gap_minutes"`
	DelayedThresholdSec  int       `json:"delayed_threshold_sec"`
	OfflineThresholdSec  int       `json:"offline_threshold_sec"`
	OutboxAlertThreshold int       `json:"outbox_alert_threshold"`
	LLM                  LLMConfig `json:"llm"`
}

// DefaultServerSettings returns sane defaults for a fresh server installation.
func DefaultServerSettings() ServerSettings {
	return ServerSettings{
		Timezone:             "Asia/Seoul",
		IdleGapMinutes:       15,
		DelayedThresholdSec:  120,
		OfflineThresholdSec:  600,
		OutboxAlertThreshold: 100,
		LLM: LLMConfig{
			Enabled:         false,
			Schedule:        "hourly",
			IncludeSnippets: true,
		},
	}
}

// DeterministicBlockID produces a stable ID for a rolled-up work block.
func DeterministicBlockID(collectorID, agent, rootThreadID string, firstEventTS int64) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s|%d", collectorID, agent, rootThreadID, firstEventTS)))
	return "blk_" + hex.EncodeToString(h[:10])
}
