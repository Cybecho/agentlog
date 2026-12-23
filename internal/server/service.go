package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/Cybecho/agentlog/internal/blocks"
	"github.com/Cybecho/agentlog/internal/store"
	"github.com/Cybecho/agentlog/internal/summarizer"
	"github.com/Cybecho/agentlog/pkg/protocol"
)

const (
	pairCodeTTL        = 10 * time.Minute
	maxIngestSessions  = 5_000
	maxIngestEvents    = 50_000
	recentBlocksLimit  = 10
	defaultCollectorHx = "#6b7280"
)

var (
	pairCodeRe = regexp.MustCompile(`^[0-9]{6}$`)
	colorRe    = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
)

// service holds the business logic; handlers only translate HTTP <-> service.
type service struct {
	repo        store.Repository
	engine      *blocks.Engine
	sum         *summarizer.Summarizer
	now         func() time.Time
	autoApprove bool

	// cache holds read-endpoint responses tagged with dataGen; bumpGen()
	// after every write invalidates all of them at once.
	cache   *responseCache
	dataGen atomic.Uint64
}

func newToken() (string, error) {
	b := make([]byte, 32) // 256-bit
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func (sv *service) settings(ctx context.Context) (protocol.ServerSettings, *time.Location, error) {
	st, err := sv.repo.GetSettings(ctx)
	if err != nil {
		return st, nil, err
	}
	loc, err := time.LoadLocation(st.Timezone)
	if err != nil {
		loc, _ = time.LoadLocation(blocks.DefaultTimezone)
		if loc == nil {
			loc = time.FixedZone("KST", 9*3600)
		}
	}
	return st, loc, nil
}

// ---------------------------------------------------------------- pairing

func (sv *service) createPairCode(ctx context.Context, req protocol.PairCodeRequest) (protocol.PairCodeResponse, error) {
	auto := true
	if req.AutoApprove != nil {
		auto = *req.AutoApprove
	}
	req.Name = clip(strings.TrimSpace(req.Name), 255)
	req.Color = strings.TrimSpace(req.Color)
	if req.Color != "" && !colorRe.MatchString(req.Color) {
		return protocol.PairCodeResponse{}, errBadRequest("invalid color")
	}
	exp := sv.now().Add(pairCodeTTL).Unix()
	for range 8 {
		n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
		if err != nil {
			return protocol.PairCodeResponse{}, err
		}
		code := fmt.Sprintf("%06d", n.Int64())
		err = sv.repo.CreatePairingCode(ctx, code, exp, store.PairingOptions{Name: req.Name, Color: req.Color, AutoApprove: auto})
		if errors.Is(err, store.ErrDuplicateKey) {
			continue
		}
		if err != nil {
			return protocol.PairCodeResponse{}, err
		}
		return protocol.PairCodeResponse{Code: code, ExpiresAt: exp, Name: req.Name, Color: req.Color, AutoApprove: auto}, nil
	}
	return protocol.PairCodeResponse{}, errors.New("could not allocate a unique pairing code")
}

func (sv *service) registerCollector(ctx context.Context, req protocol.PairRegisterRequest, remoteIP string) (protocol.PairRegisterResponse, error) {
	code := strings.TrimSpace(req.Code)
	if !pairCodeRe.MatchString(code) {
		return protocol.PairRegisterResponse{}, toAPIError(store.ErrInvalidCode)
	}
	token, err := newToken()
	if err != nil {
		return protocol.PairRegisterResponse{}, err
	}
	now := sv.now().Unix()
	host := clip(strings.TrimSpace(req.Hostname), 255)
	c := store.Collector{
		ID:               uuid.NewString(),
		Name:             host,
		Color:            defaultCollectorHx,
		Hostname:         host,
		LastIP:           clip(strings.TrimSpace(remoteIP), 64),
		OS:               clip(req.OS, 64),
		Arch:             clip(req.Arch, 64),
		CollectorVersion: clip(req.CollectorVersion, 64),
		TokenHash:        store.HashToken(token),
		Approved:         sv.autoApprove,
		LastHeartbeatAt:  now,
		CreatedAt:        now,
	}
	if err := sv.repo.RegisterCollectorWithCode(ctx, code, now, c); err != nil {
		return protocol.PairRegisterResponse{}, err
	}
	sv.bumpGen()
	c, err = sv.repo.GetCollector(ctx, c.ID)
	if err != nil {
		return protocol.PairRegisterResponse{}, err
	}
	status := protocol.CollectorStatusPending
	if c.Approved {
		status = protocol.CollectorStatusOnline
	}
	return protocol.PairRegisterResponse{CollectorID: c.ID, Token: token, Approved: c.Approved, Status: status}, nil
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// ---------------------------------------------------------------- collectors

func collectorStatus(c store.Collector, st protocol.ServerSettings, now int64) string {
	switch {
	case !c.Approved && !c.Revoked:
		return protocol.CollectorStatusPending
	case c.Revoked:
		return protocol.CollectorStatusOffline
	case c.Paused:
		return protocol.CollectorStatusPaused
	case c.LastError != "" || outboxAlerts(c, st, now):
		return protocol.CollectorStatusError
	}
	last := max(c.LastHeartbeatAt, c.LastIngestAt)
	if last <= 0 {
		return protocol.CollectorStatusOffline
	}
	age := now - last
	switch {
	case age <= int64(st.DelayedThresholdSec):
		return protocol.CollectorStatusOnline
	case age <= int64(st.OfflineThresholdSec):
		return protocol.CollectorStatusDelayed
	default:
		return protocol.CollectorStatusOffline
	}
}

// outboxAlerts flags a backlog at the configured threshold. An offline node
// also warns at half that threshold (at least 10, and never above the
// threshold) so a queue of 95 items is not ignored when the threshold is 100.
func outboxAlerts(c store.Collector, st protocol.ServerSettings, now int64) bool {
	if st.OutboxAlertThreshold <= 0 || c.OutboxPending <= 0 {
		return false
	}
	if c.OutboxPending >= st.OutboxAlertThreshold {
		return true
	}
	floor := st.OutboxAlertThreshold / 2
	if floor < 10 {
		floor = 10
	}
	if floor > st.OutboxAlertThreshold {
		floor = st.OutboxAlertThreshold
	}
	return heartbeatOffline(c, st, now) && c.OutboxPending >= floor
}

func heartbeatOffline(c store.Collector, st protocol.ServerSettings, now int64) bool {
	last := max(c.LastHeartbeatAt, c.LastIngestAt)
	if last <= 0 {
		return true
	}
	return now-last > int64(st.OfflineThresholdSec)
}

func dayBounds(t time.Time, loc *time.Location) (int64, int64) {
	l := t.In(loc)
	start := time.Date(l.Year(), l.Month(), l.Day(), 0, 0, 0, 0, loc)
	return start.Unix(), start.AddDate(0, 0, 1).Unix()
}

type todayUsage struct {
	tokens map[string]protocol.TokenUsage
	agents map[string][]string
	byAgnt map[string]protocol.TokenUsage
	total  protocol.TokenUsage
}

func (sv *service) today(ctx context.Context, loc *time.Location, collectorID string) (todayUsage, error) {
	from, to := dayBounds(sv.now(), loc)
	totals, err := sv.repo.TokenTotals(ctx, store.EventFilter{FromTS: from, ToTS: to, CollectorID: collectorID})
	if err != nil {
		return todayUsage{}, err
	}
	u := todayUsage{tokens: map[string]protocol.TokenUsage{}, agents: map[string][]string{}, byAgnt: map[string]protocol.TokenUsage{}}
	for _, t := range totals {
		ct := u.tokens[t.CollectorID]
		ct.Add(t.Tokens)
		u.tokens[t.CollectorID] = ct
		if t.EventCount > 0 {
			u.agents[t.CollectorID] = append(u.agents[t.CollectorID], t.Agent)
		}
		at := u.byAgnt[t.Agent]
		at.Add(t.Tokens)
		u.byAgnt[t.Agent] = at
		u.total.Add(t.Tokens)
	}
	for k := range u.agents {
		sort.Strings(u.agents[k])
	}
	return u, nil
}

func toInfo(c store.Collector, st protocol.ServerSettings, now int64, u todayUsage) protocol.CollectorInfo {
	return protocol.CollectorInfo{
		ID:               c.ID,
		Name:             c.Name,
		Color:            c.Color,
		Hostname:         c.Hostname,
		LastIP:           c.LastIP,
		OS:               c.OS,
		Arch:             c.Arch,
		CollectorVersion: c.CollectorVersion,
		Status:           collectorStatus(c, st, now),
		Approved:         c.Approved,
		Revoked:          c.Revoked,
		Paused:           c.Paused,
		OutboxPending:    c.OutboxPending,
		LastHeartbeatAt:  c.LastHeartbeatAt,
		LastIngestAt:     c.LastIngestAt,
		LastError:        c.LastError,
		TodayTokens:      u.tokens[c.ID],
		ActiveAgents:     u.agents[c.ID],
		Runtimes:         c.Runtimes,
		CreatedAt:        c.CreatedAt,
	}
}

func (sv *service) listCollectors(ctx context.Context) ([]protocol.CollectorInfo, todayUsage, error) {
	st, loc, err := sv.settings(ctx)
	if err != nil {
		return nil, todayUsage{}, err
	}
	cols, err := sv.repo.ListCollectors(ctx)
	if err != nil {
		return nil, todayUsage{}, err
	}
	u, err := sv.today(ctx, loc, "")
	if err != nil {
		return nil, todayUsage{}, err
	}
	now := sv.now().Unix()
	out := make([]protocol.CollectorInfo, 0, len(cols))
	for _, c := range cols {
		out = append(out, toInfo(c, st, now, u))
	}
	return out, u, nil
}

func (sv *service) getCollector(ctx context.Context, id string) (protocol.CollectorInfo, error) {
	st, loc, err := sv.settings(ctx)
	if err != nil {
		return protocol.CollectorInfo{}, err
	}
	c, err := sv.repo.GetCollector(ctx, id)
	if err != nil {
		return protocol.CollectorInfo{}, err
	}
	u, err := sv.today(ctx, loc, id)
	if err != nil {
		return protocol.CollectorInfo{}, err
	}
	return toInfo(c, st, sv.now().Unix(), u), nil
}

func (sv *service) updateCollector(ctx context.Context, id string, req protocol.CollectorUpdateRequest) (protocol.CollectorInfo, error) {
	name := clip(strings.TrimSpace(req.Name), 100)
	color := strings.TrimSpace(req.Color)
	if name == "" && color == "" {
		return protocol.CollectorInfo{}, errBadRequest("name or color is required")
	}
	if color != "" && !colorRe.MatchString(color) {
		return protocol.CollectorInfo{}, errBadRequest("color must be #RRGGBB")
	}
	if _, err := sv.repo.UpdateCollector(ctx, id, name, color); err != nil {
		return protocol.CollectorInfo{}, err
	}
	sv.bumpGen()
	return sv.getCollector(ctx, id)
}

func (sv *service) approveCollector(ctx context.Context, id string, req protocol.PairApproveRequest) (protocol.CollectorInfo, error) {
	name := clip(strings.TrimSpace(req.Name), 100)
	color := strings.TrimSpace(req.Color)
	if color != "" && !colorRe.MatchString(color) {
		return protocol.CollectorInfo{}, errBadRequest("color must be #RRGGBB")
	}
	c, err := sv.repo.GetCollector(ctx, id)
	if err != nil {
		return protocol.CollectorInfo{}, err
	}
	if c.Revoked {
		return protocol.CollectorInfo{}, newErr(http.StatusConflict, "collector_revoked", "revoked collectors cannot be approved")
	}
	if _, err := sv.repo.ApproveCollector(ctx, id, name, color); err != nil {
		return protocol.CollectorInfo{}, err
	}
	sv.bumpGen()
	return sv.getCollector(ctx, id)
}

func (sv *service) rotateToken(ctx context.Context, id string) (protocol.CollectorRotateResponse, error) {
	token, err := newToken()
	if err != nil {
		return protocol.CollectorRotateResponse{}, err
	}
	if err := sv.repo.RotateCollectorToken(ctx, id, store.HashToken(token)); err != nil {
		return protocol.CollectorRotateResponse{}, err
	}
	return protocol.CollectorRotateResponse{CollectorID: id, Token: token}, nil
}

func (sv *service) revokeCollector(ctx context.Context, id string) error {
	if err := sv.repo.RevokeCollector(ctx, id); err != nil {
		return err
	}
	sv.bumpGen()
	return nil
}

func (sv *service) deleteCollector(ctx context.Context, id string) error {
	if err := sv.repo.DeleteCollector(ctx, id); err != nil {
		return err
	}
	sv.bumpGen()
	return nil
}

// ---------------------------------------------------------------- ingest

func (sv *service) authenticateCollector(ctx context.Context, bearer string) (store.Collector, error) {
	if bearer == "" {
		return store.Collector{}, errInvalidToken
	}
	c, err := sv.repo.GetCollectorByTokenHash(ctx, store.HashToken(bearer))
	if errors.Is(err, store.ErrNotFound) {
		return store.Collector{}, errInvalidToken
	}
	if err != nil {
		return store.Collector{}, err
	}
	if c.Revoked {
		return store.Collector{}, errInvalidToken
	}
	if !c.Approved {
		return store.Collector{}, errNotApproved
	}
	return c, nil
}

func (sv *service) ingest(ctx context.Context, c store.Collector, req protocol.IngestRequest, remoteIP string) (protocol.IngestResponse, error) {
	if req.Schema != "" && req.Schema != protocol.SchemaVersion {
		return protocol.IngestResponse{}, errBadRequest(fmt.Sprintf("unsupported schema %q (want %q)", req.Schema, protocol.SchemaVersion))
	}
	if len(req.Sessions) > maxIngestSessions || len(req.Events) > maxIngestEvents {
		return protocol.IngestResponse{}, errPayloadTooBig
	}
	for i := range req.Sessions {
		req.Sessions[i].CollectorID = c.ID
		if err := req.Sessions[i].Validate(); err != nil {
			return protocol.IngestResponse{}, errBadRequest(fmt.Sprintf("sessions[%d]: %v", i, err))
		}
	}
	for i := range req.Events {
		req.Events[i].CollectorID = c.ID
		if err := req.Events[i].Validate(); err != nil {
			return protocol.IngestResponse{}, errBadRequest(fmt.Sprintf("events[%d]: %v", i, err))
		}
	}
	now := sv.now().Unix()
	r, err := sv.repo.Ingest(ctx, c.ID, req.Heartbeat, req.Sessions, req.Events, now)
	if err != nil {
		return protocol.IngestResponse{}, err
	}
	if ip := clip(strings.TrimSpace(remoteIP), 64); ip != "" && ip != c.LastIP {
		_ = sv.repo.UpdateCollectorIP(ctx, c.ID, ip)
	}
	sv.bumpGen()
	return protocol.IngestResponse{
		OK:                   true,
		AcceptedSessions:     r.AcceptedSessions,
		IgnoredStaleSessions: r.IgnoredStaleSessions,
		AcceptedEvents:       r.AcceptedEvents,
		ServerTime:           now,
	}, nil
}

// ---------------------------------------------------------------- dashboard / blocks

func (sv *service) dashboard(ctx context.Context) (protocol.DashboardSummary, error) {
	st, _, err := sv.settings(ctx)
	if err != nil {
		return protocol.DashboardSummary{}, err
	}
	infos, u, err := sv.listCollectors(ctx)
	if err != nil {
		return protocol.DashboardSummary{}, err
	}
	d := protocol.DashboardSummary{
		TodayTokens:   u.total,
		TokensByAgent: u.byAgnt,
		Collectors:    infos,
	}
	for _, c := range infos {
		switch c.Status {
		case protocol.CollectorStatusOnline:
			d.OnlineCount++
		case protocol.CollectorStatusDelayed:
			d.DelayedCount++
		case protocol.CollectorStatusOffline:
			d.OfflineCount++
		case protocol.CollectorStatusError:
			d.ErrorCount++
		case protocol.CollectorStatusPaused:
			d.PausedCount++
		case protocol.CollectorStatusPending:
			d.PendingCount++
		}
	}
	now := sv.now()
	resp, err := sv.queryBlocks(ctx, blocks.Query{
		FromTS: now.Add(-24 * time.Hour).Unix(), ToTS: now.Unix() + 1,
		IdleGapMin: st.IdleGapMinutes, Timezone: st.Timezone,
	}, false)
	if err != nil {
		return protocol.DashboardSummary{}, err
	}
	for i := len(resp.Blocks) - 1; i >= 0 && len(d.RecentBlocks) < recentBlocksLimit; i-- {
		d.RecentBlocks = append(d.RecentBlocks, resp.Blocks[i])
	}
	d.Alerts = fleetAlerts(infos, st, resp.Blocks, sv.now().Unix())
	return d, nil
}

func fleetAlerts(infos []protocol.CollectorInfo, st protocol.ServerSettings, work []protocol.WorkBlock, now int64) []protocol.FleetAlert {
	var alerts []protocol.FleetAlert
	for _, c := range infos {
		if c.Status == protocol.CollectorStatusPending || c.Revoked {
			continue
		}
		raw := store.Collector{Approved: c.Approved, LastHeartbeatAt: c.LastHeartbeatAt, LastIngestAt: c.LastIngestAt, OutboxPending: c.OutboxPending}
		name := c.Name
		if name == "" {
			name = c.ID
		}
		if heartbeatOffline(raw, st, now) && c.Status != protocol.CollectorStatusPaused {
			alerts = append(alerts, protocol.FleetAlert{
				Kind: "offline", Severity: "warning", CollectorID: c.ID, CollectorName: name,
				Message: name + " 기기가 오프라인입니다",
			})
		}
		if outboxAlerts(raw, st, now) {
			alerts = append(alerts, protocol.FleetAlert{
				Kind: "outbox", Severity: "warning", CollectorID: c.ID, CollectorName: name,
				Message: fmt.Sprintf("%s outbox 미전송 %d건 (경고 임계 %d건)", name, c.OutboxPending, st.OutboxAlertThreshold),
			})
		}
	}
	if st.ErrorRateAlertPct > 0 {
		calls, errs := 0, 0
		for _, b := range work {
			calls += blocks.ToolCalls(b.Tools)
			errs += b.Errors
		}
		if calls > 0 {
			rate := float64(errs) / float64(calls) * 100
			if rate >= st.ErrorRateAlertPct {
				alerts = append(alerts, protocol.FleetAlert{
					Kind: "error_rate", Severity: "warning",
					Message: fmt.Sprintf("최근 24시간 도구 오류율 %.1f%% (임계 %.1f%%)", rate, st.ErrorRateAlertPct),
				})
			}
		}
	}
	if alerts == nil {
		alerts = []protocol.FleetAlert{}
	}
	return alerts
}

type blocksParams struct {
	From, To, IdleGap, Collector, Agent, Project, Q string
	SummaryOnly                                     bool
}

// parseTimeParam accepts epoch seconds, RFC3339 or YYYY-MM-DD (in loc).
// For dates, endOfDay selects the following midnight.
func parseTimeParam(v string, loc *time.Location, endOfDay bool) (int64, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, nil
	}
	if n, err := parseInt64(v); err == nil {
		return n, nil
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t.Unix(), nil
	}
	if t, err := time.ParseInLocation("2006-01-02", v, loc); err == nil {
		if endOfDay {
			t = t.AddDate(0, 0, 1)
		}
		return t.Unix(), nil
	}
	return 0, fmt.Errorf("invalid time %q (use epoch seconds, RFC3339 or YYYY-MM-DD)", v)
}

func parseInt64(v string) (int64, error) {
	var n int64
	if v == "" {
		return 0, errors.New("empty")
	}
	for _, r := range v {
		if r < '0' || r > '9' {
			return 0, errors.New("not a number")
		}
		n = n*10 + int64(r-'0')
		if n > 1<<50 {
			return 0, errors.New("too large")
		}
	}
	return n, nil
}

func (sv *service) idleGap(v string, st protocol.ServerSettings) (int, error) {
	if strings.TrimSpace(v) == "" {
		if st.IdleGapMinutes > 0 {
			return st.IdleGapMinutes, nil
		}
		return blocks.DefaultIdleGapMinutes, nil
	}
	n, err := parseInt64(strings.TrimSpace(v))
	if err != nil || n < 1 || n > 1440 {
		return 0, errBadRequest("idle_gap must be an integer between 1 and 1440 minutes")
	}
	return int(n), nil
}

// blocksQuery validates p and resolves it into an engine query.
func (sv *service) blocksQuery(ctx context.Context, p blocksParams) (blocks.Query, error) {
	st, loc, err := sv.settings(ctx)
	if err != nil {
		return blocks.Query{}, err
	}
	rawFrom, err := sv.expandFrom(ctx, p.From, loc)
	if err != nil {
		return blocks.Query{}, err
	}
	from, err := parseTimeParam(rawFrom, loc, false)
	if err != nil {
		return blocks.Query{}, errBadRequest("from: " + err.Error())
	}
	to, err := parseTimeParam(p.To, loc, true)
	if err != nil {
		return blocks.Query{}, errBadRequest("to: " + err.Error())
	}
	now := sv.now()
	if to == 0 {
		to = now.Unix() + 1
	}
	if from == 0 {
		from = to - 24*3600
	}
	if from >= to {
		return blocks.Query{}, errBadRequest("from must be before to")
	}
	gap, err := sv.idleGap(p.IdleGap, st)
	if err != nil {
		return blocks.Query{}, err
	}
	return blocks.Query{
		FromTS: from, ToTS: to, IdleGapMin: gap, Timezone: st.Timezone,
		CollectorID: strings.TrimSpace(p.Collector), Agent: strings.TrimSpace(p.Agent),
		Project: strings.TrimSpace(p.Project), Q: strings.TrimSpace(p.Q),
	}, nil
}

func blocksCacheKey(q blocks.Query) string {
	return fmt.Sprintf("%d|%d|%d|%q|%q|%q|%q|%q", q.FromTS, q.ToTS, q.IdleGapMin, q.Timezone,
		q.CollectorID, q.Agent, strings.ToLower(q.Project), strings.ToLower(q.Q))
}

// queryBlocks runs the engine and overlays persisted outcome overrides and
// anomaly triage. cache stores the decorated response; callers must not mutate it.
func (sv *service) queryBlocks(ctx context.Context, q blocks.Query, useCache bool) (protocol.BlocksResponse, error) {
	compute := func() (protocol.BlocksResponse, error) {
		resp, err := sv.engine.Compute(ctx, q)
		if err != nil {
			return protocol.BlocksResponse{}, err
		}
		if err := sv.applyBlockMeta(ctx, &resp); err != nil {
			return protocol.BlocksResponse{}, err
		}
		return resp, nil
	}
	if !useCache {
		return compute()
	}
	v, err := sv.cached("blocks|"+blocksCacheKey(q), sv.blockViewTTL(), func() (any, error) {
		return compute()
	})
	if err != nil {
		return protocol.BlocksResponse{}, err
	}
	return v.(protocol.BlocksResponse), nil
}

// computeBlocks runs the engine through the response cache. The returned
// value is shared with the cache and must not be mutated.
func (sv *service) computeBlocks(ctx context.Context, q blocks.Query) (protocol.BlocksResponse, error) {
	return sv.queryBlocks(ctx, q, true)
}

func (sv *service) applyBlockMeta(ctx context.Context, resp *protocol.BlocksResponse) error {
	ids := make([]string, len(resp.Blocks))
	for i, b := range resp.Blocks {
		ids[i] = b.BlockID
	}
	outcomes, err := sv.repo.GetBlockOutcomes(ctx, ids)
	if err != nil {
		return err
	}
	triage, err := sv.repo.GetAnomalyTriage(ctx, ids)
	if err != nil {
		return err
	}
	now := sv.now().Unix()
	gap := int64(resp.IdleGapMin) * 60
	if gap <= 0 {
		gap = int64(blocks.DefaultIdleGapMinutes) * 60
	}
	anomalies := make([]protocol.WorkBlock, 0)
	for i := range resp.Blocks {
		b := &resp.Blocks[i]
		b.FileCount = len(b.FilesTouched)
		b.TokensKnown = b.Tokens.Total() > 0
		explicit := ""
		if b.OutcomeSource == "explicit" {
			explicit = b.Outcome
		}
		if ov, ok := outcomes[b.BlockID]; ok && protocol.ValidOutcome(ov) {
			explicit = ov
		}
		b.Outcome, b.OutcomeSource = blocks.InferOutcome(explicit, b.Errors, blocks.ToolCalls(b.Tools), blocks.BlockOpen(b.EndTS, now, gap))
		for j := range b.Anomalies {
			st := triage[blocks.TriageKey(b.BlockID, b.Anomalies[j].Code)]
			if !protocol.ValidTriage(st) {
				st = protocol.TriageOpen
			}
			b.Anomalies[j].State = st
		}
		if len(b.Anomalies) > 0 {
			anomalies = append(anomalies, *b)
		}
	}
	resp.Anomalies = anomalies
	return nil
}

func (sv *service) blocks(ctx context.Context, p blocksParams) (protocol.BlocksResponse, error) {
	q, err := sv.blocksQuery(ctx, p)
	if err != nil {
		return protocol.BlocksResponse{}, err
	}
	_, loc, err := sv.settings(ctx)
	if err != nil {
		return protocol.BlocksResponse{}, err
	}
	if isLongRange(q, loc) {
		return sv.collectBlocksResponse(ctx, q, loc) // chunked, uncached
	}
	return sv.computeBlocks(ctx, q)
}

// blocksJSON returns the encoded /blocks response, cached as bytes so warm
// hits skip both the engine and JSON encoding.
func (sv *service) blocksJSON(ctx context.Context, p blocksParams) (*jsonBody, error) {
	q, err := sv.blocksQuery(ctx, p)
	if err != nil {
		return nil, err
	}
	key := fmt.Sprintf("blocks.json|%t|%s", p.SummaryOnly, blocksCacheKey(q))
	_, loc, err := sv.settings(ctx)
	if err != nil {
		return nil, err
	}
	// Long (e.g. all-history) ranges are computed in chunks and not cached:
	// each response holds most of the history.
	long := isLongRange(q, loc)
	build := func() (any, error) {
		var resp protocol.BlocksResponse
		var err error
		if long {
			resp, err = sv.collectBlocksResponse(ctx, q, loc)
		} else {
			resp, err = sv.queryBlocks(ctx, q, true)
		}
		if err != nil {
			return nil, err
		}
		if p.SummaryOnly {
			resp = summaryOnlyResponse(resp)
		}
		return newJSONBody(resp)
	}
	var v any
	if long {
		v, err = build()
	} else {
		v, err = sv.cached(key, sv.blockViewTTL(), build)
	}
	if err != nil {
		return nil, err
	}
	return v.(*jsonBody), nil
}

// summaryOnlyResponse returns a copy of resp without the heavy per-block
// fields that month/calendar grids do not render. resp (possibly shared with
// the cache) is not modified.
func summaryOnlyResponse(resp protocol.BlocksResponse) protocol.BlocksResponse {
	resp.Blocks = stripBlocks(resp.Blocks)
	if resp.Anomalies != nil {
		resp.Anomalies = stripBlocks(resp.Anomalies)
	}
	return resp
}

func stripBlocks(in []protocol.WorkBlock) []protocol.WorkBlock {
	out := make([]protocol.WorkBlock, len(in))
	for i, b := range in {
		b.Snippets = nil
		b.FilesTouched = nil
		b.RuleSummary = ""
		b.LLMNotes = ""
		b.ChildThreadIDs = nil
		b.Tools = nil
		out[i] = b
	}
	return out
}

func marshalJSON(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil // match json.Encoder output
}

// journalParams pins p to the local calendar day named by date (today when empty).
func (sv *service) journalParams(ctx context.Context, date string, p blocksParams) (blocksParams, error) {
	_, loc, err := sv.settings(ctx)
	if err != nil {
		return p, err
	}
	var day time.Time
	if strings.TrimSpace(date) == "" {
		n := sv.now().In(loc)
		day = time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, loc)
	} else {
		day, err = time.ParseInLocation("2006-01-02", strings.TrimSpace(date), loc)
		if err != nil {
			return p, errBadRequest("date must be YYYY-MM-DD")
		}
	}
	p.From = fmt.Sprint(day.Unix())
	p.To = fmt.Sprint(day.AddDate(0, 0, 1).Unix())
	return p, nil
}

func (sv *service) journal(ctx context.Context, date string, p blocksParams) (protocol.BlocksResponse, error) {
	p, err := sv.journalParams(ctx, date, p)
	if err != nil {
		return protocol.BlocksResponse{}, err
	}
	return sv.blocks(ctx, p)
}

func (sv *service) journalJSON(ctx context.Context, date string, p blocksParams) (*jsonBody, error) {
	p, err := sv.journalParams(ctx, date, p)
	if err != nil {
		return nil, err
	}
	return sv.blocksJSON(ctx, p)
}

// dashboardJSON caches the dashboard briefly: collector status is relative to
// the wall clock, so a short TTL keeps heartbeat states accurate.
func (sv *service) dashboardJSON(ctx context.Context) (*jsonBody, error) {
	v, err := sv.cached("dashboard", cacheTTLDash, func() (any, error) {
		d, err := sv.dashboard(ctx)
		if err != nil {
			return nil, err
		}
		return newJSONBody(d)
	})
	if err != nil {
		return nil, err
	}
	return v.(*jsonBody), nil
}

// metricsJSON caches /metrics responses. Ranges anchored to "now" (explicit
// range without an end) are not cacheable and bypass the cache.
func (sv *service) metricsJSON(ctx context.Context, p blocksParams, days, bucket string) (*jsonBody, error) {
	compute := func() (any, error) {
		m, err := sv.metrics(ctx, p, days, bucket)
		if err != nil {
			return nil, err
		}
		return newJSONBody(m)
	}
	explicit := strings.TrimSpace(p.From) != "" || strings.TrimSpace(p.To) != ""
	if explicit && strings.TrimSpace(p.To) == "" {
		v, err := compute()
		if err != nil {
			return nil, err
		}
		return v.(*jsonBody), nil
	}
	st, loc, err := sv.settings(ctx)
	if err != nil {
		return nil, err
	}
	today := sv.now().In(loc).Format("2006-01-02")
	key := fmt.Sprintf("metrics|%s|%q|%q|%q|%q|%q|%q|%q|%q", today, st.Timezone,
		strings.ToLower(strings.TrimSpace(p.From)), strings.TrimSpace(p.To), strings.TrimSpace(p.IdleGap),
		strings.TrimSpace(p.Collector), strings.TrimSpace(p.Agent), strings.ToLower(strings.TrimSpace(days)),
		strings.ToLower(strings.TrimSpace(bucket)))
	v, err := sv.cached(key, sv.blockViewTTL(), compute)
	if err != nil {
		return nil, err
	}
	return v.(*jsonBody), nil
}

// activityDays aggregates per-day activity for the trailing months calendar
// months (including the current one) in the configured timezone. months=0
// means all time: from the month of the earliest recorded event.
func (sv *service) activityDays(ctx context.Context, months int) (protocol.ActivityDaysResponse, error) {
	if months < 0 || months > maxRangeMonths {
		return protocol.ActivityDaysResponse{}, errBadRequest(`months must be a positive integer or "all"`)
	}
	st, loc, err := sv.settings(ctx)
	if err != nil {
		return protocol.ActivityDaysResponse{}, err
	}
	now := sv.now().In(loc)
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, loc)
	if months == 0 {
		first, err := sv.allTimeFrom(ctx, loc)
		if err != nil {
			return protocol.ActivityDaysResponse{}, err
		}
		f := time.Unix(first, 0).In(loc)
		months = (now.Year()-f.Year())*12 + int(now.Month()-f.Month()) + 1
		if months < 1 {
			months = 1
		}
	}
	start := monthStart.AddDate(0, 1-months, 0).Unix()
	end := monthStart.AddDate(0, 1, 0).Unix()
	key := fmt.Sprintf("activity|%d|%q|%d|%d", months, st.Timezone, start, end)
	v, err := sv.cached(key, cacheTTLRead, func() (any, error) {
		first, last, days, err := sv.repo.ActivityDays(ctx, start, end, loc)
		if err != nil {
			return nil, err
		}
		if days == nil {
			days = []protocol.ActivityDay{}
		}
		return protocol.ActivityDaysResponse{Timezone: st.Timezone, FirstTS: first, LastTS: last, Days: days}, nil
	})
	if err != nil {
		return protocol.ActivityDaysResponse{}, err
	}
	return v.(protocol.ActivityDaysResponse), nil
}

type resummarizeResult struct {
	OK         bool   `json:"ok"`
	Status     string `json:"status"`
	LLMSummary string `json:"llm_summary"`
	LLMNotes   string `json:"llm_notes"`
	Error      string `json:"error,omitempty"`
	// Block is the work block with the refreshed LLM fields applied, so the
	// UI can update its detail modal without refetching.
	Block *protocol.WorkBlock `json:"block,omitempty"`
}

func (sv *service) resummarize(ctx context.Context, blockID, idleGap string) (resummarizeResult, error) {
	if sv.sum == nil {
		return resummarizeResult{}, errLLMDisabled
	}
	st, _, err := sv.settings(ctx)
	if err != nil {
		return resummarizeResult{}, err
	}
	if !summarizer.IsEnabled(st.LLM) {
		return resummarizeResult{}, errLLMDisabled
	}
	gap, err := sv.idleGap(idleGap, st)
	if err != nil {
		return resummarizeResult{}, err
	}
	b, err := sv.engine.FindBlock(ctx, blockID, gap, st.Timezone, sv.now())
	if err != nil {
		return resummarizeResult{}, err
	}
	res, err := sv.sum.SummarizeBlock(ctx, b)
	// SummarizeBlock persists a status (ok or failed) even on error.
	sv.bumpGen()
	if errors.Is(err, summarizer.ErrDisabled) {
		return resummarizeResult{}, errLLMDisabled
	}
	if err != nil && res.Status == "" {
		return resummarizeResult{}, err
	}
	b.LLMStatus, b.LLMSummary, b.LLMNotes = res.Status, res.LLMSummary, res.LLMNotes
	out := resummarizeResult{OK: true, Status: res.Status, LLMSummary: res.LLMSummary, LLMNotes: res.LLMNotes, Block: &b}
	if err != nil {
		out.Error = "LLM summary failed; rule-based summary retained"
	}
	return out, nil
}

// ---------------------------------------------------------------- settings

func redactSettings(st protocol.ServerSettings) protocol.ServerSettings {
	st.LLM.HasAPIKey = st.LLM.APIKey != ""
	st.LLM.APIKey = ""
	return st
}

func validateSettings(st protocol.ServerSettings) error {
	if _, err := time.LoadLocation(st.Timezone); err != nil || strings.TrimSpace(st.Timezone) == "" {
		return errBadRequest("timezone must be a valid IANA zone (e.g. Asia/Seoul)")
	}
	if st.IdleGapMinutes < 1 || st.IdleGapMinutes > 1440 {
		return errBadRequest("idle_gap_minutes must be between 1 and 1440")
	}
	if st.DelayedThresholdSec < 1 || st.OfflineThresholdSec <= st.DelayedThresholdSec {
		return errBadRequest("thresholds must satisfy 0 < delayed_threshold_sec < offline_threshold_sec")
	}
	if st.OutboxAlertThreshold < 0 {
		return errBadRequest("outbox_alert_threshold must be >= 0")
	}
	if st.ErrorRateAlertPct < 0 || st.ErrorRateAlertPct > 100 {
		return errBadRequest("error_rate_alert_pct must be between 0 and 100")
	}
	switch st.LLM.Schedule {
	case "hourly", "daily", "manual":
	default:
		return errBadRequest("llm.schedule must be hourly, daily or manual")
	}
	if b := strings.TrimSpace(st.LLM.BaseURL); b != "" {
		u, err := url.Parse(b)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return errBadRequest("llm.base_url must be an http(s) URL")
		}
	}
	if len(st.LLM.CustomPrompt) > 4000 {
		return errBadRequest("llm.custom_prompt is too long (max 4000 bytes)")
	}
	return nil
}

func (sv *service) getSettings(ctx context.Context) (protocol.ServerSettings, error) {
	st, err := sv.repo.GetSettings(ctx)
	if err != nil {
		return st, err
	}
	return redactSettings(st), nil
}

func (sv *service) putSettings(ctx context.Context, in protocol.ServerSettings) (protocol.ServerSettings, error) {
	cur, err := sv.repo.GetSettings(ctx)
	if err != nil {
		return protocol.ServerSettings{}, err
	}
	in.Timezone = strings.TrimSpace(in.Timezone)
	in.LLM.BaseURL = strings.TrimSpace(in.LLM.BaseURL)
	in.LLM.Model = strings.TrimSpace(in.LLM.Model)
	in.LLM.Schedule = strings.ToLower(strings.TrimSpace(in.LLM.Schedule))
	if in.LLM.Schedule == "" {
		in.LLM.Schedule = cur.LLM.Schedule
	}
	if strings.TrimSpace(in.LLM.APIKey) == "" {
		in.LLM.APIKey = cur.LLM.APIKey
	}
	if err := validateSettings(in); err != nil {
		return protocol.ServerSettings{}, err
	}
	if err := sv.repo.SaveSettings(ctx, in); err != nil {
		return protocol.ServerSettings{}, err
	}
	sv.bumpGen()
	return redactSettings(in), nil
}
