// Package adapters normalizes local agent runtime logs into protocol records.
//
// Every adapter is read-only: it never modifies runtime files, opens SQLite
// databases with mode=ro, and emits only sanitized, length-bounded evidence.
package adapters

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Cybecho/agentlog/pkg/protocol"
)

// Parser versions per runtime.
const (
	ParserClaude      = "claude/v1"
	ParserCodex       = "codex/v1"
	ParserHermes      = "hermes/v1"
	ParserAntigravity = "antigravity/v1"
	ParserPI          = "pi/v1"
	ParserCopilot     = "copilot/v1"
)

// Detection modes.
const (
	ModeFiles      = "files"
	ModeSQLite     = "sqlite"
	ModeCumulative = "cumulative"
	ModeNone       = "none"
)

// Adapter is implemented by every runtime adapter.
type Adapter interface {
	// Name returns the agent name (protocol.Agent*).
	Name() string
	// Detect reports whether the runtime is installed, the paths it would read and its mode.
	Detect(ctx context.Context) (installed bool, paths []string, mode string)
	// Scan parses sessions active at or after sinceTS (UTC epoch seconds; 0 = everything).
	Scan(ctx context.Context, sinceTS int64) (ScanResult, error)
}

// ScanResult is the normalized output of one adapter scan.
type ScanResult struct {
	Sessions []protocol.SessionMeta
	Events   []protocol.UsageEvent
	Health   protocol.RuntimeHealth
	// Snapshots are cumulative-token snapshots (Hermes) that must be committed
	// atomically together with the outbox rows carrying Events.
	Snapshots []HermesSnapshot
}

// HermesSnapshot is the last observed cumulative token total of one Hermes session.
type HermesSnapshot struct {
	DBPath    string
	SessionID string
	Tokens    protocol.TokenUsage
	Seq       int64
}

// SnapshotStore provides previously committed Hermes snapshots.
type SnapshotStore interface {
	GetSnapshot(ctx context.Context, dbPath, sessionID string) (tokens protocol.TokenUsage, seq int64, ok bool, err error)
}

// MemorySnapshots is an in-memory SnapshotStore (used by doctor/preview/tests).
type MemorySnapshots struct {
	mu sync.Mutex
	m  map[string]HermesSnapshot
}

// NewMemorySnapshots returns an empty in-memory snapshot store.
func NewMemorySnapshots() *MemorySnapshots {
	return &MemorySnapshots{m: map[string]HermesSnapshot{}}
}

// GetSnapshot implements SnapshotStore.
func (m *MemorySnapshots) GetSnapshot(_ context.Context, dbPath, sessionID string) (protocol.TokenUsage, int64, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.m[dbPath+"\x00"+sessionID]
	return s.Tokens, s.Seq, ok, nil
}

// Commit stores snapshots.
func (m *MemorySnapshots) Commit(snaps []HermesSnapshot) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range snaps {
		m.m[s.DBPath+"\x00"+s.SessionID] = s
	}
}

// Options configure adapters.
type Options struct {
	// Home is the user's home directory (defaults to os.UserHomeDir()).
	Home string
	// RuntimePaths overrides the default roots per agent name.
	RuntimePaths map[string][]string
	// IncludeSnippets adds short sanitized snippets to usage events.
	IncludeSnippets bool
	// Snapshots supplies committed Hermes snapshots (defaults to in-memory).
	Snapshots SnapshotStore
}

func (o Options) home() string {
	if o.Home != "" {
		return o.Home
	}
	h, _ := os.UserHomeDir()
	return h
}

func (o Options) paths(agent string, defaults ...string) []string {
	if ps, ok := o.RuntimePaths[agent]; ok && len(ps) > 0 {
		out := make([]string, 0, len(ps))
		for _, p := range ps {
			out = append(out, expandHome(p, o.home()))
		}
		return out
	}
	return defaults
}

func expandHome(p, home string) string {
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}

// All returns every supported adapter (claude, codex, hermes, antigravity,
// copilot, pi, omp). Runtimes that OpenBot can drive also label its sessions.
func All(opts Options) []Adapter {
	if opts.Snapshots == nil {
		opts.Snapshots = NewMemorySnapshots()
	}
	openbot := newOpenBotIndex(opts)
	return []Adapter{
		withOpenBot(NewClaude(opts), openbot),
		withOpenBot(NewCodex(opts), openbot),
		NewHermes(opts),
		withOpenBot(NewAntigravity(opts), openbot),
		withOpenBot(NewCopilot(opts), openbot),
		NewPI(opts, protocol.AgentPI),
		NewPI(opts, protocol.AgentOMP),
	}
}

// ---------- shared helpers ----------

// health accumulates per-scan runtime health.
type health struct {
	protocol.RuntimeHealth
}

func (h *health) fail(err error) {
	if err == nil {
		return
	}
	h.ParseErrors++
	h.LastError = TruncateRunes(Redact(err.Error()), 300)
}

// forEachLine calls fn for every non-empty line; oversized lines are handled.
func forEachLine(r io.Reader, fn func(lineNo int, line []byte)) error {
	br := bufio.NewReaderSize(r, 256*1024)
	n := 0
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			n++
			line = bytes.TrimSpace(line)
			if len(line) > 0 {
				fn(n, line)
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// parseTS converts RFC3339 strings or numeric epoch (s / ms / µs) into epoch seconds.
func parseTS(v any) int64 {
	switch t := v.(type) {
	case nil:
		return 0
	case string:
		t = strings.TrimSpace(t)
		if t == "" {
			return 0
		}
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999Z07:00", "2006-01-02 15:04:05"} {
			if ts, err := time.Parse(layout, t); err == nil {
				return ts.Unix()
			}
		}
		if f, err := strconv.ParseFloat(t, 64); err == nil {
			return epochFromFloat(f)
		}
		return 0
	case float64:
		return epochFromFloat(t)
	case json.Number:
		f, err := t.Float64()
		if err != nil {
			return 0
		}
		return epochFromFloat(f)
	case int64:
		return epochFromFloat(float64(t))
	case int:
		return epochFromFloat(float64(t))
	}
	return 0
}

func epochFromFloat(f float64) int64 {
	if f <= 0 || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	switch {
	case f > 1e17: // ns
		return int64(f / 1e9)
	case f > 1e14: // µs
		return int64(f / 1e6)
	case f > 1e11: // ms
		return int64(f / 1e3)
	}
	return int64(f)
}

func fileMTime(path string) int64 {
	st, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return st.ModTime().Unix()
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func isDir(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

// walkFiles returns files under root (recursively) whose name satisfies match.
func walkFiles(ctx context.Context, root string, match func(path string, d fs.DirEntry) bool) ([]string, error) {
	var out []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == root {
				return err
			}
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !d.IsDir() && match(path, d) {
			out = append(out, path)
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}

// accumulator collects raw evidence for one session before sanitization.
type accumulator struct {
	agent     string
	parser    string
	threadID  string
	parentRef string
	project   string
	title     string
	gateway   string
	gitBranch string
	started   int64
	last      int64
	firstReq  string
	lastReply string
	files     []string
	tools     map[string]int
	errors    int
	commits   int
	seq       int64
}

func newAccumulator(agent, parser string) *accumulator {
	return &accumulator{agent: agent, parser: parser, tools: map[string]int{}}
}

func (a *accumulator) touch(ts int64) {
	if ts <= 0 {
		return
	}
	if a.started == 0 || ts < a.started {
		a.started = ts
	}
	if ts > a.last {
		a.last = ts
	}
}

func (a *accumulator) tool(name string) {
	name = strings.TrimSpace(name)
	if name != "" {
		a.tools[name]++
	}
}

func (a *accumulator) file(p string) {
	p = strings.TrimSpace(p)
	if p != "" && len(a.files) < 2000 {
		a.files = append(a.files, p)
	}
}

func (a *accumulator) meta(z *Sanitizer) protocol.SessionMeta {
	seq := a.seq
	if seq <= 0 {
		seq = a.last * 1000
	}
	return protocol.SessionMeta{
		Schema:         protocol.SchemaVersion,
		Agent:          a.agent,
		ThreadID:       a.threadID,
		ParentRef:      a.parentRef,
		SourceSeq:      seq,
		ParserVersion:  a.parser,
		Project:        a.project,
		Title:          z.Title(a.title),
		Gateway:        a.gateway,
		StartedAt:      a.started,
		LastActivityAt: a.last,
		Evidence: protocol.SessionEvidence{
			FirstRequest:  z.FirstRequest(a.firstReq),
			LastReplyTail: z.LastReplyTail(a.lastReply),
			FilesTouched:  z.Files(a.files),
			Tools:         z.Tools(a.tools),
			Errors:        a.errors,
			GitBranch:     TruncateRunes(z.Text(a.gitBranch), 120),
			GitCommits:    a.commits,
		},
	}
}

// textOf extracts plain text from a string or a list of content blocks.
func textOf(raw json.RawMessage, acceptTypes ...string) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var blocks []map[string]any
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		t, _ := b["type"].(string)
		if len(acceptTypes) > 0 && !contains(acceptTypes, t) {
			continue
		}
		if txt, ok := b["text"].(string); ok && txt != "" {
			parts = append(parts, txt)
		}
	}
	return strings.Join(parts, "\n")
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// pathArgs pulls file path arguments out of a tool call argument object.
func pathArgs(args map[string]any) []string {
	var out []string
	for _, k := range []string{"file_path", "filePath", "path", "notebook_path", "TargetFile", "target_file", "Path", "AbsolutePath"} {
		if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
			out = append(out, v)
		}
	}
	if edits, ok := args["edits"].([]any); ok {
		for _, e := range edits {
			if m, ok := e.(map[string]any); ok {
				out = append(out, pathArgs(m)...)
			}
		}
	}
	return out
}

// parseArgs decodes a tool-call argument payload that may be an object or a JSON string.
func parseArgs(v any) map[string]any {
	switch t := v.(type) {
	case map[string]any:
		return t
	case string:
		var m map[string]any
		if json.Unmarshal([]byte(t), &m) == nil {
			return m
		}
	case json.RawMessage:
		var m map[string]any
		if json.Unmarshal(t, &m) == nil {
			return m
		}
		var s string
		if json.Unmarshal(t, &s) == nil {
			return parseArgs(s)
		}
	}
	return nil
}

func nonNeg(v int64) int64 {
	if v < 0 {
		return 0
	}
	return v
}

func finalizeEvents(evs []protocol.UsageEvent) []protocol.UsageEvent {
	sort.SliceStable(evs, func(i, j int) bool {
		if evs[i].EventTS != evs[j].EventTS {
			return evs[i].EventTS < evs[j].EventTS
		}
		return evs[i].SourceEventID < evs[j].SourceEventID
	})
	return evs
}

func errorf(format string, args ...any) error { return fmt.Errorf(format, args...) }
