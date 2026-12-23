package adapters

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/klauspost/compress/zstd"
	_ "modernc.org/sqlite" // read-only SQLite driver

	"github.com/Cybecho/agentlog/pkg/protocol"
)

// Codex reads Codex CLI rollouts:
//
//	~/.codex/sessions/YYYY/MM/DD/rollout-*.jsonl
//	~/.codex/archived_sessions/*.jsonl[.zst]
//	~/.codex/state_5.sqlite (threads, thread_spawn_edges) for titles/branches/parents
//
// Token source: per-response `token_usage_record` lines (filtered to this
// thread). The cumulative `event_msg:token_count` totals are used only as a
// fallback for files that contain no token_usage_record at all (older
// schema); both are never mixed within one file. On this machine the
// cumulative totals of resumed sessions were observed to include inherited
// history, so they are not trusted when records exist.
type Codex struct {
	opts  Options
	z     *Sanitizer
	homes []string
}

// NewCodex creates the Codex adapter. RuntimePaths["codex"] lists Codex home directories.
func NewCodex(opts Options) *Codex {
	home := opts.home()
	return &Codex{opts: opts, z: NewSanitizer(home), homes: opts.paths(protocol.AgentCodex, filepath.Join(home, ".codex"))}
}

// Name implements Adapter.
func (c *Codex) Name() string { return protocol.AgentCodex }

// Detect implements Adapter.
func (c *Codex) Detect(context.Context) (bool, []string, string) {
	var found []string
	for _, h := range c.homes {
		for _, p := range []string{filepath.Join(h, "sessions"), filepath.Join(h, "archived_sessions"), filepath.Join(h, "state_5.sqlite")} {
			if exists(p) {
				found = append(found, p)
			}
		}
	}
	if len(found) == 0 {
		return false, c.homes, ModeNone
	}
	return true, found, ModeFiles
}

type codexThreadInfo struct {
	title, branch, parent, cwd string
}

func (c *Codex) files(ctx context.Context) []string {
	var out []string
	for _, h := range c.homes {
		if fs, err := walkFiles(ctx, filepath.Join(h, "sessions"), func(p string, d fs.DirEntry) bool {
			n := d.Name()
			return strings.HasPrefix(n, "rollout-") && (strings.HasSuffix(n, ".jsonl") || strings.HasSuffix(n, ".jsonl.zst"))
		}); err == nil {
			out = append(out, fs...)
		}
		if fs, err := walkFiles(ctx, filepath.Join(h, "archived_sessions"), func(p string, d fs.DirEntry) bool {
			n := d.Name()
			return strings.HasSuffix(n, ".jsonl") || strings.HasSuffix(n, ".jsonl.zst")
		}); err == nil {
			out = append(out, fs...)
		}
	}
	return out
}

// sqliteReadOnlyDSN builds a read-only DSN for modernc.org/sqlite.
func sqliteReadOnlyDSN(path string, busyMS int) string {
	u := url.URL{Scheme: "file", Path: path}
	q := fmt.Sprintf("mode=ro&immutable=0&_pragma=busy_timeout(%d)", busyMS)
	return u.String() + "?" + q
}

func openReadOnly(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", sqliteReadOnlyDSN(path, 3000))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func tableColumns(ctx context.Context, db *sql.DB, table string) map[string]bool {
	cols := map[string]bool{}
	rows, err := db.QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return cols
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		if rows.Scan(&n) == nil {
			cols[n] = true
		}
	}
	return cols
}

func colOrNull(cols map[string]bool, name string) string {
	if cols[name] {
		return `"` + name + `"`
	}
	return "NULL"
}

func (c *Codex) loadState(ctx context.Context, h *health) map[string]codexThreadInfo {
	info := map[string]codexThreadInfo{}
	for _, home := range c.homes {
		p := filepath.Join(home, "state_5.sqlite")
		if !exists(p) {
			continue
		}
		db, err := openReadOnly(p)
		if err != nil {
			h.fail(errorf("codex state: %v", err))
			continue
		}
		cols := tableColumns(ctx, db, "threads")
		if cols["id"] {
			q := fmt.Sprintf(`SELECT id, %s, %s, %s, %s, %s, %s FROM threads`,
				colOrNull(cols, "title"), colOrNull(cols, "name"), colOrNull(cols, "git_branch"),
				colOrNull(cols, "forked_from_id"), colOrNull(cols, "attached_thread_parent_id"), colOrNull(cols, "cwd"))
			if rows, err := db.QueryContext(ctx, q); err == nil {
				for rows.Next() {
					var id string
					var title, name, branch, forked, attached, cwd sql.NullString
					if err := rows.Scan(&id, &title, &name, &branch, &forked, &attached, &cwd); err != nil {
						h.fail(errorf("codex state row: %v", err))
						continue
					}
					ti := info[id]
					ti.title = firstNonEmpty(name.String, title.String)
					ti.branch = branch.String
					ti.parent = firstNonEmpty(forked.String, attached.String)
					ti.cwd = cwd.String
					info[id] = ti
				}
				rows.Close()
			} else {
				h.fail(errorf("codex state threads: %v", err))
			}
		}
		ecols := tableColumns(ctx, db, "thread_spawn_edges")
		if ecols["parent_thread_id"] && ecols["child_thread_id"] {
			if rows, err := db.QueryContext(ctx, `SELECT parent_thread_id, child_thread_id FROM thread_spawn_edges`); err == nil {
				for rows.Next() {
					var parent, child string
					if rows.Scan(&parent, &child) == nil {
						ti := info[child]
						ti.parent = parent
						info[child] = ti
					}
				}
				rows.Close()
			}
		}
		db.Close()
	}
	return info
}

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

type codexParsed struct {
	acc    *accumulator
	events []protocol.UsageEvent
	lines  int
	mtime  int64
}

// Scan implements Adapter.
func (c *Codex) Scan(ctx context.Context, sinceTS int64) (ScanResult, error) {
	var h health
	installed, _, mode := c.Detect(ctx)
	h.Installed, h.Mode = installed, mode
	res := ScanResult{}
	if !installed {
		res.Health = h.RuntimeHealth
		return res, nil
	}
	state := c.loadState(ctx, &h)
	if len(state) > 0 {
		h.Mode = ModeFiles + "+" + ModeSQLite
	}
	bySession := map[string]*codexParsed{}
	ids := map[string]struct{}{}
	for _, f := range c.files(ctx) {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		mt := fileMTime(f)
		if mt < sinceTS {
			if id := codexIDFromName(filepath.Base(f)); id != "" {
				ids[id] = struct{}{}
			}
			continue
		}
		p, err := c.parseFile(f, &h)
		if err != nil {
			h.fail(err)
			continue
		}
		if p == nil || p.acc.threadID == "" {
			continue
		}
		ids[p.acc.threadID] = struct{}{}
		p.mtime = mt
		// The same session UUID may exist live and archived (moved/compressed); keep the fuller copy.
		if prev := bySession[p.acc.threadID]; prev == nil || p.lines > prev.lines || (p.lines == prev.lines && p.mtime > prev.mtime) {
			bySession[p.acc.threadID] = p
		}
	}
	h.SessionCount = len(ids)
	keys := make([]string, 0, len(bySession))
	for k := range bySession {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		p := bySession[k]
		if ti, ok := state[k]; ok {
			if ti.title != "" {
				p.acc.title = ti.title
			}
			if ti.branch != "" {
				p.acc.gitBranch = ti.branch
			}
			if ti.parent != "" && ti.parent != k {
				p.acc.parentRef = ti.parent
			}
			if p.acc.project == "" && ti.cwd != "" {
				p.acc.project = c.z.Project(ti.cwd)
			}
		}
		if p.acc.last < sinceTS {
			continue
		}
		p.acc.seq = int64(p.lines)
		res.Sessions = append(res.Sessions, p.acc.meta(c.z))
		for _, ev := range p.events {
			if ev.EventTS >= sinceTS {
				res.Events = append(res.Events, ev)
			}
		}
	}
	res.Events = finalizeEvents(res.Events)
	res.Health = h.RuntimeHealth
	return res, nil
}

type codexLine struct {
	Timestamp any             `json:"timestamp"`
	Ordinal   *int64          `json:"ordinal"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
	Metadata  *struct {
		Inherited bool `json:"inherited_user_message"`
	} `json:"metadata"`
}

type codexUsage struct {
	Input      int64 `json:"input_tokens"`
	Cached     int64 `json:"cached_input_tokens"`
	CacheWrite int64 `json:"cache_write_input_tokens"`
	Output     int64 `json:"output_tokens"`
	Reasoning  int64 `json:"reasoning_output_tokens"`
	Total      int64 `json:"total_tokens"`
}

// tokens converts OpenAI-style usage (input includes cached; output includes
// reasoning) into disjoint protocol buckets whose Total() equals input+output.
func (u codexUsage) tokens() protocol.TokenUsage {
	cached := nonNeg(u.Cached)
	cw := nonNeg(u.CacheWrite)
	in := nonNeg(u.Input - cached - cw)
	if u.Input < cached+cw { // provider reported exclusive counters
		in = nonNeg(u.Input)
	}
	reasoning := nonNeg(u.Reasoning)
	out := nonNeg(u.Output - reasoning)
	if u.Output < reasoning {
		out = nonNeg(u.Output)
	}
	return protocol.TokenUsage{Input: in, Output: out, CacheRead: cached, CacheWrite: cw, Reasoning: reasoning}
}

func (u codexUsage) sub(o codexUsage) codexUsage {
	return codexUsage{
		Input: u.Input - o.Input, Cached: u.Cached - o.Cached, CacheWrite: u.CacheWrite - o.CacheWrite,
		Output: u.Output - o.Output, Reasoning: u.Reasoning - o.Reasoning, Total: u.Total - o.Total,
	}
}

var patchFileRe = regexp.MustCompile(`(?m)^\*\*\* (?:Update|Add|Delete) File: (.+)$`)

func openMaybeZstd(path string) (io.ReadCloser, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if !strings.HasSuffix(path, ".zst") {
		return f, nil
	}
	dec, err := zstd.NewReader(f, zstd.WithDecoderConcurrency(1))
	if err != nil {
		f.Close()
		return nil, err
	}
	return &zstdReadCloser{dec: dec, f: f}, nil
}

type zstdReadCloser struct {
	dec *zstd.Decoder
	f   *os.File
}

func (z *zstdReadCloser) Read(p []byte) (int, error) { return z.dec.Read(p) }
func (z *zstdReadCloser) Close() error {
	z.dec.Close()
	return z.f.Close()
}

func (c *Codex) parseFile(path string, h *health) (*codexParsed, error) {
	rc, err := openMaybeZstd(path)
	if err != nil {
		return nil, err
	}
	defer rc.Close()

	acc := newAccumulator(protocol.AgentCodex, ParserCodex)
	p := &codexParsed{acc: acc}
	var (
		model        string
		records      []protocol.UsageEvent
		counts       []protocol.UsageEvent
		prevTotal    codexUsage
		havePrev     bool
		toolsPending = map[string]int{}
		recIDs       = map[string]struct{}{}
		userFromEvt  bool
	)
	base := filepath.Base(path)
	err = forEachLine(rc, func(lineNo int, line []byte) {
		p.lines = lineNo
		var l codexLine
		if err := json.Unmarshal(line, &l); err != nil {
			h.fail(errorf("codex %s:%d: %v", base, lineNo, err))
			return
		}
		ts := parseTS(l.Timestamp)
		var pl map[string]json.RawMessage
		if len(l.Payload) > 0 {
			if err := json.Unmarshal(l.Payload, &pl); err != nil {
				h.fail(errorf("codex %s:%d: payload: %v", base, lineNo, err))
				return
			}
		}
		str := func(k string) string {
			var s string
			_ = json.Unmarshal(pl[k], &s)
			return s
		}
		lineID := fmt.Sprintf("l%d", lineNo)
		if l.Ordinal != nil {
			lineID = fmt.Sprintf("o%d", *l.Ordinal)
		}

		switch l.Type {
		case "session_meta":
			if acc.threadID == "" {
				acc.threadID = str("id")
				if acc.threadID == "" {
					acc.threadID = str("session_id")
				}
				acc.parentRef = firstNonEmpty(str("forked_from_id"), str("parent_thread_id"))
				if acc.parentRef == acc.threadID {
					acc.parentRef = ""
				}
				if str("originator") == GatewayOpenBot {
					acc.gateway = GatewayOpenBot
				}
				if cwd := str("cwd"); cwd != "" {
					acc.project = c.z.Project(cwd)
				}
				var git struct {
					Branch string `json:"branch"`
				}
				if json.Unmarshal(pl["git"], &git) == nil && git.Branch != "" {
					acc.gitBranch = git.Branch
				}
				acc.touch(parseTS(str("timestamp")))
			}
			acc.touch(ts)
			return
		case "turn_context":
			if m := str("model"); m != "" {
				model = m
			}
		case "token_usage_record":
			acc.touch(ts)
			tid := str("thread_id")
			if tid != "" && acc.threadID != "" && tid != acc.threadID {
				return // inherited from a parent/forked thread
			}
			var u codexUsage
			if err := json.Unmarshal(pl["usage"], &u); err != nil {
				h.fail(errorf("codex %s:%d: usage: %v", base, lineNo, err))
				return
			}
			id := str("response_id")
			if id == "" {
				id = "rec:" + lineID
			}
			if _, dup := recIDs[id]; dup {
				return
			}
			recIDs[id] = struct{}{}
			m := str("model")
			if m == "" {
				m = model
			} else {
				model = m
			}
			records = append(records, protocol.UsageEvent{
				Agent: protocol.AgentCodex, SourceEventID: id, EventTS: ts, Model: m,
				Tokens: u.tokens(), ParserVersion: ParserCodex, ToolCounts: drainTools(toolsPending),
			})
			return
		case "event_msg":
			acc.touch(ts)
			switch str("type") {
			case "token_count":
				var info struct {
					Total *codexUsage `json:"total_token_usage"`
				}
				if json.Unmarshal(pl["info"], &info) != nil || info.Total == nil {
					return
				}
				d := *info.Total
				if havePrev {
					d = info.Total.sub(prevTotal)
				}
				if havePrev && info.Total.Total < prevTotal.Total {
					d = codexUsage{} // counter reset; ignore
				}
				prevTotal, havePrev = *info.Total, true
				if d.Total > 0 || d.Input > 0 || d.Output > 0 {
					counts = append(counts, protocol.UsageEvent{
						Agent: protocol.AgentCodex, SourceEventID: "tc:" + lineID, EventTS: ts, Model: model,
						Tokens: d.tokens(), ParserVersion: ParserCodex,
					})
				}
			case "user_message":
				// event_msg:user_message is the authoritative human prompt.
				if msg := str("message"); msg != "" && !userFromEvt {
					acc.firstReq = msg
					userFromEvt = true
				}
			case "agent_message":
				if msg := str("message"); msg != "" {
					acc.lastReply = msg
				}
			case "task_complete":
				if msg := str("last_agent_message"); msg != "" {
					acc.lastReply = msg
				}
			case "error", "stream_error":
				acc.errors++
			case "thread_name_updated":
				if n := firstNonEmpty(str("thread_name"), str("name")); n != "" {
					acc.title = n
				}
			}
			return
		case "response_item":
			acc.touch(ts)
			switch str("type") {
			case "message":
				role := str("role")
				txt := textOf(pl["content"], "input_text", "output_text", "text")
				if role == "user" && acc.firstReq == "" && !isCodexContextText(txt) {
					if l.Metadata == nil || !l.Metadata.Inherited {
						acc.firstReq = txt
					}
				}
				if role == "assistant" && strings.TrimSpace(txt) != "" {
					acc.lastReply = txt
				}
			case "function_call", "custom_tool_call", "local_shell_call", "tool_search_call", "web_search_call":
				name := str("name")
				if name == "" {
					name = str("type")
				}
				acc.tool(name)
				toolsPending[name]++
				input := str("input") + "\n" + str("arguments")
				for _, m := range patchFileRe.FindAllStringSubmatch(input, -1) {
					acc.file(strings.TrimSpace(m[1]))
				}
				if args := parseArgs(str("arguments")); args != nil {
					if name == "apply_patch" || name == "write_file" || name == "edit_file" {
						for _, fp := range pathArgs(args) {
							acc.file(fp)
						}
					}
				}
				if strings.Contains(input, "git commit") {
					acc.commits++
				}
			}
			return
		}
		acc.touch(ts)
	})
	if err != nil {
		h.fail(errorf("codex %s: %v", base, err))
	}
	if acc.threadID == "" {
		// Fall back to the UUID embedded in the file name.
		acc.threadID = codexIDFromName(base)
		if acc.threadID == "" {
			return nil, errorf("codex %s: missing session_meta", base)
		}
	}
	if acc.last == 0 {
		acc.touch(fileMTime(path))
	}
	src := records
	if len(src) == 0 {
		src = counts
	}
	for i := range src {
		src[i].ThreadID = acc.threadID
		if src[i].EventTS <= 0 {
			src[i].EventTS = acc.last
		}
	}
	p.events = src
	return p, nil
}

var codexUUIDRe = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

func codexIDFromName(name string) string {
	all := codexUUIDRe.FindAllString(name, -1)
	if len(all) == 0 {
		return ""
	}
	return all[len(all)-1]
}

func drainTools(m map[string]int) map[string]int {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]int, len(m))
	for k, v := range m {
		out[k] = v
		delete(m, k)
	}
	return out
}

func isCodexContextText(s string) bool {
	t := strings.TrimSpace(s)
	if t == "" {
		return true
	}
	for _, p := range []string{"<environment_context>", "<user_instructions>", "# AGENTS.md", "<permissions", "<INSTRUCTIONS>", "<turn_aborted>"} {
		if strings.HasPrefix(t, p) {
			return true
		}
	}
	return false
}
