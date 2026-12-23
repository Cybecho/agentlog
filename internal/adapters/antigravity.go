package adapters

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Cybecho/agentlog/pkg/protocol"
)

// Antigravity reads Antigravity CLI step transcripts:
//
//	~/.gemini/antigravity-cli/brain/<uuid>/.system_generated/logs/transcript.jsonl
//	~/.gemini/antigravity-acp/brain/<uuid>/... (same format, sessions started by OpenBot)
//
// transcript_full.jsonl (unabridged tool outputs) is NEVER opened: paths are
// constructed explicitly, never globbed.
type Antigravity struct {
	opts  Options
	z     *Sanitizer
	roots []string
}

// TranscriptName is the only file read per brain directory.
const TranscriptName = "transcript.jsonl"

// openBotAntigravityDir is the Antigravity data directory used only by OpenBot.
const openBotAntigravityDir = "antigravity-acp"

// NewAntigravity creates the Antigravity adapter. RuntimePaths["antigravity"] lists brain roots.
func NewAntigravity(opts Options) *Antigravity {
	home := opts.home()
	return &Antigravity{opts: opts, z: NewSanitizer(home), roots: opts.paths(protocol.AgentAntigravity,
		filepath.Join(home, ".gemini", "antigravity-cli", "brain"), filepath.Join(home, ".gemini", openBotAntigravityDir, "brain"))}
}

// Name implements Adapter.
func (a *Antigravity) Name() string { return protocol.AgentAntigravity }

// Detect implements Adapter.
func (a *Antigravity) Detect(context.Context) (bool, []string, string) {
	var found []string
	for _, r := range a.roots {
		if isDir(r) {
			found = append(found, r)
		}
	}
	if len(found) == 0 {
		return false, a.roots, ModeNone
	}
	return true, found, ModeFiles
}

func transcriptPath(brainDir string) string {
	return filepath.Join(brainDir, ".system_generated", "logs", TranscriptName)
}

// Scan implements Adapter.
func (a *Antigravity) Scan(ctx context.Context, sinceTS int64) (ScanResult, error) {
	var h health
	installed, _, mode := a.Detect(ctx)
	h.Installed, h.Mode = installed, mode
	res := ScanResult{}
	if !installed {
		res.Health = h.RuntimeHealth
		return res, nil
	}
	for _, root := range a.roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			if !e.IsDir() {
				continue
			}
			tp := transcriptPath(filepath.Join(root, e.Name()))
			if !exists(tp) {
				continue
			}
			h.SessionCount++
			if fileMTime(tp) < sinceTS {
				continue
			}
			a.scanTranscript(e.Name(), tp, sinceTS, &res, &h)
		}
	}
	res.Events = finalizeEvents(res.Events)
	res.Health = h.RuntimeHealth
	return res, nil
}

type agStep struct {
	StepIndex *int64       `json:"step_index"`
	Source    string       `json:"source"`
	Type      string       `json:"type"`
	Status    string       `json:"status"`
	CreatedAt any          `json:"created_at"`
	Content   string       `json:"content"`
	Model     string       `json:"model"`
	Input     int64        `json:"input_tokens"`
	CacheRead int64        `json:"cache_read_tokens"`
	Output    int64        `json:"output_tokens"`
	ToolCalls []agToolCall `json:"tool_calls"`
}

type agToolCall struct {
	Name string         `json:"name"`
	Args map[string]any `json:"args"`
}

var agWriteTools = map[string]bool{
	"write_to_file": true, "replace_file_content": true, "multi_replace_file_content": true,
	"write_file": true, "edit_file": true, "create_file": true,
}

func (a *Antigravity) scanTranscript(id, path string, sinceTS int64, res *ScanResult, h *health) {
	if filepath.Base(path) != TranscriptName {
		return // defensive: never read transcript_full.jsonl
	}
	f, err := os.Open(path)
	if err != nil {
		h.fail(err)
		return
	}
	defer f.Close()
	acc := newAccumulator(protocol.AgentAntigravity, ParserAntigravity)
	acc.threadID = id
	if strings.Contains(filepath.ToSlash(path), "/"+openBotAntigravityDir+"/") {
		acc.gateway = GatewayOpenBot
	}
	var model string
	var events []protocol.UsageEvent
	err = forEachLine(f, func(lineNo int, line []byte) {
		var s agStep
		if err := json.Unmarshal(line, &s); err != nil {
			h.fail(errorf("antigravity %s:%d: %v", id, lineNo, err))
			return
		}
		ts := parseTS(s.CreatedAt)
		acc.touch(ts)
		if s.Status == "ERROR" || s.Type == "ERROR_MESSAGE" {
			acc.errors++
		}
		switch s.Type {
		case "USER_INPUT":
			if acc.firstReq == "" && strings.TrimSpace(s.Content) != "" {
				acc.firstReq = s.Content
			}
		case "PLANNER_RESPONSE":
			if s.Model != "" {
				model = s.Model
			}
			if strings.TrimSpace(s.Content) != "" {
				acc.lastReply = s.Content
			}
			tools := map[string]int{}
			for _, tc := range s.ToolCalls {
				acc.tool(tc.Name)
				tools[tc.Name]++
				if acc.project == "" {
					if cwd, _ := tc.Args["Cwd"].(string); cwd != "" {
						acc.project = a.z.Project(cwd)
					}
				}
				if agWriteTools[tc.Name] {
					for _, p := range pathArgs(tc.Args) {
						acc.file(p)
					}
				}
				if cmd, _ := tc.Args["CommandLine"].(string); strings.Contains(cmd, "git commit") {
					acc.commits++
				}
			}
			u := protocol.TokenUsage{Input: nonNeg(s.Input), CacheRead: nonNeg(s.CacheRead), Output: nonNeg(s.Output)}
			if u.Total() == 0 && len(tools) == 0 {
				return
			}
			idx := fmt.Sprintf("l%d", lineNo)
			if s.StepIndex != nil {
				idx = fmt.Sprintf("%d", *s.StepIndex)
			}
			ev := protocol.UsageEvent{
				Agent: protocol.AgentAntigravity, ThreadID: id, SourceEventID: "step:" + idx,
				EventTS: ts, Model: model, Tokens: u, ToolCounts: a.z.Tools(tools), ParserVersion: ParserAntigravity,
			}
			if a.opts.IncludeSnippets && s.Content != "" {
				ev.Snippet = a.z.Snippet(s.Content)
			}
			events = append(events, ev)
		}
	})
	if err != nil {
		h.fail(errorf("antigravity %s: %v", id, err))
	}
	if acc.last == 0 {
		acc.touch(fileMTime(path))
	}
	if acc.last < sinceTS {
		return
	}
	// Model may be announced on a later step; back-fill earlier events.
	for i := range events {
		if events[i].Model == "" {
			events[i].Model = model
		}
		if events[i].EventTS <= 0 {
			events[i].EventTS = acc.last
		}
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].EventTS < events[j].EventTS })
	res.Sessions = append(res.Sessions, acc.meta(a.z))
	for _, ev := range events {
		if ev.EventTS >= sinceTS {
			res.Events = append(res.Events, ev)
		}
	}
}
