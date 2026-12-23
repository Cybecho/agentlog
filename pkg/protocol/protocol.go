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
	AgentCopilot     = "copilot"
	AgentPI          = "pi"
	AgentOMP         = "omp"
	// AgentGrokbot is accepted by POST /api/v1/ingest. It has no on-disk
	// scanner; callers push agentlog.v2 sessions and events directly.
	// Ingest does not allowlist agent names — any non-empty string is stored
	// and aggregated under that name.
	AgentGrokbot = "grokbot"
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

// Work outcome for a rolled-up block. Explicit values from ingest or the UI
// win; otherwise the server infers one from tool errors and whether the
// block is still inside the idle gap.
const (
	OutcomeCompleted  = "completed"
	OutcomeFailed     = "failed"
	OutcomeIncomplete = "incomplete"
)

// Anomaly triage states. The UI labels are 미확인·확인·해결·묵음.
const (
	TriageOpen         = "open"
	TriageAcknowledged = "acknowledged"
	TriageResolved     = "resolved"
	TriageMuted        = "muted"
)

// ValidOutcome reports whether s is a persisted work outcome.
func ValidOutcome(s string) bool {
	switch s {
	case OutcomeCompleted, OutcomeFailed, OutcomeIncomplete:
		return true
	default:
		return false
	}
}

// ValidTriage reports whether s is a persisted anomaly triage state.
func ValidTriage(s string) bool {
	switch s {
	case TriageOpen, TriageAcknowledged, TriageResolved, TriageMuted:
		return true
	default:
		return false
	}
}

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
	Outcome        string          `json:"outcome,omitempty"` // completed | failed | incomplete; empty = infer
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
	LastIP           string                   `json:"last_ip,omitempty"`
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

// CollectorUpdateRequest updates a collector's display name and color from the UI.
type CollectorUpdateRequest struct {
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
	LastIP           string                   `json:"last_ip,omitempty"`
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
	State   string `json:"state,omitempty"` // open | acknowledged | resolved | muted
}

// WorkBlock is a deterministically computed work interval after rolling up child threads into their parent.
type WorkBlock struct {
	BlockID        string         `json:"block_id"`
	CollectorID    string         `json:"collector_id"`
	CollectorName  string         `json:"collector_name"`
	CollectorColor string         `json:"collector_color"`
	CollectorIP    string         `json:"collector_ip,omitempty"`
	Agent          string         `json:"agent"`
	RootThreadID   string         `json:"root_thread_id"`
	ChildThreadIDs []string       `json:"child_thread_ids,omitempty"`
	Gateways       []string       `json:"gateways,omitempty"`
	Project        string         `json:"project,omitempty"`
	Title          string         `json:"title,omitempty"`
	Outcome        string         `json:"outcome,omitempty"`
	OutcomeSource  string         `json:"outcome_source,omitempty"` // explicit | inferred
	TokensKnown    bool           `json:"tokens_known"`
	FileCount      int            `json:"file_count"`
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
	Alerts        []FleetAlert          `json:"alerts,omitempty"`
}

// FleetAlert is an actionable warning for the devices page (offline node,
// outbox backlog, or a high tool-error rate).
type FleetAlert struct {
	Kind          string `json:"kind"` // offline | outbox | error_rate
	Severity      string `json:"severity"`
	CollectorID   string `json:"collector_id,omitempty"`
	CollectorName string `json:"collector_name,omitempty"`
	Message       string `json:"message"`
}

// AnomalyGroup collapses a burst of identical anomaly flags.
type AnomalyGroup struct {
	Key         string   `json:"key"`
	Code        string   `json:"code"`
	Label       string   `json:"label"`
	Agent       string   `json:"agent"`
	Project     string   `json:"project,omitempty"`
	CollectorID string   `json:"collector_id,omitempty"`
	Details     string   `json:"details,omitempty"`
	State       string   `json:"state"`
	Count       int      `json:"count"`
	StartTS     int64    `json:"start_ts"`
	EndTS       int64    `json:"end_ts"`
	BlockIDs    []string `json:"block_ids"`
}

// SearchHit is one global-search result.
type SearchHit struct {
	BlockID   string `json:"block_id"`
	Agent     string `json:"agent"`
	Project   string `json:"project,omitempty"`
	Title     string `json:"title,omitempty"`
	StartTS   int64  `json:"start_ts"`
	EndTS     int64  `json:"end_ts"`
	Outcome   string `json:"outcome,omitempty"`
	FileCount int    `json:"file_count"`
}

// LLMUsageStats is the cumulative recorded usage of the configured endpoint.
type LLMUsageStats struct {
	Calls            int      `json:"calls"`
	PromptTokens     int64    `json:"prompt_tokens"`
	CompletionTokens int64    `json:"completion_tokens"`
	Models           []string `json:"models,omitempty"`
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

// DailyMetric aggregates token usage and active time for a single day in BI charts.
type DailyMetric struct {
	Date            string           `json:"date"`
	Blocks          int              `json:"blocks"`
	ActiveSec       int64            `json:"active_sec"`
	NonCacheTokens  int64            `json:"non_cache_tokens"`
	CacheReadTokens int64            `json:"cache_read_tokens"`
	TotalTokens     int64            `json:"total_tokens"`
	ByAgent         map[string]int64 `json:"by_agent,omitempty"`
}

// AgentMetric summarizes resource consumption and cache efficiency per agent.
type AgentMetric struct {
	Agent        string     `json:"agent"`
	Blocks       int        `json:"blocks"`
	ActiveSec    int64      `json:"active_sec"`
	Tokens       TokenUsage `json:"tokens"`
	CacheHitRate float64    `json:"cache_hit_rate"`
	ToolCalls    int        `json:"tool_calls"`
	Errors       int        `json:"errors"`
	SharePct     float64    `json:"share_pct"`
}

// InfraHourlyMetric represents 24-hour utilization for one collector machine.
type InfraHourlyMetric struct {
	CollectorID    string     `json:"collector_id"`
	CollectorName  string     `json:"collector_name"`
	CollectorColor string     `json:"collector_color"`
	CollectorIP    string     `json:"collector_ip,omitempty"`
	Status         string     `json:"status"`
	Blocks         int        `json:"blocks"`
	ActiveSec      int64      `json:"active_sec"`
	Tokens         TokenUsage `json:"tokens"`
	HourlyMinutes  [24]int    `json:"hourly_minutes"`
	HourlyEvents   [24]int    `json:"hourly_events"`
}

// ProjectMetric summarizes activity and tool usage per project.
type ProjectMetric struct {
	Project   string     `json:"project"`
	Blocks    int        `json:"blocks"`
	ActiveSec int64      `json:"active_sec"`
	Tokens    TokenUsage `json:"tokens"`
	ToolCalls int        `json:"tool_calls"`
	Errors    int        `json:"errors"`
	Agents    []string   `json:"agents,omitempty"`
}

// MetricsResponse is returned by GET /api/v1/metrics for the BI & analytics page.
type MetricsResponse struct {
	FromTS              int64               `json:"from_ts"`
	ToTS                int64               `json:"to_ts"`
	Days                int                 `json:"days"`
	Timezone            string              `json:"timezone"`
	TotalBlocks         int                 `json:"total_blocks"`
	TotalActiveSec      int64               `json:"total_active_sec"`
	AvgBlockDurationSec int64               `json:"avg_block_duration_sec"`
	TotalTokens         TokenUsage          `json:"total_tokens"`
	CacheHitRate        float64             `json:"cache_hit_rate"`
	CacheSavedTokens    int64               `json:"cache_saved_tokens"`
	TotalToolCalls      int                 `json:"total_tool_calls"`
	TotalErrors         int                 `json:"total_errors"`
	ToolSuccessRate     float64             `json:"tool_success_rate"`
	ParallelismPeak     int                 `json:"parallelism_peak"`
	ActiveCollectors    int                 `json:"active_collectors"`
	AnomalyCount        int                 `json:"anomaly_count"`
	DailyTrend          []DailyMetric       `json:"daily_trend"`
	AgentEfficiency     []AgentMetric       `json:"agent_efficiency"`
	InfraHourly         []InfraHourlyMetric `json:"infra_hourly"`
	ProjectMetrics      []ProjectMetric     `json:"project_metrics"`
}

// LogEntry represents one structured server log record exposed by GET /api/v1/logs.
type LogEntry struct {
	Seq   int64          `json:"seq"`
	Time  string         `json:"time"`
	Level string         `json:"level"`
	Msg   string         `json:"msg"`
	Attrs map[string]any `json:"attrs,omitempty"`
}

// LogsResponse is returned by GET /api/v1/logs for the live server log viewer.
type LogsResponse struct {
	TotalBuffered int            `json:"total_buffered"`
	Counts        map[string]int `json:"counts"`
	Entries       []LogEntry     `json:"entries"`
}

// InfraRef identifies an infrastructure collector with its display metadata.
type InfraRef struct {
	CollectorID    string `json:"collector_id"`
	CollectorName  string `json:"collector_name"`
	CollectorColor string `json:"collector_color"`
	CollectorIP    string `json:"collector_ip,omitempty"`
	OS             string `json:"os,omitempty"`
	Status         string `json:"status,omitempty"`
}

// FolderStat summarizes activity inside a single directory path.
type FolderStat struct {
	Path       string     `json:"path"`
	Blocks     int        `json:"blocks"`
	Files      int        `json:"files"`
	ActiveSec  int64      `json:"active_sec"`
	Tokens     int64      `json:"tokens"`
	Collectors []InfraRef `json:"collectors,omitempty"`
	Agents     []string   `json:"agents,omitempty"`
}

// FolderNode is a recursive directory tree node for the Folder Explorer view.
type FolderNode struct {
	Path       string       `json:"path"`
	Name       string       `json:"name"`
	Depth      int          `json:"depth"`
	Blocks     int          `json:"blocks"`
	Files      int          `json:"files"`
	ActiveSec  int64        `json:"active_sec"`
	Tokens     int64        `json:"tokens"`
	Collectors []InfraRef   `json:"collectors,omitempty"`
	Agents     []string     `json:"agents,omitempty"`
	Children   []FolderNode `json:"children,omitempty"`
}

// InfraTimelineLane represents one infrastructure machine row on the Infra Gantt chart.
type InfraTimelineLane struct {
	CollectorID    string      `json:"collector_id"`
	CollectorName  string      `json:"collector_name"`
	CollectorColor string      `json:"collector_color"`
	CollectorIP    string      `json:"collector_ip,omitempty"`
	Hostname       string      `json:"hostname,omitempty"`
	OS             string      `json:"os,omitempty"`
	Arch           string      `json:"arch,omitempty"`
	Status         string      `json:"status"`
	TotalActiveSec int64       `json:"total_active_sec"`
	TotalTokens    TokenUsage  `json:"total_tokens"`
	BlockCount     int         `json:"block_count"`
	ParallelPeak   int         `json:"parallel_peak"`
	Agents         []string    `json:"agents,omitempty"`
	Projects       []string    `json:"projects,omitempty"`
	Blocks         []WorkBlock `json:"blocks"`
}

// ProjectTimelineLane represents one project row on the Project Continuity Gantt chart.
type ProjectTimelineLane struct {
	Key            string           `json:"key"`
	Project        string           `json:"project"`
	Collectors     []InfraRef       `json:"collectors,omitempty"`
	Agents         []string         `json:"agents,omitempty"`
	AgentSec       map[string]int64 `json:"agent_sec,omitempty"`
	TotalActiveSec int64            `json:"total_active_sec"`
	TotalTokens    TokenUsage       `json:"total_tokens"`
	CacheHitRate   float64          `json:"cache_hit_rate"`
	Errors         int              `json:"errors"`
	BlockCount     int              `json:"block_count"`
	FirstTS        int64            `json:"first_ts"`
	LastTS         int64            `json:"last_ts"`
	TopFolders     []FolderStat     `json:"top_folders,omitempty"`
	Blocks         []WorkBlock      `json:"blocks"`
}

// TimelineResponse is returned by GET /api/v1/views/timeline for Infra & Project Gantt charts.
type TimelineResponse struct {
	FromTS         int64                 `json:"from_ts"`
	ToTS           int64                 `json:"to_ts"`
	Timezone       string                `json:"timezone"`
	IdleGapMin     int                   `json:"idle_gap_minutes"`
	MergeProjects  bool                  `json:"merge_projects"`
	TotalBlocks    int                   `json:"total_blocks"`
	TotalActiveSec int64                 `json:"total_active_sec"`
	TotalTokens    TokenUsage            `json:"total_tokens"`
	InfraLanes     []InfraTimelineLane   `json:"infra_lanes"`
	ProjectLanes   []ProjectTimelineLane `json:"project_lanes"`
}

// ProjectSummary aggregates continuity, infrastructure presence, and folder hotspots for one project.
type ProjectSummary struct {
	Key            string           `json:"key"`
	Project        string           `json:"project"`
	Collectors     []InfraRef       `json:"collectors,omitempty"`
	Agents         []string         `json:"agents,omitempty"`
	AgentSec       map[string]int64 `json:"agent_sec,omitempty"`
	TotalActiveSec int64            `json:"total_active_sec"`
	TotalTokens    TokenUsage       `json:"total_tokens"`
	CacheHitRate   float64          `json:"cache_hit_rate"`
	ToolCalls      int              `json:"tool_calls"`
	Errors         int              `json:"errors"`
	BlockCount     int              `json:"block_count"`
	FirstTS        int64            `json:"first_ts"`
	LastTS         int64            `json:"last_ts"`
	TopFolders     []FolderStat     `json:"top_folders,omitempty"`
	Blocks         []WorkBlock      `json:"blocks"`
}

// ProjectsExplorerResponse is returned by GET /api/v1/views/projects for the Project & Folder Explorer view.
type ProjectsExplorerResponse struct {
	FromTS         int64            `json:"from_ts"`
	ToTS           int64            `json:"to_ts"`
	Timezone       string           `json:"timezone"`
	MergeProjects  bool             `json:"merge_projects"`
	TotalBlocks    int              `json:"total_blocks"`
	TotalActiveSec int64            `json:"total_active_sec"`
	TotalTokens    TokenUsage       `json:"total_tokens"`
	Projects       []ProjectSummary `json:"projects"`
	FolderTree     []FolderNode     `json:"folder_tree"`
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
	ErrorRateAlertPct    float64   `json:"error_rate_alert_pct"`
	LLM                  LLMConfig `json:"llm"`
}

// DefaultServerSettings returns sane defaults for a fresh server installation.
func DefaultServerSettings() ServerSettings {
	return ServerSettings{
		Timezone:             "Asia/Seoul",
		IdleGapMinutes:       15,
		DelayedThresholdSec:  120,
		OfflineThresholdSec:  600,
		OutboxAlertThreshold: 20,
		ErrorRateAlertPct:    10,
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
