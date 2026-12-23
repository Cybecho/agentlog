package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Cybecho/agentlog/internal/blocks"
	"github.com/Cybecho/agentlog/internal/store"
	"github.com/Cybecho/agentlog/internal/summarizer"
	"github.com/Cybecho/agentlog/pkg/protocol"
)

type env struct {
	t    *testing.T
	repo *store.SQLiteStore
	srv  *Server
	ts   *httptest.Server
	now  atomic.Int64
	jar  http.CookieJar
}

func newEnv(t *testing.T, cfg Config, web http.Handler) *env {
	t.Helper()
	ctx := context.Background()
	repo, err := store.OpenSQLite(ctx, filepath.Join(t.TempDir(), "srv.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repo.Close() })
	eng := blocks.NewEngine(repo)
	e := &env{t: t, repo: repo}
	e.now.Store(time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC).Unix())
	clock := func() time.Time { return time.Unix(e.now.Load(), 0) }
	sum := summarizer.New(repo, eng, summarizer.WithClock(clock))
	if cfg.Version == "" {
		cfg.Version = "test"
	}
	e.srv = New(cfg, repo, eng, sum, web)
	e.srv.now = clock
	e.ts = httptest.NewServer(e.srv.Handler())
	t.Cleanup(e.ts.Close)
	e.jar, _ = cookiejar.New(nil)
	return e
}

type resp struct {
	code int
	body []byte
	hdr  http.Header
}

func (r resp) decode(t *testing.T, v any) {
	t.Helper()
	if err := json.Unmarshal(r.body, v); err != nil {
		t.Fatalf("decode %s: %v", r.body, err)
	}
}

func (e *env) do(method, path string, body any, hdr map[string]string) resp {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		if s, ok := body.(string); ok {
			rd = strings.NewReader(s)
		} else {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		}
	}
	req, _ := http.NewRequest(method, e.ts.URL+path, rd)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	client := &http.Client{Jar: e.jar}
	res, err := client.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return resp{code: res.StatusCode, body: b, hdr: res.Header}
}

func (e *env) mustCode(r resp, code int) resp {
	e.t.Helper()
	if r.code != code {
		e.t.Fatalf("want %d, got %d: %s", code, r.code, r.body)
	}
	return r
}

func bearer(tok string) map[string]string { return map[string]string{"Authorization": "Bearer " + tok} }

func (e *env) pair(hostname string) protocol.PairRegisterResponse {
	e.t.Helper()
	var pc protocol.PairCodeResponse
	e.mustCode(e.do("POST", "/api/v1/pairing/codes", map[string]any{"auto_approve": false}, nil), 200).decode(e.t, &pc)
	if len(pc.Code) != 6 || pc.ExpiresAt != e.now.Load()+600 {
		e.t.Fatalf("pair code=%+v", pc)
	}
	var pr protocol.PairRegisterResponse
	e.mustCode(e.do("POST", "/api/v1/pairing/register", protocol.PairRegisterRequest{
		Code: pc.Code, Hostname: hostname, OS: "linux", Arch: "amd64", CollectorVersion: "0.1"}, nil), 200).decode(e.t, &pr)
	return pr
}

func TestHealthAndFallbacks(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthNone, Version: "v9"}, nil)
	var h map[string]any
	e.mustCode(e.do("GET", "/healthz", nil, nil), 200).decode(t, &h)
	if h["ok"] != true || h["db"] != "ok" || h["version"] != "v9" {
		t.Fatalf("health=%v", h)
	}
	r := e.mustCode(e.do("GET", "/", nil, nil), 404)
	if !strings.Contains(r.hdr.Get("Content-Type"), "application/json") {
		t.Fatalf("expected JSON 404, got %s", r.hdr.Get("Content-Type"))
	}
	e.mustCode(e.do("GET", "/api/v1/nope", nil, nil), 404)

	web := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("WEB")) })
	e2 := newEnv(t, Config{AuthMode: AuthNone}, web)
	if r := e2.mustCode(e2.do("GET", "/index.html", nil, nil), 200); string(r.body) != "WEB" {
		t.Fatalf("web body=%s", r.body)
	}
	e2.mustCode(e2.do("GET", "/api/v1/unknown", nil, nil), 404)
}

func TestPasswordAuth(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthPassword, AdminPassword: "s3cret"}, nil)
	var st map[string]any
	e.mustCode(e.do("GET", "/api/v1/auth/status", nil, nil), 200).decode(t, &st)
	if st["mode"] != "password" || st["authenticated"] != false {
		t.Fatalf("status=%v", st)
	}
	e.mustCode(e.do("GET", "/api/v1/dashboard", nil, nil), 401)
	e.mustCode(e.do("POST", "/api/v1/auth/login", map[string]string{"password": "wrong"}, nil), 401)
	r := e.mustCode(e.do("POST", "/api/v1/auth/login", map[string]string{"password": "s3cret"}, nil), 200)
	sc := r.hdr.Get("Set-Cookie")
	if !strings.Contains(sc, "HttpOnly") || !strings.Contains(sc, "SameSite=Lax") {
		t.Fatalf("cookie=%s", sc)
	}
	e.mustCode(e.do("GET", "/api/v1/dashboard", nil, nil), 200)
	e.mustCode(e.do("GET", "/api/v1/auth/status", nil, nil), 200).decode(t, &st)
	if st["authenticated"] != true || st["user"] != "admin" {
		t.Fatalf("status=%v", st)
	}
	// tampered cookie
	e2 := newEnv(t, Config{AuthMode: AuthPassword, AdminPassword: "s3cret"}, nil)
	forged := signSession(cookieKey("s3cret"), "admin", time.Unix(e2.now.Load()+3600, 0)) + "00"
	e2.mustCode(e2.do("GET", "/api/v1/dashboard", nil, map[string]string{"Cookie": sessionCookieName + "=" + forged}), 401)
	// expired cookie
	expired := signSession(cookieKey("s3cret"), "admin", time.Unix(e2.now.Load()-1, 0))
	e2.mustCode(e2.do("GET", "/api/v1/dashboard", nil, map[string]string{"Cookie": sessionCookieName + "=" + expired}), 401)

	e.mustCode(e.do("POST", "/api/v1/auth/logout", nil, nil), 200)
	e.mustCode(e.do("GET", "/api/v1/dashboard", nil, nil), 401)

	// rate limit
	for i := 0; i < 10; i++ {
		e.do("POST", "/api/v1/auth/login", map[string]string{"password": "x"}, nil)
	}
	e.mustCode(e.do("POST", "/api/v1/auth/login", map[string]string{"password": "s3cret"}, nil), 429)
}

func TestEmptyPasswordFailsClosed(t *testing.T) {
	e := newEnv(t, Config{AuthMode: "bogus"}, nil)
	e.mustCode(e.do("POST", "/api/v1/auth/login", map[string]string{"password": ""}, nil), 401)
	e.mustCode(e.do("GET", "/api/v1/collectors", nil, nil), 401)
}

func TestProxyHeaderAuth(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthProxyHeader}, nil)
	e.mustCode(e.do("GET", "/api/v1/collectors", nil, nil), 401)
	e.mustCode(e.do("GET", "/api/v1/collectors", nil, map[string]string{"Tailscale-User-Login": "me@example.com"}), 200)
	var st map[string]any
	e.mustCode(e.do("GET", "/api/v1/auth/status", nil, map[string]string{"Tailscale-User-Login": "me@example.com"}), 200).decode(t, &st)
	if st["user"] != "me@example.com" || st["authenticated"] != true {
		t.Fatalf("status=%v", st)
	}
	e.mustCode(e.do("POST", "/api/v1/auth/login", map[string]string{"password": "x"}, nil), 400)
}

func TestPairingIngestLifecycle(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthNone}, nil)
	pr := e.pair("laptop")
	if pr.Approved || pr.Status != "pending" || len(pr.Token) != 64 || pr.CollectorID == "" {
		t.Fatalf("register=%+v", pr)
	}
	// token stored only as hash
	c, err := e.repo.GetCollector(context.Background(), pr.CollectorID)
	if err != nil || c.TokenHash != store.HashToken(pr.Token) || c.TokenHash == pr.Token {
		t.Fatalf("collector=%+v err=%v", c, err)
	}
	// bad / reused codes
	e.mustCode(e.do("POST", "/api/v1/pairing/register", protocol.PairRegisterRequest{Code: "abc"}, nil), 400)

	now := e.now.Load()
	ingest := protocol.IngestRequest{
		Schema:    protocol.SchemaVersion,
		Heartbeat: &protocol.HeartbeatPayload{CollectorVersion: "0.2", OutboxPending: 1},
		Sessions: []protocol.SessionMeta{
			{CollectorID: "spoofed", Agent: "claude", ThreadID: "root", SourceSeq: 2, Project: "agentlog"},
			{Agent: "claude", ThreadID: "child", ParentRef: "root", SourceSeq: 1},
		},
		Events: []protocol.UsageEvent{
			{CollectorID: "spoofed", Agent: "claude", ThreadID: "root", SourceEventID: "e1", EventTS: now - 600, Tokens: protocol.TokenUsage{Input: 100, Output: 10}},
			{Agent: "claude", ThreadID: "child", SourceEventID: "e2", EventTS: now - 300, Tokens: protocol.TokenUsage{Input: 50}},
		},
	}
	e.mustCode(e.do("POST", "/api/v1/ingest", ingest, nil), 401)
	e.mustCode(e.do("POST", "/api/v1/ingest", ingest, bearer("nope")), 401)
	e.mustCode(e.do("POST", "/api/v1/ingest", ingest, bearer(pr.Token)), 403)

	var info protocol.CollectorInfo
	e.mustCode(e.do("POST", "/api/v1/collectors/"+pr.CollectorID+"/approve", protocol.PairApproveRequest{Name: "Laptop", Color: "zzz"}, nil), 400)
	e.mustCode(e.do("POST", "/api/v1/collectors/"+pr.CollectorID+"/approve", protocol.PairApproveRequest{Name: "Laptop", Color: "#ff0000"}, nil), 200).decode(t, &info)
	if !info.Approved || info.Name != "Laptop" || info.Color != "#ff0000" {
		t.Fatalf("approve=%+v", info)
	}
	e.mustCode(e.do("POST", "/api/v1/collectors/missing/approve", nil, nil), 404)

	var ir protocol.IngestResponse
	e.mustCode(e.do("POST", "/api/v1/ingest", ingest, bearer(pr.Token)), 200).decode(t, &ir)
	if !ir.OK || ir.AcceptedSessions != 2 || ir.AcceptedEvents != 2 || ir.ServerTime != now {
		t.Fatalf("ingest=%+v", ir)
	}
	// replay with stale session + same events → idempotent
	ingest.Sessions[0].SourceSeq = 1
	e.mustCode(e.do("POST", "/api/v1/ingest", ingest, bearer(pr.Token)), 200).decode(t, &ir)
	if ir.IgnoredStaleSessions != 1 || ir.AcceptedSessions != 1 {
		t.Fatalf("replay=%+v", ir)
	}
	evs, _ := e.repo.ListEvents(context.Background(), store.EventFilter{})
	if len(evs) != 2 || evs[0].CollectorID != pr.CollectorID {
		t.Fatalf("events=%+v", evs)
	}
	if _, err := e.repo.GetCollector(context.Background(), "spoofed"); err == nil {
		t.Fatal("spoofed collector must not exist")
	}
	// validation + schema errors
	e.mustCode(e.do("POST", "/api/v1/ingest", protocol.IngestRequest{Schema: "agentlog.v1"}, bearer(pr.Token)), 400)
	e.mustCode(e.do("POST", "/api/v1/ingest", protocol.IngestRequest{Events: []protocol.UsageEvent{{Agent: "x"}}}, bearer(pr.Token)), 400)
	e.mustCode(e.do("POST", "/api/v1/ingest", "{not json", bearer(pr.Token)), 400)

	// collector detail + list
	e.mustCode(e.do("GET", "/api/v1/collectors/"+pr.CollectorID, nil, nil), 200).decode(t, &info)
	if info.Status != "online" || info.TodayTokens.Input != 150 || strings.Join(info.ActiveAgents, ",") != "claude" || info.CollectorVersion != "0.2" {
		t.Fatalf("info=%+v", info)
	}
	var list struct {
		Collectors []protocol.CollectorInfo `json:"collectors"`
	}
	e.mustCode(e.do("GET", "/api/v1/collectors", nil, nil), 200).decode(t, &list)
	if len(list.Collectors) != 1 {
		t.Fatalf("list=%+v", list)
	}

	// blocks: child rolled into root
	var br protocol.BlocksResponse
	e.mustCode(e.do("GET", "/api/v1/blocks", nil, nil), 200).decode(t, &br)
	if len(br.Blocks) != 1 || br.Blocks[0].RootThreadID != "root" || br.Blocks[0].CollectorName != "Laptop" ||
		strings.Join(br.Blocks[0].ChildThreadIDs, ",") != "child" || br.TotalTokens.Input != 150 {
		t.Fatalf("blocks=%+v", br)
	}
	e.mustCode(e.do("GET", "/api/v1/blocks?idle_gap=0", nil, nil), 400)
	e.mustCode(e.do("GET", "/api/v1/blocks?from=garbage", nil, nil), 400)
	e.mustCode(e.do("GET", "/api/v1/blocks?from=2026-12-10&to=2026-12-10&project=AGENTLOG", nil, nil), 200).decode(t, &br)
	if len(br.Blocks) != 1 {
		t.Fatalf("date range blocks=%+v", br)
	}
	e.mustCode(e.do("GET", "/api/v1/blocks?idle_gap=4", nil, nil), 200).decode(t, &br)
	if len(br.Blocks) != 2 || br.IdleGapMin != 4 {
		t.Fatalf("idle gap split=%+v", br)
	}
	e.mustCode(e.do("GET", "/api/v1/journal?date=2026-12-10", nil, nil), 200).decode(t, &br)
	if len(br.Blocks) != 1 || br.Timezone != "Asia/Seoul" {
		t.Fatalf("journal=%+v", br)
	}
	e.mustCode(e.do("GET", "/api/v1/journal?date=2026-12-09", nil, nil), 200).decode(t, &br)
	if len(br.Blocks) != 0 {
		t.Fatalf("journal other day=%+v", br)
	}
	e.mustCode(e.do("GET", "/api/v1/journal?date=bad", nil, nil), 400)

	// rotate: old token rejected, new accepted
	var rot protocol.CollectorRotateResponse
	e.mustCode(e.do("POST", "/api/v1/collectors/"+pr.CollectorID+"/rotate", nil, nil), 200).decode(t, &rot)
	if rot.Token == pr.Token || len(rot.Token) != 64 {
		t.Fatalf("rotate=%+v", rot)
	}
	e.mustCode(e.do("POST", "/api/v1/ingest", protocol.IngestRequest{}, bearer(pr.Token)), 401)
	e.mustCode(e.do("POST", "/api/v1/ingest", protocol.IngestRequest{}, bearer(rot.Token)), 200)

	// revoke → 401
	e.mustCode(e.do("POST", "/api/v1/collectors/"+pr.CollectorID+"/revoke", nil, nil), 200)
	e.mustCode(e.do("POST", "/api/v1/ingest", protocol.IngestRequest{}, bearer(rot.Token)), 401)

	// delete
	e.mustCode(e.do("DELETE", "/api/v1/collectors/"+pr.CollectorID, nil, nil), 200)
	e.mustCode(e.do("GET", "/api/v1/collectors/"+pr.CollectorID, nil, nil), 404)
	e.mustCode(e.do("DELETE", "/api/v1/collectors/"+pr.CollectorID, nil, nil), 404)
}

func TestPairCodeExpiryAndReuse(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthNone, AutoApprovePairing: true}, nil)
	var pc protocol.PairCodeResponse
	e.mustCode(e.do("POST", "/api/v1/pairing/codes", nil, nil), 200).decode(t, &pc)
	var pr protocol.PairRegisterResponse
	e.mustCode(e.do("POST", "/api/v1/pairing/register", protocol.PairRegisterRequest{Code: pc.Code, Hostname: "h"}, nil), 200).decode(t, &pr)
	if !pr.Approved || pr.Status != "online" {
		t.Fatalf("auto approve=%+v", pr)
	}
	e.mustCode(e.do("POST", "/api/v1/pairing/register", protocol.PairRegisterRequest{Code: pc.Code}, nil), 409)
	e.mustCode(e.do("POST", "/api/v1/ingest", protocol.IngestRequest{}, bearer(pr.Token)), 200)

	e.mustCode(e.do("POST", "/api/v1/pairing/codes", nil, nil), 200).decode(t, &pc)
	e.now.Add(601)
	e.mustCode(e.do("POST", "/api/v1/pairing/register", protocol.PairRegisterRequest{Code: pc.Code}, nil), 410)
}

func TestDashboardStatuses(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthNone, AutoApprovePairing: true}, nil)
	online := e.pair("a")
	delayed := e.pair("b")
	offline := e.pair("c")
	errored := e.pair("d")
	paused := e.pair("e")
	e.srv.cfg.AutoApprovePairing = false
	e.srv.svc.autoApprove = false
	e.pair("f") // pending

	base := e.now.Load()
	hb := func(tok string, at int64, p protocol.HeartbeatPayload) {
		e.now.Store(at)
		e.mustCode(e.do("POST", "/api/v1/ingest", protocol.IngestRequest{Heartbeat: &p,
			Events: []protocol.UsageEvent{{Agent: "codex", ThreadID: "t", SourceEventID: tok[:8], EventTS: at, Tokens: protocol.TokenUsage{Input: 1000}}}}, bearer(tok)), 200)
	}
	hb(offline.Token, base-3600, protocol.HeartbeatPayload{})
	hb(delayed.Token, base-300, protocol.HeartbeatPayload{})
	hb(online.Token, base-10, protocol.HeartbeatPayload{})
	hb(errored.Token, base-10, protocol.HeartbeatPayload{LastError: "parse failed"})
	hb(paused.Token, base-10, protocol.HeartbeatPayload{Paused: true})
	e.now.Store(base)

	var d protocol.DashboardSummary
	e.mustCode(e.do("GET", "/api/v1/dashboard", nil, nil), 200).decode(t, &d)
	if d.OnlineCount != 1 || d.DelayedCount != 1 || d.OfflineCount != 1 || d.ErrorCount != 1 || d.PausedCount != 1 || d.PendingCount != 1 {
		t.Fatalf("counts=%+v", d)
	}
	if len(d.Collectors) != 6 || d.TodayTokens.Input != 5000 || d.TokensByAgent["codex"].Input != 5000 {
		t.Fatalf("dashboard tokens=%+v by=%+v", d.TodayTokens, d.TokensByAgent)
	}
	if len(d.RecentBlocks) != 5 || d.RecentBlocks[0].StartTS < d.RecentBlocks[4].StartTS {
		t.Fatalf("recent blocks=%d", len(d.RecentBlocks))
	}
}

func TestCollectorStatusRules(t *testing.T) {
	st := protocol.DefaultServerSettings()
	now := int64(10_000)
	cases := []struct {
		c    store.Collector
		want string
	}{
		{store.Collector{}, "pending"},
		{store.Collector{Approved: true, Paused: true, LastError: "x"}, "paused"},
		{store.Collector{Approved: true, LastHeartbeatAt: now, OutboxPending: 100}, "error"},
		{store.Collector{Approved: true, LastHeartbeatAt: now - 120}, "online"},
		{store.Collector{Approved: true, LastIngestAt: now - 600}, "delayed"},
		{store.Collector{Approved: true, LastHeartbeatAt: now - 601}, "offline"},
		{store.Collector{Approved: true}, "offline"},
	}
	for i, tc := range cases {
		if got := collectorStatus(tc.c, st, now); got != tc.want {
			t.Errorf("case %d: got %s want %s", i, got, tc.want)
		}
	}
}

func TestSettingsRedactionAndKeyRetention(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthNone}, nil)
	var st protocol.ServerSettings
	e.mustCode(e.do("GET", "/api/v1/settings", nil, nil), 200).decode(t, &st)
	if st.IdleGapMinutes != 15 || st.LLM.HasAPIKey {
		t.Fatalf("defaults=%+v", st)
	}
	st.LLM = protocol.LLMConfig{Enabled: true, BaseURL: "http://127.0.0.1:1/v1", Model: "m", APIKey: "sk-secret", Schedule: "daily"}
	r := e.mustCode(e.do("PUT", "/api/v1/settings", st, nil), 200)
	if strings.Contains(string(r.body), "sk-secret") {
		t.Fatal("api key leaked in PUT response")
	}
	// PUT with empty key keeps the stored key; partial body merges
	st = protocol.ServerSettings{}
	e.mustCode(e.do("PUT", "/api/v1/settings", `{"idle_gap_minutes":20,"llm":{"enabled":true,"base_url":"http://127.0.0.1:1/v1","model":"m2","schedule":"hourly","api_key":""}}`, nil), 200).decode(t, &st)
	if st.IdleGapMinutes != 20 || st.LLM.APIKey != "" || !st.LLM.HasAPIKey || st.Timezone != "Asia/Seoul" {
		t.Fatalf("put=%+v", st)
	}
	r = e.mustCode(e.do("GET", "/api/v1/settings", nil, nil), 200)
	if strings.Contains(string(r.body), "sk-secret") {
		t.Fatal("api key leaked in GET")
	}
	stored, _ := e.repo.GetSettings(context.Background())
	if stored.LLM.APIKey != "sk-secret" || stored.LLM.Model != "m2" {
		t.Fatalf("stored=%+v", stored.LLM)
	}
	e.mustCode(e.do("PUT", "/api/v1/settings", `{"timezone":"Mars/Base"}`, nil), 400)
	e.mustCode(e.do("PUT", "/api/v1/settings", `{"idle_gap_minutes":0}`, nil), 400)
	e.mustCode(e.do("PUT", "/api/v1/settings", `{"llm":{"base_url":"ftp://x","schedule":"hourly"}}`, nil), 400)
	e.mustCode(e.do("PUT", "/api/v1/settings", `{"delayed_threshold_sec":700,"offline_threshold_sec":600}`, nil), 400)
}

func TestResummarize(t *testing.T) {
	var calls atomic.Int32
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"{\"summary\":\"파서 개선 작업.\",\"notes\":\"오류 없음\"}"}}]}`))
	}))
	defer llm.Close()
	e := newEnv(t, Config{AuthMode: AuthNone, AutoApprovePairing: true}, nil)
	pr := e.pair("h")
	now := e.now.Load()
	e.mustCode(e.do("POST", "/api/v1/ingest", protocol.IngestRequest{Events: []protocol.UsageEvent{
		{Agent: "claude", ThreadID: "t", SourceEventID: "1", EventTS: now - 100}}}, bearer(pr.Token)), 200)
	var br protocol.BlocksResponse
	e.mustCode(e.do("GET", "/api/v1/blocks", nil, nil), 200).decode(t, &br)
	id := br.Blocks[0].BlockID

	// disabled → 409, no calls
	e.mustCode(e.do("POST", "/api/v1/blocks/"+id+"/resummarize", nil, nil), 409)

	st := protocol.DefaultServerSettings()
	st.LLM = protocol.LLMConfig{Enabled: true, BaseURL: llm.URL, Model: "m", Schedule: "manual"}
	e.mustCode(e.do("PUT", "/api/v1/settings", st, nil), 200)
	e.mustCode(e.do("POST", "/api/v1/blocks/blk_missing/resummarize", nil, nil), 404)

	var res map[string]any
	r := e.mustCode(e.do("POST", "/api/v1/blocks/"+id+"/resummarize", nil, nil), 200)
	r.decode(t, &res)
	if res["ok"] != true || res["status"] != "done" || res["llm_summary"] != "파서 개선 작업." || res["llm_notes"] != "오류 없음" {
		t.Fatalf("res=%v", res)
	}
	var withBlock struct {
		Block *protocol.WorkBlock `json:"block"`
	}
	r.decode(t, &withBlock)
	if withBlock.Block == nil || withBlock.Block.BlockID != id || withBlock.Block.LLMStatus != "done" ||
		withBlock.Block.LLMSummary != "파서 개선 작업." || withBlock.Block.LLMNotes != "오류 없음" || withBlock.Block.RuleSummary == "" {
		t.Fatalf("block=%+v", withBlock.Block)
	}
	e.mustCode(e.do("GET", "/api/v1/blocks", nil, nil), 200).decode(t, &br)
	if br.Blocks[0].LLMStatus != "done" || br.Blocks[0].LLMSummary != "파서 개선 작업." || br.Blocks[0].RuleSummary == "" {
		t.Fatalf("block=%+v", br.Blocks[0])
	}
	if calls.Load() != 1 {
		t.Fatalf("calls=%d", calls.Load())
	}

	// upstream failure → failed status, rule summary kept
	llm.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "x", 500) })
	withBlock.Block = nil
	r = e.mustCode(e.do("POST", "/api/v1/blocks/"+id+"/resummarize", nil, nil), 200)
	r.decode(t, &res)
	r.decode(t, &withBlock)
	if res["status"] != "failed" || withBlock.Block == nil || withBlock.Block.LLMStatus != "failed" || withBlock.Block.LLMSummary != "" {
		t.Fatalf("res=%v block=%+v", res, withBlock.Block)
	}
	e.mustCode(e.do("GET", "/api/v1/blocks", nil, nil), 200).decode(t, &br)
	if br.Blocks[0].LLMStatus != "failed" || br.Blocks[0].RuleSummary == "" {
		t.Fatalf("block=%+v", br.Blocks[0])
	}
}

func TestAdminEndpointsRequireAuth(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthPassword, AdminPassword: "pw"}, nil)
	for _, ep := range []struct{ m, p string }{
		{"POST", "/api/v1/pairing/codes"}, {"POST", "/api/v1/collectors/x/approve"}, {"POST", "/api/v1/collectors/x/revoke"},
		{"POST", "/api/v1/collectors/x/rotate"}, {"DELETE", "/api/v1/collectors/x"}, {"GET", "/api/v1/dashboard"},
		{"GET", "/api/v1/collectors"}, {"GET", "/api/v1/collectors/x"}, {"GET", "/api/v1/blocks"}, {"GET", "/api/v1/journal"},
		{"POST", "/api/v1/blocks/x/resummarize"}, {"GET", "/api/v1/settings"}, {"PUT", "/api/v1/settings"},
		{"POST", "/api/v1/auth/password"},
	} {
		if r := e.do(ep.m, ep.p, nil, nil); r.code != 401 {
			t.Errorf("%s %s: got %d", ep.m, ep.p, r.code)
		}
	}
}

func TestRunGracefulShutdown(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthNone, ListenAddr: "127.0.0.1:0"}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.srv.Run(ctx) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
}

func (e *env) newJar() http.CookieJar {
	j, _ := cookiejar.New(nil)
	return j
}

func authStatus(t *testing.T, e *env) map[string]any {
	t.Helper()
	var st map[string]any
	e.mustCode(e.do("GET", "/api/v1/auth/status", nil, nil), 200).decode(t, &st)
	return st
}

func TestChangePassword(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthPassword, AdminPassword: "old-password"}, nil)
	if st := authStatus(t, e); st["password_source"] != "env" {
		t.Fatalf("status=%v", st)
	}
	// session A (will change the password) and session B (another browser)
	jarA := e.jar
	e.mustCode(e.do("POST", "/api/v1/auth/login", map[string]string{"password": "old-password"}, nil), 200)
	jarB := e.newJar()
	e.jar = jarB
	e.mustCode(e.do("POST", "/api/v1/auth/login", map[string]string{"password": "old-password"}, nil), 200)
	e.mustCode(e.do("GET", "/api/v1/dashboard", nil, nil), 200)

	e.jar = jarA
	r := e.mustCode(e.do("POST", "/api/v1/auth/password", map[string]string{"current_password": "nope", "new_password": "new-password-1"}, nil), 401)
	if !strings.Contains(string(r.body), "current password is incorrect") {
		t.Fatalf("body=%s", r.body)
	}
	r = e.mustCode(e.do("POST", "/api/v1/auth/password", map[string]string{"current_password": "old-password", "new_password": "short"}, nil), 400)
	if !strings.Contains(string(r.body), "new password must be 8-128 characters") {
		t.Fatalf("body=%s", r.body)
	}
	e.mustCode(e.do("POST", "/api/v1/auth/password", map[string]string{"current_password": "old-password", "new_password": strings.Repeat("x", 129)}, nil), 400)
	if st := authStatus(t, e); st["password_source"] != "env" {
		t.Fatal("failed attempts must not change the source")
	}

	r = e.mustCode(e.do("POST", "/api/v1/auth/password", map[string]string{"current_password": "old-password", "new_password": "new-password-1"}, nil), 200)
	var out struct {
		OK        bool  `json:"ok"`
		UpdatedAt int64 `json:"updated_at"`
	}
	r.decode(t, &out)
	if !out.OK || out.UpdatedAt != e.now.Load() {
		t.Fatalf("out=%+v", out)
	}
	if sc := r.hdr.Get("Set-Cookie"); !strings.Contains(sc, sessionCookieName+"=") || !strings.Contains(sc, "HttpOnly") {
		t.Fatalf("no re-issued cookie: %q", sc)
	}
	a, err := e.repo.GetAdminAuth(context.Background())
	if err != nil || !store.VerifyPassword("new-password-1", a.PasswordHash) || len(a.CookieSecret) != 64 {
		t.Fatalf("stored=%+v err=%v", a, err)
	}

	// A stays logged in, B is invalidated
	e.mustCode(e.do("GET", "/api/v1/dashboard", nil, nil), 200)
	if st := authStatus(t, e); st["authenticated"] != true || st["password_source"] != "db" {
		t.Fatalf("status=%v", st)
	}
	e.jar = jarB
	e.mustCode(e.do("GET", "/api/v1/dashboard", nil, nil), 401)
	// old password rejected, new one accepted
	e.mustCode(e.do("POST", "/api/v1/auth/login", map[string]string{"password": "old-password"}, nil), 401)
	e.mustCode(e.do("POST", "/api/v1/auth/login", map[string]string{"password": "new-password-1"}, nil), 200)
	e.mustCode(e.do("GET", "/api/v1/dashboard", nil, nil), 200)

	// survives restart: a new Server on the same DB with the same env password
	srv2 := New(Config{AuthMode: AuthPassword, AdminPassword: "old-password"}, e.repo, nil, nil, nil)
	ts2 := httptest.NewServer(srv2.Handler())
	defer ts2.Close()
	login := func(pw string) int {
		b, _ := json.Marshal(map[string]string{"password": pw})
		res, err := http.Post(ts2.URL+"/api/v1/auth/login", "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if login("old-password") != 401 || login("new-password-1") != 200 {
		t.Fatal("DB password must take precedence after restart")
	}

	// reset (as --reset-password does) falls back to the env password
	if err := e.repo.DeleteAdminAuth(context.Background()); err != nil {
		t.Fatal(err)
	}
	if login("new-password-1") != 401 || login("old-password") != 200 {
		t.Fatal("env password must apply after reset")
	}
	e.jar = jarA
	e.mustCode(e.do("GET", "/api/v1/dashboard", nil, nil), 401) // DB-secret cookie no longer valid
	if st := authStatus(t, e); st["password_source"] != "env" {
		t.Fatalf("status=%v", st)
	}
}

func TestChangePasswordWithoutEnvAndModes(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthPassword}, nil)
	if st := authStatus(t, e); st["password_source"] != "none" {
		t.Fatalf("status=%v", st)
	}
	e.mustCode(e.do("POST", "/api/v1/auth/password", map[string]string{"current_password": "", "new_password": "new-password-1"}, nil), 401)

	n := newEnv(t, Config{AuthMode: AuthNone}, nil)
	r := n.mustCode(n.do("POST", "/api/v1/auth/password", map[string]string{"current_password": "x", "new_password": "new-password-1"}, nil), 400)
	if !strings.Contains(string(r.body), "password authentication mode is not enabled") {
		t.Fatalf("body=%s", r.body)
	}
	p := newEnv(t, Config{AuthMode: AuthProxyHeader}, nil)
	p.mustCode(p.do("POST", "/api/v1/auth/password", map[string]string{}, nil), 401)
	p.mustCode(p.do("POST", "/api/v1/auth/password", map[string]string{}, map[string]string{"Tailscale-User-Login": "u"}), 400)
}

func TestChangePasswordRateLimited(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthPassword, AdminPassword: "old-password"}, nil)
	e.mustCode(e.do("POST", "/api/v1/auth/login", map[string]string{"password": "old-password"}, nil), 200)
	for i := 0; i < 10; i++ {
		e.mustCode(e.do("POST", "/api/v1/auth/password", map[string]string{"current_password": "bad", "new_password": "new-password-1"}, nil), 401)
	}
	e.mustCode(e.do("POST", "/api/v1/auth/password", map[string]string{"current_password": "old-password", "new_password": "new-password-1"}, nil), 429)
}

func TestPreapprovedCodesAndInstallScripts(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthNone}, nil)
	var pc protocol.PairCodeResponse
	e.mustCode(e.do("POST", "/api/v1/pairing/codes", map[string]any{"name": "Desk", "color": "#abcdef"}, nil), 200).decode(t, &pc)
	if !pc.AutoApprove || pc.Name != "Desk" || pc.Color != "#abcdef" {
		t.Fatalf("code=%+v", pc)
	}
	var reg protocol.PairRegisterResponse
	e.mustCode(e.do("POST", "/api/v1/pairing/register", protocol.PairRegisterRequest{Code: pc.Code, Hostname: "host"}, nil), 200).decode(t, &reg)
	c, err := e.repo.GetCollector(context.Background(), reg.CollectorID)
	if err != nil || !reg.Approved || reg.Status != "online" || c.Name != "Desk" || c.Color != "#abcdef" {
		t.Fatalf("reg=%+v collector=%+v err=%v", reg, c, err)
	}
	e.mustCode(e.do("POST", "/api/v1/pairing/register", protocol.PairRegisterRequest{Code: pc.Code}, nil), 409)
	for _, path := range []string{"/install.sh", "/install.ps1"} {
		r := e.mustCode(e.do("GET", path, nil, map[string]string{"X-Forwarded-Proto": "https", "X-Forwarded-Host": "agent.example:8443"}), 200)
		if !strings.Contains(string(r.body), "https://agent.example:8443") || strings.Contains(string(r.body), "__AGENTLOG_DEFAULT_SERVER__") {
			t.Fatalf("script=%s", r.body)
		}
		e.mustCode(e.do("GET", path, nil, map[string]string{"X-Forwarded-Host": "evil.example;touch"}), 400)
	}
}

func TestActivityDaysTimezoneAndBounds(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthNone}, nil)
	pr := e.pair("box")
	now := e.now.Load()
	events := []protocol.UsageEvent{
		{Agent: "z", ThreadID: "t", SourceEventID: "1", EventTS: now - 3600, Tokens: protocol.TokenUsage{Input: 3, CacheRead: 4}},
		{Agent: "a", ThreadID: "t", SourceEventID: "2", EventTS: now - 3600, Tokens: protocol.TokenUsage{Output: 2}},
		{Agent: "old", ThreadID: "t", SourceEventID: "3", EventTS: now - 400*86400},
	}
	if _, err := e.repo.UpsertEvents(context.Background(), pr.CollectorID, events); err != nil {
		t.Fatal(err)
	}
	var got protocol.ActivityDaysResponse
	e.mustCode(e.do("GET", "/api/v1/activity-days?months=1", nil, nil), 200).decode(t, &got)
	if got.FirstTS != events[2].EventTS || got.LastTS != events[0].EventTS || len(got.Days) != 1 || got.Days[0].Date != "2026-12-10" || got.Days[0].Events != 2 || got.Days[0].NonCacheTokens != 5 || got.Days[0].TotalTokens != 9 || strings.Join(got.Days[0].Agents, ",") != "a,z" {
		t.Fatalf("activity=%+v", got)
	}
	// No upper bound; months=all spans from the earliest event's month.
	e.mustCode(e.do("GET", "/api/v1/activity-days?months=25", nil, nil), 200).decode(t, &got)
	if len(got.Days) != 2 {
		t.Fatalf("months=25 days=%+v", got.Days)
	}
	got = protocol.ActivityDaysResponse{}
	e.mustCode(e.do("GET", "/api/v1/activity-days?months=all", nil, nil), 200).decode(t, &got)
	if len(got.Days) != 2 || got.Days[0].Date != time.Unix(events[2].EventTS, 0).In(kstLoc(t)).Format("2006-01-02") {
		t.Fatalf("months=all days=%+v", got.Days)
	}
	for _, bad := range []string{"0", "-1", "abc", "1201"} {
		e.mustCode(e.do("GET", "/api/v1/activity-days?months="+bad, nil, nil), 400)
	}
	p := newEnv(t, Config{AuthMode: AuthProxyHeader}, nil)
	p.mustCode(p.do("GET", "/api/v1/activity-days", nil, nil), 401)
}

func TestCollectorUpdateAndIPTracking(t *testing.T) {
	e := newEnv(t, Config{AuthMode: AuthNone}, nil)
	var pc protocol.PairCodeResponse
	e.mustCode(e.do("POST", "/api/v1/pairing/codes", map[string]any{"auto_approve": true}, nil), 200).decode(t, &pc)

	var reg protocol.PairRegisterResponse
	e.mustCode(e.do("POST", "/api/v1/pairing/register", protocol.PairRegisterRequest{
		Code: pc.Code, Hostname: "localhost.localdomain", OS: "linux", Arch: "amd64", CollectorVersion: "0.3.0",
	}, map[string]string{"X-Forwarded-For": "203.0.113.42"}), 200).decode(t, &reg)

	var info protocol.CollectorInfo
	e.mustCode(e.do("GET", "/api/v1/collectors/"+reg.CollectorID, nil, nil), 200).decode(t, &info)
	if info.LastIP != "203.0.113.42" || info.Name != "localhost.localdomain" {
		t.Fatalf("initial collector=%+v", info)
	}

	// Rename & recolor via PATCH
	e.mustCode(e.do("PATCH", "/api/v1/collectors/"+reg.CollectorID, map[string]string{}, nil), 400)
	e.mustCode(e.do("PATCH", "/api/v1/collectors/"+reg.CollectorID, map[string]string{"name": "rocky10", "color": "not-hex"}, nil), 400)
	e.mustCode(e.do("PATCH", "/api/v1/collectors/nonexistent", map[string]string{"name": "rocky10"}, nil), 404)
	e.mustCode(e.do("PATCH", "/api/v1/collectors/"+reg.CollectorID, map[string]string{"name": "rocky10-research", "color": "#10b981"}, nil), 200).decode(t, &info)
	if info.Name != "rocky10-research" || info.Color != "#10b981" || info.LastIP != "203.0.113.42" {
		t.Fatalf("patched collector=%+v", info)
	}

	// Ingest from new IP updates last_ip and propagates to blocks & metrics.
	now := e.now.Load()
	hdr := bearer(reg.Token)
	hdr["X-Real-IP"] = "198.51.100.77"
	e.mustCode(e.do("POST", "/api/v1/ingest", protocol.IngestRequest{
		Schema: protocol.SchemaVersion,
		Events: []protocol.UsageEvent{{
			Agent: "claude", ThreadID: "t1", SourceEventID: "e1", EventTS: now - 300,
			Tokens: protocol.TokenUsage{Input: 100, Output: 50},
		}},
	}, hdr), 200)

	var br protocol.BlocksResponse
	e.mustCode(e.do("GET", "/api/v1/blocks?q=198.51.100.77", nil, nil), 200).decode(t, &br)
	if len(br.Blocks) != 1 || br.Blocks[0].CollectorName != "rocky10-research" || br.Blocks[0].CollectorColor != "#10b981" || br.Blocks[0].CollectorIP != "198.51.100.77" {
		t.Fatalf("blocks=%+v", br.Blocks)
	}

	var mr protocol.MetricsResponse
	e.mustCode(e.do("GET", "/api/v1/metrics?days=7", nil, nil), 200).decode(t, &mr)
	if len(mr.InfraHourly) != 1 || mr.InfraHourly[0].CollectorName != "rocky10-research" || mr.InfraHourly[0].CollectorIP != "198.51.100.77" {
		t.Fatalf("infra_hourly=%+v", mr.InfraHourly)
	}
}
