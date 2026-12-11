package edge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"sort"
	"sync"
	"time"

	"github.com/Cybecho/agentlog/internal/adapters"
	"github.com/Cybecho/agentlog/pkg/protocol"
)

const (
	// checkpointOverlapSec re-reads a small window to tolerate clock skew and late writes;
	// the server dedups by (collector, agent, thread, source_event_id).
	checkpointOverlapSec = 600
	// maxItemsPerPayload bounds the size of one outbox row / ingest request.
	maxItemsPerPayload = 400
	statusKey          = "status"
)

// Status is persisted in checkpoints for `agentlog status`.
type Status struct {
	LastScanAt    int64  `json:"last_scan_at,omitempty"`
	LastAckAt     int64  `json:"last_ack_at,omitempty"`
	LastError     string `json:"last_error,omitempty"`
	LastSendError string `json:"last_send_error,omitempty"`
}

type sinceCheckpoint struct {
	SinceTS int64 `json:"since_ts"`
}

// Scanner runs adapters, fills the outbox and delivers it.
type Scanner struct {
	Cfg      *Config
	Store    *Store // nil in dry-run / preview mode
	Client   *Client
	Adapters []adapters.Adapter
	Version  string
	Now      func() time.Time

	mu         sync.Mutex
	lastHealth map[string]protocol.RuntimeHealth
	lastError  string
}

// NewScanner wires adapters with config-driven options. home "" means the current user's home.
func NewScanner(cfg *Config, store *Store, client *Client, version, home string) *Scanner {
	opts := adapters.Options{Home: home, RuntimePaths: cfg.RuntimePaths, IncludeSnippets: cfg.IncludeSnippets}
	if store != nil {
		opts.Snapshots = store
	} else {
		opts.Snapshots = adapters.NewMemorySnapshots()
	}
	return &Scanner{Cfg: cfg, Store: store, Client: client, Adapters: adapters.All(opts), Version: version, Now: time.Now}
}

func (s *Scanner) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Collected is the normalized, filtered result of running all adapters once.
type Collected struct {
	ScanStart   int64
	Sessions    []protocol.SessionMeta
	Events      []protocol.UsageEvent
	Snapshots   []adapters.HermesSnapshot
	Health      map[string]protocol.RuntimeHealth
	Checkpoints map[string]any
	Excluded    int
	Errors      []string
}

// ScanOptions controls forced history collection and upload progress.
type ScanOptions struct {
	Full     bool
	SinceTS  int64
	Progress io.Writer
}

// Collect runs every adapter. With useCheckpoints it scans incrementally from the stored checkpoints.
func (s *Scanner) Collect(ctx context.Context, useCheckpoints bool, options ...ScanOptions) (*Collected, error) {
	var opt ScanOptions
	if len(options) > 0 {
		opt = options[0]
	}
	start := s.now().Unix()
	out := &Collected{ScanStart: start, Health: map[string]protocol.RuntimeHealth{}, Checkpoints: map[string]any{}}
	for _, a := range s.Adapters {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		key := "since:" + a.Name()
		var since int64
		if useCheckpoints && s.Store != nil && !opt.Full && opt.SinceTS <= 0 {
			var cp sinceCheckpoint
			if ok, err := s.Store.GetCheckpoint(ctx, key, &cp); err == nil && ok {
				since = cp.SinceTS
			}
		}
		if opt.SinceTS > 0 && !opt.Full {
			since = opt.SinceTS
		}
		var res adapters.ScanResult
		var err error
		aStart := time.Now()
		if opt.Progress != nil {
			fmt.Fprintf(opt.Progress, "scanning %s...\n", a.Name())
		}
		if h, ok := a.(interface {
			ScanBackfill(context.Context, int64) (adapters.ScanResult, error)
		}); ok && (opt.Full || opt.SinceTS > 0) {
			res, err = h.ScanBackfill(ctx, since)
		} else {
			res, err = a.Scan(ctx, since)
		}
		if opt.Progress != nil {
			fmt.Fprintf(opt.Progress, "scanned %s: sessions=%d events=%d (%s)\n", a.Name(), len(res.Sessions), len(res.Events), time.Since(aStart).Round(time.Millisecond))
		}
		h := res.Health
		if err != nil {
			h.LastError = adapters.TruncateRunes(adapters.Redact(err.Error()), 300)
			h.ParseErrors++
			out.Errors = append(out.Errors, fmt.Sprintf("%s: %s", a.Name(), h.LastError))
		} else {
			next := start - checkpointOverlapSec
			if next < 0 {
				next = 0
			}
			out.Checkpoints[key] = sinceCheckpoint{SinceTS: next}
		}
		out.Health[a.Name()] = h
		out.Sessions = append(out.Sessions, res.Sessions...)
		out.Events = append(out.Events, res.Events...)
		out.Snapshots = append(out.Snapshots, res.Snapshots...)
	}
	out.Excluded = s.filterExcluded(out)
	collectorID := s.Cfg.CollectorID
	for i := range out.Sessions {
		out.Sessions[i].CollectorID = collectorID
		if out.Sessions[i].Schema == "" {
			out.Sessions[i].Schema = protocol.SchemaVersion
		}
	}
	for i := range out.Events {
		out.Events[i].CollectorID = collectorID
	}
	s.mu.Lock()
	s.lastHealth = out.Health
	s.mu.Unlock()
	return out, nil
}

// filterExcluded drops sessions (and their descendants' and own events) whose project is excluded.
func (s *Scanner) filterExcluded(c *Collected) int {
	if len(s.Cfg.ExcludedProjects) == 0 {
		return 0
	}
	type key struct{ agent, thread string }
	excluded := map[key]bool{}
	for _, sm := range c.Sessions {
		if s.Cfg.IsExcluded(sm.Project) {
			excluded[key{sm.Agent, sm.ThreadID}] = true
		}
	}
	// Propagate to children (subagents inherit the parent's project).
	for changed := true; changed; {
		changed = false
		for _, sm := range c.Sessions {
			k := key{sm.Agent, sm.ThreadID}
			if !excluded[k] && sm.ParentRef != "" && excluded[key{sm.Agent, sm.ParentRef}] {
				excluded[k] = true
				changed = true
			}
		}
	}
	if len(excluded) == 0 {
		return 0
	}
	sessions := c.Sessions[:0]
	for _, sm := range c.Sessions {
		if !excluded[key{sm.Agent, sm.ThreadID}] {
			sessions = append(sessions, sm)
		}
	}
	events := c.Events[:0]
	for _, ev := range c.Events {
		if !excluded[key{ev.Agent, ev.ThreadID}] {
			events = append(events, ev)
		}
	}
	c.Sessions, c.Events = sessions, events
	return len(excluded)
}

// BuildPayloads groups sessions with their events (per thread) into bounded ingest requests.
func BuildPayloads(sessions []protocol.SessionMeta, events []protocol.UsageEvent, maxItems int) []protocol.IngestRequest {
	if maxItems <= 0 {
		maxItems = maxItemsPerPayload
	}
	type key struct{ agent, thread string }
	type group struct {
		sessions []protocol.SessionMeta
		events   []protocol.UsageEvent
	}
	groups := map[key]*group{}
	var order []key
	get := func(k key) *group {
		g := groups[k]
		if g == nil {
			g = &group{}
			groups[k] = g
			order = append(order, k)
		}
		return g
	}
	for _, sm := range sessions {
		g := get(key{sm.Agent, sm.ThreadID})
		g.sessions = append(g.sessions, sm)
	}
	for _, ev := range events {
		g := get(key{ev.Agent, ev.ThreadID})
		g.events = append(g.events, ev)
	}
	var out []protocol.IngestRequest
	cur := protocol.IngestRequest{Schema: protocol.SchemaVersion}
	n := 0
	flush := func() {
		if n > 0 {
			out = append(out, cur)
		}
		cur = protocol.IngestRequest{Schema: protocol.SchemaVersion}
		n = 0
	}
	for _, k := range order {
		g := groups[k]
		// Sessions travel in the same request as (the first chunk of) their events.
		if n > 0 && n+len(g.sessions)+len(g.events) > maxItems {
			flush()
		}
		cur.Sessions = append(cur.Sessions, g.sessions...)
		n += len(g.sessions)
		for _, ev := range g.events {
			if n >= maxItems {
				flush()
			}
			cur.Events = append(cur.Events, ev)
			n++
		}
	}
	flush()
	return out
}

// Report summarizes one scan cycle.
type Report struct {
	Paused    bool
	DryRun    bool
	Sessions  int
	Events    int
	Excluded  int
	Enqueued  int
	Sent      int
	Pending   int
	SendError string
	Health    map[string]protocol.RuntimeHealth
	Errors    []string
}

// ScanOnce collects, enqueues (atomically with checkpoints/snapshots) and flushes.
func (s *Scanner) ScanOnce(ctx context.Context, dryRun bool, options ...ScanOptions) (Report, error) {
	var opt ScanOptions
	if len(options) > 0 {
		opt = options[0]
	}
	rep := Report{DryRun: dryRun}
	if s.Cfg.Paused && !dryRun {
		rep.Paused = true
		if s.Store != nil {
			rep.Pending, _ = s.Store.PendingCount(ctx)
		}
		_, err := s.Flush(ctx) // heartbeat still reports the paused state
		if err != nil {
			rep.SendError = err.Error()
		}
		return rep, nil
	}
	c, err := s.Collect(ctx, !dryRun, opt)
	if err != nil {
		return rep, err
	}
	rep.Sessions, rep.Events, rep.Excluded, rep.Health, rep.Errors = len(c.Sessions), len(c.Events), c.Excluded, c.Health, c.Errors
	if dryRun {
		return rep, nil
	}
	if s.Store == nil {
		return rep, errors.New("scan requires a store")
	}
	reqs := BuildPayloads(c.Sessions, c.Events, maxItemsPerPayload)
	payloads := make([][]byte, 0, len(reqs))
	for _, r := range reqs {
		b, err := json.Marshal(r)
		if err != nil {
			return rep, err
		}
		payloads = append(payloads, b)
	}
	st := s.loadStatus(ctx)
	st.LastScanAt = c.ScanStart
	st.LastError = ""
	if len(c.Errors) > 0 {
		st.LastError = c.Errors[len(c.Errors)-1]
	}
	c.Checkpoints[statusKey] = st
	if err := s.Store.Commit(ctx, payloads, c.Checkpoints, c.Snapshots); err != nil {
		return rep, fmt.Errorf("enqueue: %w", err)
	}
	s.mu.Lock()
	s.lastError = st.LastError
	s.mu.Unlock()
	rep.Enqueued = len(payloads)
	sent, ferr := s.flush(ctx, opt.Progress)
	rep.Sent = sent
	if ferr != nil {
		rep.SendError = ferr.Error()
	}
	rep.Pending, _ = s.Store.PendingCount(ctx)
	return rep, nil
}

func (s *Scanner) loadStatus(ctx context.Context) Status {
	var st Status
	if s.Store != nil {
		_, _ = s.Store.GetCheckpoint(ctx, statusKey, &st)
	}
	return st
}

// LoadStatus returns the persisted status.
func (s *Scanner) LoadStatus(ctx context.Context) Status { return s.loadStatus(ctx) }

// Heartbeat builds the current heartbeat payload.
func (s *Scanner) Heartbeat(ctx context.Context) protocol.HeartbeatPayload {
	host, _ := os.Hostname()
	hb := protocol.HeartbeatPayload{
		CollectorVersion: s.Version,
		Hostname:         host,
		OS:               runtime.GOOS,
		Arch:             runtime.GOARCH,
		Paused:           s.Cfg.Paused,
	}
	if s.Store != nil {
		hb.OutboxPending, _ = s.Store.PendingCount(ctx)
	}
	s.mu.Lock()
	if len(s.lastHealth) > 0 {
		hb.Runtimes = make(map[string]protocol.RuntimeHealth, len(s.lastHealth))
		for k, v := range s.lastHealth {
			hb.Runtimes[k] = v
		}
	}
	hb.LastError = s.lastError
	s.mu.Unlock()
	if hb.LastError == "" {
		st := s.loadStatus(ctx)
		hb.LastError = firstNonEmptyStr(st.LastSendError, st.LastError)
	}
	return hb
}

func firstNonEmptyStr(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}

// Flush sends pending outbox rows in order (heartbeat attached to the first
// request, or sent alone when the outbox is empty). Rows are deleted only
// after an ACK; on failure the row stays and delivery stops until next time.
func (s *Scanner) Flush(ctx context.Context) (int, error) { return s.flush(ctx, nil) }

func (s *Scanner) flush(ctx context.Context, progress io.Writer) (int, error) {
	if s.Client == nil || !s.Cfg.Paired() {
		return 0, errors.New("not paired")
	}
	hb := s.Heartbeat(ctx)
	sent := 0
	var rows []OutboxRow
	if s.Store != nil {
		var err error
		limit, countErr := s.Store.PendingCount(ctx)
		if countErr != nil {
			return 0, countErr
		}
		rows, err = s.Store.Pending(ctx, limit)
		if err != nil {
			return 0, err
		}
	}
	recordErr := func(err error) {
		if s.Store == nil {
			return
		}
		st := s.loadStatus(ctx)
		if err != nil {
			st.LastSendError = adapters.TruncateRunes(adapters.Redact(err.Error()), 300)
		} else {
			st.LastSendError = ""
			st.LastAckAt = s.now().Unix()
		}
		_ = s.Store.SetCheckpoint(ctx, statusKey, st)
	}
	if len(rows) == 0 {
		_, err := s.Client.SendIngest(ctx, protocol.IngestRequest{Schema: protocol.SchemaVersion, Heartbeat: &hb})
		recordErr(err)
		return 0, err
	}
	totalEvents := 0
	for _, row := range rows {
		var req protocol.IngestRequest
		if json.Unmarshal(row.Payload, &req) == nil {
			totalEvents += len(req.Events)
		}
	}
	eventsSent := 0
	for i, row := range rows {
		if ctx.Err() != nil {
			return sent, ctx.Err()
		}
		var req protocol.IngestRequest
		if err := json.Unmarshal(row.Payload, &req); err != nil {
			// Corrupt row: keep it for inspection but do not block the queue forever.
			_ = s.Store.MarkFailed(ctx, row.ID, fmt.Errorf("corrupt payload: %w", err))
			continue
		}
		if i == 0 {
			h := hb
			req.Heartbeat = &h
		}
		if _, err := s.Client.SendIngest(ctx, req); err != nil {
			_ = s.Store.MarkFailed(ctx, row.ID, err)
			recordErr(err)
			return sent, err
		}
		if err := s.Store.Ack(ctx, row.ID); err != nil {
			return sent, err
		}
		sent++
		eventsSent += len(req.Events)
		if progress != nil {
			fmt.Fprintf(progress, "uploading batch %d/%d (events sent: %d/%d)\n", i+1, len(rows), eventsSent, totalEvents)
		}
	}
	recordErr(nil)
	return sent, nil
}

// Run loops: heartbeat every HeartbeatInterval, scan every ScanInterval, until ctx is done.
func (s *Scanner) Run(ctx context.Context, onReport func(Report, error), options ...ScanOptions) error {
	var opt ScanOptions
	if len(options) > 0 {
		opt = options[0]
	}
	scanEvery := time.Duration(s.Cfg.ScanInterval()) * time.Second
	hbEvery := time.Duration(s.Cfg.HeartbeatInterval()) * time.Second
	scanT := time.NewTicker(scanEvery)
	defer scanT.Stop()
	hbT := time.NewTicker(hbEvery)
	defer hbT.Stop()
	doScan := func() {
		rep, err := s.ScanOnce(ctx, false, opt)
		opt.Full = false
		opt.SinceTS = 0
		if onReport != nil {
			onReport(rep, err)
		}
	}
	doScan()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-scanT.C:
			doScan()
		case <-hbT.C:
			_, _ = s.Flush(ctx) // heartbeat (+ any outbox backlog)
		}
	}
}

// SortSessionsRecent orders sessions by last activity (newest first).
func SortSessionsRecent(ss []protocol.SessionMeta) {
	sort.SliceStable(ss, func(i, j int) bool { return ss[i].LastActivityAt > ss[j].LastActivityAt })
}
