package adapters

import (
	"context"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Cybecho/agentlog/pkg/protocol"
)

// GatewayOpenBot marks sessions that OpenBot started through another runtime.
const GatewayOpenBot = "openbot"

const (
	openBotProjectPrefix = "OpenBot · "
	openBotHelperProject = openBotProjectPrefix + "내부 점검"
	openBotHelperTitle   = "OpenBot 자동 점검"
	openBotFallbackTitle = "OpenBot 대화"
	openBotIndexTTL      = time.Minute
)

// openBotIndex maps runtime session IDs to the OpenBot agent that owns them.
// It is read from OpenBot's own database (mode=ro). A missing, locked or
// changed database only means less detail; it never fails a scan.
type openBotIndex struct {
	path string
	z    *Sanitizer

	mu       sync.Mutex
	loadedAt time.Time
	sessions map[string]openBotSession // provider + "\x00" + external session id
	agents   map[string]string         // agent id -> display name
}

type openBotSession struct {
	agent, title, request string
}

func newOpenBotIndex(opts Options) *openBotIndex {
	home := opts.home()
	return &openBotIndex{path: filepath.Join(home, ".config", "OpenBot", "openbot.db"), z: NewSanitizer(home)}
}

func (x *openBotIndex) load(ctx context.Context) (map[string]openBotSession, map[string]string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if !x.loadedAt.IsZero() && time.Since(x.loadedAt) < openBotIndexTTL {
		return x.sessions, x.agents
	}
	x.loadedAt = time.Now()
	x.sessions, x.agents = map[string]openBotSession{}, map[string]string{}
	if !exists(x.path) {
		return x.sessions, x.agents
	}
	db, err := openReadOnly(x.path)
	if err != nil {
		return x.sessions, x.agents
	}
	defer db.Close()
	if rows, err := db.QueryContext(ctx, `SELECT agent_id, COALESCE(json_extract(agent_json,'$.name'),'') FROM projection_agents`); err == nil {
		for rows.Next() {
			var id, name string
			if rows.Scan(&id, &name) == nil && strings.TrimSpace(name) != "" {
				x.agents[id] = name
			}
		}
		rows.Close()
	}
	// The request that opened a session is the newest user message at that
	// moment; the runtime's own transcript starts with injected context instead.
	rows, err := db.QueryContext(ctx, `SELECT p.provider, p.external_session_id, t.agent_id, t.title,
		COALESCE(
			(SELECT substr(json_extract(m.message_json,'$.text'),1,4000) FROM projection_thread_messages m
			 WHERE m.thread_id = p.thread_id AND m.author = 'user' AND m.created_at <= p.created_at
			 ORDER BY m.created_at DESC, m.ordinal DESC LIMIT 1),
			(SELECT substr(json_extract(m.message_json,'$.text'),1,4000) FROM projection_thread_messages m
			 WHERE m.thread_id = p.thread_id AND m.author = 'user'
			 ORDER BY m.created_at, m.ordinal LIMIT 1), '')
		FROM projection_provider_sessions p JOIN projection_threads t ON t.thread_id = p.thread_id`)
	if err != nil {
		return x.sessions, x.agents
	}
	defer rows.Close()
	for rows.Next() {
		var provider, id string
		var s openBotSession
		if rows.Scan(&provider, &id, &s.agent, &s.title, &s.request) == nil {
			x.sessions[provider+"\x00"+id] = s
		}
	}
	return x.sessions, x.agents
}

// openBotAdapter labels the sessions of a wrapped adapter that belong to OpenBot.
type openBotAdapter struct {
	Adapter
	index *openBotIndex
}

func withOpenBot(a Adapter, index *openBotIndex) Adapter {
	return &openBotAdapter{Adapter: a, index: index}
}

// Scan implements Adapter.
func (o *openBotAdapter) Scan(ctx context.Context, sinceTS int64) (ScanResult, error) {
	res, err := o.Adapter.Scan(ctx, sinceTS)
	if len(res.Sessions) == 0 {
		return res, err
	}
	sessions, agents := o.index.load(ctx)
	for i := range res.Sessions {
		sm := &res.Sessions[i]
		root, _, child := strings.Cut(sm.ThreadID, "/")
		info, known := sessions[sm.Agent+"\x00"+root]
		if !known && sm.Gateway != GatewayOpenBot && !openBotWorkspaceRe.MatchString(sm.Project) {
			continue
		}
		o.index.label(sm, info, known && !child, agents)
	}
	return res, err
}

func (x *openBotIndex) label(sm *protocol.SessionMeta, info openBotSession, main bool, agents map[string]string) {
	sm.Gateway = GatewayOpenBot
	if strings.HasPrefix(sm.Project, "openbot-profile-") {
		sm.Project, sm.Title = openBotHelperProject, openBotHelperTitle
		sm.Evidence.FirstRequest = ""
		return
	}
	id := info.agent
	if id == "" {
		id = sm.Project
	}
	// Only replace OpenBot's own workspace folder name (agent-<uuid>) or an
	// unknown one; a session working in a real repository keeps that name.
	if name := agents[id]; name != "" && (sm.Project == "" || strings.HasPrefix(sm.Project, "agent-")) {
		sm.Project = TruncateRunes(openBotProjectPrefix+x.z.Text(name), 120)
	}
	defer func() {
		// Conversations OpenBot no longer keeps have only the injected context.
		if isOpenBotContext(sm.Title) {
			sm.Title = openBotFallbackTitle
		}
	}()
	if main {
		if sm.Title == "" || isOpenBotContext(sm.Title) {
			sm.Title = x.z.Title(cleanOpenBotRequest(info.title))
		}
		if req := cleanOpenBotRequest(info.request); req != "" {
			sm.Evidence.FirstRequest = x.z.FirstRequest(req)
			return
		}
	}
	sm.Evidence.FirstRequest = x.z.FirstRequest(cleanOpenBotRequest(sm.Evidence.FirstRequest))
}

var (
	// Folders OpenBot creates itself: a bot's workspace and its helper runs.
	openBotWorkspaceRe = regexp.MustCompile(`^(agent-[0-9a-f]{8}-[0-9a-f-]{27}|openbot-profile-\w+)$`)

	openBotBlockRe   = regexp.MustCompile(`(?s)<openbot[\w-]*[^>]*>.*?</openbot[\w-]*>`)
	openBotOpenRe    = regexp.MustCompile(`(?s)<openbot[\w-]*[^>]*>.*$`)
	openBotWrapperRe = regexp.MustCompile(`</?USER_REQUEST>`)
	openBotMentionRe = regexp.MustCompile(`@\[([^\]]+)\]\(agent:[^)]*\)`)
)

func isOpenBotContext(s string) bool { return strings.HasPrefix(strings.TrimSpace(s), "<openbot") }

// cleanOpenBotRequest drops the context blocks OpenBot injects into prompts
// (closed, or cut off by the length limit) and turns mention links into names.
func cleanOpenBotRequest(s string) string {
	s = openBotWrapperRe.ReplaceAllString(s, "")
	s = openBotBlockRe.ReplaceAllString(s, " ")
	s = openBotOpenRe.ReplaceAllString(s, " ")
	return strings.TrimSpace(openBotMentionRe.ReplaceAllString(s, "@$1"))
}
