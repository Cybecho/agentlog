package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Cybecho/agentlog/pkg/protocol"
)

// Claude reads Claude Code transcripts:
//
//	~/.claude/projects/<encoded-cwd>/<uuid>.jsonl
//	~/.claude/projects/<encoded-cwd>/<uuid>/subagents/agent-*.jsonl
type Claude struct {
	opts  Options
	z     *Sanitizer
	roots []string
}

// NewClaude creates the Claude Code adapter.
func NewClaude(opts Options) *Claude {
	home := opts.home()
	return &Claude{
		opts:  opts,
		z:     NewSanitizer(home),
		roots: opts.paths(protocol.AgentClaude, filepath.Join(home, ".claude", "projects")),
	}
}

// Name implements Adapter.
func (c *Claude) Name() string { return protocol.AgentClaude }

// Detect implements Adapter.
func (c *Claude) Detect(context.Context) (bool, []string, string) {
	var found []string
	for _, r := range c.roots {
		if isDir(r) {
			found = append(found, r)
		}
	}
	if len(found) == 0 {
		return false, c.roots, ModeNone
	}
	return true, found, ModeFiles
}

// claudeGroup is a main session file plus its subagent transcripts.
type claudeGroup struct {
	sessionID string
	main      string // may be empty if only subagents exist
	subs      []string
}

func (c *Claude) discover(ctx context.Context) ([]*claudeGroup, error) {
	groups := map[string]*claudeGroup{}
	get := func(id string) *claudeGroup {
		g := groups[id]
		if g == nil {
			g = &claudeGroup{sessionID: id}
			groups[id] = g
		}
		return g
	}
	for _, root := range c.roots {
		projects, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, p := range projects {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if !p.IsDir() {
				continue
			}
			dir := filepath.Join(root, p.Name())
			entries, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, e := range entries {
				name := e.Name()
				switch {
				case !e.IsDir() && strings.HasSuffix(name, ".jsonl"):
					get(strings.TrimSuffix(name, ".jsonl")).main = filepath.Join(dir, name)
				case e.IsDir():
					subs, _ := filepath.Glob(filepath.Join(dir, name, "subagents", "agent-*.jsonl"))
					if len(subs) > 0 {
						sort.Strings(subs)
						g := get(name)
						g.subs = append(g.subs, subs...)
					}
				}
			}
		}
	}
	out := make([]*claudeGroup, 0, len(groups))
	for _, g := range groups {
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].sessionID < out[j].sessionID })
	return out, nil
}

// Scan implements Adapter.
func (c *Claude) Scan(ctx context.Context, sinceTS int64) (ScanResult, error) {
	var h health
	installed, _, mode := c.Detect(ctx)
	h.Installed, h.Mode = installed, mode
	res := ScanResult{}
	if !installed {
		res.Health = h.RuntimeHealth
		return res, nil
	}
	groups, err := c.discover(ctx)
	if err != nil {
		return res, err
	}
	for _, g := range groups {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		files := append([]string{}, g.subs...)
		if g.main != "" {
			files = append(files, g.main)
		}
		h.SessionCount += len(files)
		changed := false
		for _, f := range files {
			if fileMTime(f) >= sinceTS {
				changed = true
				break
			}
		}
		if !changed {
			continue
		}
		// Message IDs already attributed inside this session group (parent first),
		// so forked/sidechain copies never double count.
		seen := map[string]struct{}{}
		if g.main != "" {
			c.scanFile(g.main, g.sessionID, "", "", sinceTS, seen, &res, &h)
		}
		for _, sub := range g.subs {
			stem := strings.TrimSuffix(filepath.Base(sub), ".jsonl")
			c.scanFile(sub, g.sessionID+"/"+stem, g.sessionID, strings.TrimSuffix(sub, ".jsonl")+".meta.json", sinceTS, seen, &res, &h)
		}
	}
	res.Events = finalizeEvents(res.Events)
	res.Health = h.RuntimeHealth
	return res, nil
}

type claudeLine struct {
	Type        string          `json:"type"`
	UUID        string          `json:"uuid"`
	Timestamp   any             `json:"timestamp"`
	Cwd         string          `json:"cwd"`
	Entrypoint  string          `json:"entrypoint"`
	GitBranch   string          `json:"gitBranch"`
	IsMeta      bool            `json:"isMeta"`
	IsSidechain bool            `json:"isSidechain"`
	AITitle     string          `json:"aiTitle"`
	Summary     string          `json:"summary"`
	Message     json.RawMessage `json:"message"`
	Snapshot    json.RawMessage `json:"snapshot"`
	ToolResult  json.RawMessage `json:"toolUseResult"`
}

type claudeMessage struct {
	ID      string          `json:"id"`
	Role    string          `json:"role"`
	Model   string          `json:"model"`
	Content json.RawMessage `json:"content"`
	Usage   *struct {
		Input      int64 `json:"input_tokens"`
		Output     int64 `json:"output_tokens"`
		CacheRead  int64 `json:"cache_read_input_tokens"`
		CacheWrite int64 `json:"cache_creation_input_tokens"`
	} `json:"usage"`
}

type claudeBlock struct {
	Type    string          `json:"type"`
	ID      string          `json:"id"`
	Name    string          `json:"name"`
	Text    string          `json:"text"`
	Input   json.RawMessage `json:"input"`
	IsError bool            `json:"is_error"`
}

var sessionOwnerMarker = [][]byte{[]byte(`"type":"session-owner"`), []byte(`"type": "session-owner"`)}

func isSessionOwnerLine(line []byte) bool {
	for _, m := range sessionOwnerMarker {
		if bytes.Contains(line, m) {
			return true
		}
	}
	return false
}

var claudeWriteTools = map[string]bool{"Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true}

func (c *Claude) scanFile(path, threadID, parentRef, metaPath string, sinceTS int64, seen map[string]struct{}, res *ScanResult, h *health) {
	f, err := os.Open(path)
	if err != nil {
		h.fail(err)
		return
	}
	defer f.Close()

	acc := newAccumulator(protocol.AgentClaude, ParserClaude)
	acc.threadID = threadID
	acc.parentRef = parentRef

	type msgAgg struct {
		ev      protocol.UsageEvent
		ts      int64
		tools   map[string]int
		toolIDs map[string]struct{}
		snippet string
	}
	msgs := map[string]*msgAgg{}
	var order []string
	var lastModel string

	err = forEachLine(f, func(lineNo int, line []byte) {
		// Never parse, keep or forward account ownership records.
		if isSessionOwnerLine(line) {
			return
		}
		var l claudeLine
		if err := json.Unmarshal(line, &l); err != nil {
			h.fail(errorf("claude %s:%d: %v", filepath.Base(path), lineNo, err))
			return
		}
		if l.Type == "session-owner" {
			return
		}
		ts := parseTS(l.Timestamp)
		if l.Cwd != "" && acc.project == "" {
			acc.project = c.z.Project(l.Cwd)
		}
		if l.Entrypoint == GatewayOpenBot {
			acc.gateway = GatewayOpenBot
		}
		if l.GitBranch != "" && l.GitBranch != "HEAD" {
			acc.gitBranch = l.GitBranch
		}
		switch l.Type {
		case "ai-title":
			if l.AITitle != "" {
				acc.title = l.AITitle
			}
			return
		case "summary":
			if l.Summary != "" && acc.title == "" {
				acc.title = l.Summary
			}
			return
		case "file-history-snapshot":
			var snap struct {
				Tracked map[string]json.RawMessage `json:"trackedFileBackups"`
			}
			if json.Unmarshal(l.Snapshot, &snap) == nil {
				keys := make([]string, 0, len(snap.Tracked))
				for k := range snap.Tracked {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					acc.file(k)
				}
			}
			return
		case "user", "assistant":
		default:
			return
		}
		acc.touch(ts)
		var m claudeMessage
		if len(l.Message) > 0 {
			if err := json.Unmarshal(l.Message, &m); err != nil {
				h.fail(errorf("claude %s:%d: message: %v", filepath.Base(path), lineNo, err))
				return
			}
		}
		var blocks []claudeBlock
		_ = json.Unmarshal(m.Content, &blocks)

		if l.Type == "user" {
			for _, b := range blocks {
				if b.Type == "tool_result" && b.IsError {
					acc.errors++
				}
			}
			if acc.firstReq == "" && !l.IsMeta {
				txt := textOf(m.Content, "text")
				if txt != "" && !isClaudeSyntheticPrompt(txt) {
					acc.firstReq = txt
				}
			}
			return
		}

		// assistant
		id := m.ID
		if id == "" {
			id = l.UUID
		}
		if id == "" {
			return
		}
		if m.Model != "" && m.Model != "<synthetic>" {
			lastModel = m.Model
		}
		agg := msgs[id]
		if agg == nil {
			agg = &msgAgg{ts: ts, tools: map[string]int{}, toolIDs: map[string]struct{}{}}
			agg.ev = protocol.UsageEvent{Agent: protocol.AgentClaude, ThreadID: threadID, SourceEventID: id, EventTS: ts, ParserVersion: ParserClaude}
			msgs[id] = agg
			order = append(order, id)
		}
		if agg.ev.EventTS == 0 {
			agg.ev.EventTS = ts
		}
		if m.Model != "" && m.Model != "<synthetic>" {
			agg.ev.Model = m.Model
		}
		if m.Usage != nil {
			u := protocol.TokenUsage{Input: m.Usage.Input, Output: m.Usage.Output, CacheRead: m.Usage.CacheRead, CacheWrite: m.Usage.CacheWrite}
			// Streaming writes one line per content block with the same message.id;
			// keep the largest (= final) usage instead of summing.
			if u.Total() >= agg.ev.Tokens.Total() {
				agg.ev.Tokens = u
			}
		}
		for _, b := range blocks {
			switch b.Type {
			case "text":
				if strings.TrimSpace(b.Text) != "" {
					acc.lastReply = b.Text
					if agg.snippet == "" {
						agg.snippet = b.Text
					}
				}
			case "tool_use":
				key := b.ID
				if key == "" {
					key = b.Name + string(b.Input)
				}
				if _, dup := agg.toolIDs[key]; dup {
					continue
				}
				agg.toolIDs[key] = struct{}{}
				agg.tools[b.Name]++
				acc.tool(b.Name)
				if claudeWriteTools[b.Name] {
					for _, p := range pathArgs(parseArgs(b.Input)) {
						acc.file(p)
					}
				}
				if b.Name == "Bash" {
					if args := parseArgs(b.Input); args != nil {
						if cmd, _ := args["command"].(string); strings.Contains(cmd, "git commit") {
							acc.commits++
						}
					}
				}
			}
		}
	})
	if err != nil {
		h.fail(errorf("claude %s: %v", filepath.Base(path), err))
	}

	if metaPath != "" {
		if b, err := os.ReadFile(metaPath); err == nil {
			var meta struct {
				Description string `json:"description"`
				AgentType   string `json:"agentType"`
			}
			if json.Unmarshal(b, &meta) == nil && acc.title == "" {
				acc.title = meta.Description
				if acc.title == "" {
					acc.title = meta.AgentType
				}
			}
		}
	}
	if acc.last == 0 {
		acc.touch(fileMTime(path))
	}
	if acc.last < sinceTS && fileMTime(path) < sinceTS {
		// Nothing new in this file; still mark IDs as seen for cross-file dedup.
		for _, id := range order {
			seen[id] = struct{}{}
		}
		return
	}
	res.Sessions = append(res.Sessions, acc.meta(c.z))
	for _, id := range order {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		agg := msgs[id]
		ev := agg.ev
		if ev.EventTS <= 0 {
			ev.EventTS = acc.last
		}
		if ev.EventTS < sinceTS {
			continue
		}
		if ev.Model == "" {
			ev.Model = lastModel
		}
		if ev.Tokens.Total() == 0 && len(agg.tools) == 0 {
			continue
		}
		ev.ToolCounts = c.z.Tools(agg.tools)
		if c.opts.IncludeSnippets && agg.snippet != "" {
			ev.Snippet = c.z.Snippet(agg.snippet)
		}
		res.Events = append(res.Events, ev)
	}
}

func isClaudeSyntheticPrompt(s string) bool {
	t := strings.TrimSpace(s)
	for _, p := range []string{"<command-", "<local-command", "<system-reminder>", "Caveat:", "[Request interrupted"} {
		if strings.HasPrefix(t, p) {
			return true
		}
	}
	return false
}
