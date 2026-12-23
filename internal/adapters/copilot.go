package adapters

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Cybecho/agentlog/pkg/protocol"
)

// Copilot reads GitHub Copilot CLI session logs:
//
//	~/.copilot/session-state/<uuid>/events.jsonl
//
// Token source: `session.usage_record`, one line per model call.
type Copilot struct {
	opts  Options
	z     *Sanitizer
	roots []string
}

// NewCopilot creates the Copilot adapter. RuntimePaths["copilot"] lists session-state roots.
func NewCopilot(opts Options) *Copilot {
	home := opts.home()
	return &Copilot{opts: opts, z: NewSanitizer(home), roots: opts.paths(protocol.AgentCopilot, filepath.Join(home, ".copilot", "session-state"))}
}

// Name implements Adapter.
func (c *Copilot) Name() string { return protocol.AgentCopilot }

// Detect implements Adapter.
func (c *Copilot) Detect(context.Context) (bool, []string, string) {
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

// Scan implements Adapter.
func (c *Copilot) Scan(ctx context.Context, sinceTS int64) (ScanResult, error) {
	var h health
	installed, _, mode := c.Detect(ctx)
	h.Installed, h.Mode = installed, mode
	res := ScanResult{}
	if !installed {
		res.Health = h.RuntimeHealth
		return res, nil
	}
	for _, root := range c.roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			h.fail(err)
			continue
		}
		for _, e := range entries {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			p := filepath.Join(root, e.Name(), "events.jsonl")
			if !e.IsDir() || !exists(p) {
				continue
			}
			h.SessionCount++
			if fileMTime(p) >= sinceTS {
				c.scanFile(e.Name(), p, sinceTS, &res, &h)
			}
		}
	}
	res.Events = finalizeEvents(res.Events)
	res.Health = h.RuntimeHealth
	return res, nil
}

type copilotLine struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Timestamp any             `json:"timestamp"`
	Data      json.RawMessage `json:"data"`
}

// copilotData is the union of the few fields read from the known event types.
type copilotData struct {
	StartTime any `json:"startTime"`
	Context   struct {
		Cwd    string `json:"cwd"`
		Branch string `json:"branch"`
	} `json:"context"`
	Content   string          `json:"content"`
	ToolName  string          `json:"toolName"`
	Arguments json.RawMessage `json:"arguments"`
	Success   *bool           `json:"success"`
	Usage     *struct {
		Model      string `json:"model"`
		Input      int64  `json:"inputTokens"`
		Output     int64  `json:"outputTokens"`
		CacheRead  int64  `json:"cacheReadTokens"`
		CacheWrite int64  `json:"cacheWriteTokens"`
		Reasoning  int64  `json:"reasoningTokens"`
	} `json:"usage"`
}

var copilotWriteTools = map[string]bool{"create": true, "edit": true, "str_replace_editor": true, "write": true}

func (c *Copilot) scanFile(id, path string, sinceTS int64, res *ScanResult, h *health) {
	f, err := os.Open(path)
	if err != nil {
		h.fail(err)
		return
	}
	defer f.Close()
	acc := newAccumulator(protocol.AgentCopilot, ParserCopilot)
	acc.threadID = id
	tools := map[string]int{}
	seen := map[string]bool{}
	var events []protocol.UsageEvent
	err = forEachLine(f, func(lineNo int, line []byte) {
		acc.seq = int64(lineNo)
		var l copilotLine
		if err := json.Unmarshal(line, &l); err != nil {
			h.fail(errorf("copilot %s:%d: %v", id, lineNo, err))
			return
		}
		switch l.Type {
		case "session.start", "session.usage_record", "user.message", "assistant.message", "tool.execution_start", "tool.execution_complete":
		default:
			return // other events may carry prompts, assets or credentials state
		}
		var d copilotData
		if err := json.Unmarshal(l.Data, &d); err != nil {
			h.fail(errorf("copilot %s:%d: %s: %v", id, lineNo, l.Type, err))
			return
		}
		ts := parseTS(l.Timestamp)
		acc.touch(ts)
		switch l.Type {
		case "session.start":
			acc.touch(parseTS(d.StartTime))
			acc.project = c.z.Project(d.Context.Cwd)
			acc.gitBranch = d.Context.Branch
		case "user.message":
			if acc.firstReq == "" {
				acc.firstReq = strings.TrimSpace(d.Content)
			}
		case "assistant.message":
			if strings.TrimSpace(d.Content) != "" {
				acc.lastReply = d.Content
			}
		case "tool.execution_start":
			if d.ToolName == "" {
				return
			}
			acc.tool(d.ToolName)
			tools[d.ToolName]++
			args := parseArgs(d.Arguments)
			if copilotWriteTools[d.ToolName] {
				for _, p := range pathArgs(args) {
					acc.file(p)
				}
			}
			if d.ToolName == "apply_patch" {
				var patch string
				_ = json.Unmarshal(d.Arguments, &patch)
				for _, m := range patchFileRe.FindAllStringSubmatch(patch, -1) {
					acc.file(m[1])
				}
			}
			if cmd, _ := args["command"].(string); strings.Contains(cmd, "git commit") {
				acc.commits++
			}
		case "tool.execution_complete":
			if d.Success != nil && !*d.Success {
				acc.errors++
			}
		case "session.usage_record":
			if d.Usage == nil {
				return
			}
			eid := l.ID
			if eid == "" {
				eid = fmt.Sprintf("l%d", lineNo)
			}
			if seen[eid] {
				return
			}
			seen[eid] = true
			// inputTokens includes both cache counters and outputTokens includes
			// reasoning, exactly like Codex usage.
			u := codexUsage{Input: d.Usage.Input, Cached: d.Usage.CacheRead, CacheWrite: d.Usage.CacheWrite, Output: d.Usage.Output, Reasoning: d.Usage.Reasoning}
			// The usage line precedes the tool calls of its own response, so the
			// pending tools belong to the previous event.
			if n := len(events); n > 0 && len(tools) > 0 {
				events[n-1].ToolCounts = c.z.Tools(tools)
				tools = map[string]int{}
			}
			events = append(events, protocol.UsageEvent{Agent: protocol.AgentCopilot, ThreadID: id, SourceEventID: "usage:" + eid,
				EventTS: ts, Model: d.Usage.Model, Tokens: u.tokens(), ParserVersion: ParserCopilot})
		}
	})
	if err != nil {
		h.fail(errorf("copilot %s: %v", id, err))
	}
	if n := len(events); n > 0 && len(tools) > 0 {
		events[n-1].ToolCounts = c.z.Tools(tools)
	}
	if acc.last == 0 {
		acc.touch(fileMTime(path))
	}
	if acc.last < sinceTS {
		return
	}
	res.Sessions = append(res.Sessions, acc.meta(c.z))
	for _, ev := range events {
		if ev.EventTS <= 0 {
			ev.EventTS = acc.last
		}
		if ev.EventTS >= sinceTS {
			res.Events = append(res.Events, ev)
		}
	}
}
