package adapters

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/Cybecho/agentlog/pkg/protocol"
)

// PI reads pi-coding-agent style session trees (shared by pi and omp):
//
//	~/.pi/agent/sessions/**/*.jsonl   -> Agent "pi"
//	~/.omp/agent/sessions/**/*.jsonl  -> Agent "omp"
//
// The first line is {"type":"session","version":N,"id":...}. Entries form a
// tree (id/parentId); abandoned branches still consumed tokens, so every
// entry is counted (deduplicated by entry id). assistant.usage is the single
// token source: stand-alone {"type":"usage"} rows and compaction
// tokensBefore are ignored to avoid double counting.
type PI struct {
	opts  Options
	z     *Sanitizer
	agent string
	roots []string
}

// NewPI creates the pi/omp adapter for agent protocol.AgentPI or protocol.AgentOMP.
func NewPI(opts Options, agent string) *PI {
	home := opts.home()
	dir := ".pi"
	if agent == protocol.AgentOMP {
		dir = ".omp"
	}
	return &PI{opts: opts, z: NewSanitizer(home), agent: agent, roots: opts.paths(agent, filepath.Join(home, dir, "agent", "sessions"))}
}

// Name implements Adapter.
func (p *PI) Name() string { return p.agent }

// Detect implements Adapter.
func (p *PI) Detect(context.Context) (bool, []string, string) {
	var found []string
	for _, r := range p.roots {
		if isDir(r) {
			found = append(found, r)
		}
	}
	if len(found) == 0 {
		return false, p.roots, ModeNone
	}
	return true, found, ModeFiles
}

// Scan implements Adapter.
func (p *PI) Scan(ctx context.Context, sinceTS int64) (ScanResult, error) {
	var h health
	installed, _, mode := p.Detect(ctx)
	h.Installed, h.Mode = installed, mode
	res := ScanResult{}
	if !installed {
		res.Health = h.RuntimeHealth
		return res, nil
	}
	for _, root := range p.roots {
		files, err := walkFiles(ctx, root, func(path string, d fs.DirEntry) bool { return strings.HasSuffix(d.Name(), ".jsonl") })
		if err != nil && ctx.Err() != nil {
			return res, ctx.Err()
		}
		for _, f := range files {
			h.SessionCount++
			if fileMTime(f) < sinceTS {
				continue
			}
			p.scanFile(f, sinceTS, &res, &h)
		}
	}
	res.Events = finalizeEvents(res.Events)
	res.Health = h.RuntimeHealth
	return res, nil
}

type piEntry struct {
	Type          string          `json:"type"`
	ID            string          `json:"id"`
	ParentID      *string         `json:"parentId"`
	Timestamp     any             `json:"timestamp"`
	Version       any             `json:"version"`
	Cwd           string          `json:"cwd"`
	ParentSession string          `json:"parentSession"`
	Name          string          `json:"name"`
	Title         string          `json:"title"`
	Label         string          `json:"label"`
	ModelID       string          `json:"modelId"`
	Model         string          `json:"model"`
	Message       json.RawMessage `json:"message"`
}

type piMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	Model      string          `json:"model"`
	ToolName   string          `json:"toolName"`
	IsError    bool            `json:"isError"`
	StopReason string          `json:"stopReason"`
	Timestamp  any             `json:"timestamp"`
	Usage      *struct {
		Input      int64 `json:"input"`
		Output     int64 `json:"output"`
		CacheRead  int64 `json:"cacheRead"`
		CacheWrite int64 `json:"cacheWrite"`
		Reasoning  int64 `json:"reasoning"`
	} `json:"usage"`
}

type piBlock struct {
	Type      string `json:"type"`
	Text      string `json:"text"`
	Name      string `json:"name"`
	Arguments any    `json:"arguments"`
}

var piWriteTools = map[string]bool{"edit": true, "write": true, "multi_edit": true, "apply_patch": true, "Edit": true, "Write": true}

func (p *PI) scanFile(path string, sinceTS int64, res *ScanResult, h *health) {
	f, err := os.Open(path)
	if err != nil {
		h.fail(err)
		return
	}
	defer f.Close()
	acc := newAccumulator(p.agent, ParserPI)
	var (
		model, labelTitle string
		events            []protocol.UsageEvent
		seen              = map[string]struct{}{}
		first             = true
	)
	base := filepath.Base(path)
	err = forEachLine(f, func(lineNo int, line []byte) {
		var e piEntry
		if err := json.Unmarshal(line, &e); err != nil {
			h.fail(errorf("%s %s:%d: %v", p.agent, base, lineNo, err))
			return
		}
		ts := parseTS(e.Timestamp)
		if first {
			first = false
			if e.Type == "session" {
				acc.threadID = e.ID
				if e.Cwd != "" {
					acc.project = p.z.Project(e.Cwd)
				}
				if e.ParentSession != "" {
					acc.parentRef = piSessionIDFromRef(e.ParentSession)
				}
				acc.touch(ts)
				return
			}
		}
		if e.ID != "" {
			if _, dup := seen[e.ID]; dup {
				return
			}
			seen[e.ID] = struct{}{}
		}
		switch e.Type {
		case "session":
			return
		case "session_info":
			if t := firstNonEmpty(e.Name, e.Title); t != "" {
				acc.title = t
			}
			return
		case "label":
			if e.Label != "" {
				labelTitle = e.Label
			}
			return
		case "model_change":
			if m := firstNonEmpty(e.ModelID, e.Model); m != "" {
				model = m
			}
			acc.touch(ts)
			return
		case "compaction", "branch_summary", "usage":
			// compaction.tokensBefore is context size, not spend; stand-alone usage rows duplicate assistant.usage.
			acc.touch(ts)
			return
		case "message":
		default:
			acc.touch(ts)
			return
		}
		var m piMessage
		if err := json.Unmarshal(e.Message, &m); err != nil {
			h.fail(errorf("%s %s:%d: message: %v", p.agent, base, lineNo, err))
			return
		}
		if ts == 0 {
			ts = parseTS(m.Timestamp)
		}
		acc.touch(ts)
		var blocks []piBlock
		_ = json.Unmarshal(m.Content, &blocks)
		switch m.Role {
		case "user":
			if acc.firstReq == "" {
				acc.firstReq = textOf(m.Content, "text")
			}
		case "toolResult":
			if m.IsError {
				acc.errors++
			}
		case "assistant":
			if m.Model != "" {
				model = m.Model
			}
			if m.StopReason == "error" {
				acc.errors++
			}
			tools := map[string]int{}
			var snippet string
			for _, b := range blocks {
				switch b.Type {
				case "text":
					if strings.TrimSpace(b.Text) != "" {
						acc.lastReply = b.Text
						if snippet == "" {
							snippet = b.Text
						}
					}
				case "toolCall", "tool_use", "tool_call":
					acc.tool(b.Name)
					tools[b.Name]++
					args := parseArgs(b.Arguments)
					if piWriteTools[b.Name] {
						for _, fp := range pathArgs(args) {
							acc.file(fp)
						}
					}
					if cmd, _ := args["command"].(string); strings.Contains(cmd, "git commit") {
						acc.commits++
					}
				}
			}
			var u protocol.TokenUsage
			if m.Usage != nil {
				u = protocol.TokenUsage{Input: nonNeg(m.Usage.Input), Output: nonNeg(m.Usage.Output), CacheRead: nonNeg(m.Usage.CacheRead), CacheWrite: nonNeg(m.Usage.CacheWrite), Reasoning: nonNeg(m.Usage.Reasoning)}
			}
			if u.Total() == 0 && len(tools) == 0 {
				return
			}
			id := e.ID
			if id == "" {
				id = fmt.Sprintf("l%d", lineNo)
			}
			ev := protocol.UsageEvent{Agent: p.agent, SourceEventID: id, EventTS: ts, Model: model, Tokens: u, ToolCounts: p.z.Tools(tools), ParserVersion: ParserPI}
			if p.opts.IncludeSnippets && snippet != "" {
				ev.Snippet = p.z.Snippet(snippet)
			}
			events = append(events, ev)
		}
	})
	if err != nil {
		h.fail(errorf("%s %s: %v", p.agent, base, err))
	}
	if acc.threadID == "" {
		acc.threadID = piSessionIDFromRef(path)
	}
	if acc.title == "" {
		acc.title = labelTitle
	}
	if acc.last == 0 {
		acc.touch(fileMTime(path))
	}
	if acc.last < sinceTS || acc.threadID == "" {
		return
	}
	res.Sessions = append(res.Sessions, acc.meta(p.z))
	for _, ev := range events {
		ev.ThreadID = acc.threadID
		if ev.EventTS <= 0 {
			ev.EventTS = acc.last
		}
		if ev.EventTS >= sinceTS {
			res.Events = append(res.Events, ev)
		}
	}
}

// piSessionIDFromRef derives a session id from a session file path ("<ts>_<id>.jsonl") or returns the ref.
func piSessionIDFromRef(ref string) string {
	b := strings.TrimSuffix(filepath.Base(ref), ".jsonl")
	if i := strings.LastIndex(b, "_"); i >= 0 && i < len(b)-1 {
		return b[i+1:]
	}
	return b
}
