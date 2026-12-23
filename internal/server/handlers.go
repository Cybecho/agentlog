package server

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/Cybecho/agentlog/scripts"

	"github.com/Cybecho/agentlog/pkg/protocol"
)

const (
	smallBody  = 64 << 10
	ingestBody = 32 << 20
)

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if err := s.repo.Ping(r.Context()); err != nil {
		s.log.Error("health: db ping failed", "err", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "db": "error", "version": s.cfg.Version})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "db": "ok", "version": s.cfg.Version})
}

func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	id := s.identify(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"mode":            s.cfg.AuthMode,
		"authenticated":   id.Authenticated,
		"user":            id.User,
		"password_source": s.passwordSource(r.Context()),
	})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if s.cfg.AuthMode != AuthPassword {
		s.writeError(w, r, errBadRequest("login is only available in password auth mode"))
		return
	}
	if !s.loginLimiter.allow(clientIP(r)) {
		s.log.Warn("auth.login_rate_limited", "remote_ip", clientIP(r))
		s.writeError(w, r, errRateLimited)
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	if err := decodeJSON(w, r, &body, smallBody, false); err != nil {
		s.writeError(w, r, err)
		return
	}
	creds, err := s.loadCreds(r.Context())
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if !creds.checkPassword(body.Password) {
		s.log.Warn("auth.login_failed", "remote_ip", clientIP(r))
		s.writeError(w, r, errInvalidLogin)
		return
	}
	s.setSessionCookie(w, r, creds.key, "admin")
	s.log.Info("auth.login", "user", "admin", "remote_ip", clientIP(r))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mode": s.cfg.AuthMode, "authenticated": true, "user": "admin"})
}

func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	if !s.passwordLimiter.allow(clientIP(r)) {
		s.writeError(w, r, errRateLimited)
		return
	}
	var body struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := decodeJSON(w, r, &body, smallBody, false); err != nil {
		s.writeError(w, r, err)
		return
	}
	a, err := s.changePassword(r.Context(), body.CurrentPassword, body.NewPassword)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	// Re-issue the caller's session with the new secret so they stay logged in;
	// every other session is invalidated by the secret rotation.
	user, _ := r.Context().Value(userCtxKey).(string)
	if user == "" {
		user = "admin"
	}
	s.setSessionCookie(w, r, secretCookieKey(a.CookieSecret), user)
	s.log.Info("auth.password_changed", "user", user, "remote_ip", clientIP(r))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "updated_at": a.UpdatedAt})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	clearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handlePairCode(w http.ResponseWriter, r *http.Request) {
	var req protocol.PairCodeRequest
	if err := decodeJSON(w, r, &req, smallBody, true); err != nil {
		s.writeError(w, r, err)
		return
	}
	resp, err := s.svc.createPairCode(r.Context(), req)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.log.Info("pairing.code_created", "name", resp.Name, "auto_approve", resp.AutoApprove, "expires_at", resp.ExpiresAt, "remote_ip", clientIP(r))
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handlePairRegister(w http.ResponseWriter, r *http.Request) {
	if !s.pairLimiter.allow(clientIP(r)) {
		s.writeError(w, r, errRateLimited)
		return
	}
	var req protocol.PairRegisterRequest
	if err := decodeJSON(w, r, &req, smallBody, false); err != nil {
		s.writeError(w, r, err)
		return
	}
	remoteIP := collectorRemoteIP(r)
	resp, err := s.svc.registerCollector(r.Context(), req, remoteIP)
	if err != nil {
		s.log.Warn("pairing.register_failed", "hostname", req.Hostname, "remote_ip", remoteIP, "err", err)
		s.writeError(w, r, err)
		return
	}
	s.log.Info("pairing.registered", "collector_id", resp.CollectorID, "hostname", req.Hostname, "os", req.OS, "arch", req.Arch, "approved", resp.Approved, "remote_ip", remoteIP)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleListCollectors(w http.ResponseWriter, r *http.Request) {
	infos, _, err := s.svc.listCollectors(r.Context())
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"collectors": infos})
}

func (s *Server) handleGetCollector(w http.ResponseWriter, r *http.Request) {
	info, err := s.svc.getCollector(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleUpdateCollector(w http.ResponseWriter, r *http.Request) {
	var req protocol.CollectorUpdateRequest
	if err := decodeJSON(w, r, &req, smallBody, false); err != nil {
		s.writeError(w, r, err)
		return
	}
	info, err := s.svc.updateCollector(r.Context(), r.PathValue("id"), req)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.log.Info("collector.updated", "collector_id", info.ID, "name", info.Name, "color", info.Color)
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleApprove(w http.ResponseWriter, r *http.Request) {
	var req protocol.PairApproveRequest
	if err := decodeJSON(w, r, &req, smallBody, true); err != nil {
		s.writeError(w, r, err)
		return
	}
	info, err := s.svc.approveCollector(r.Context(), r.PathValue("id"), req)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.log.Info("collector.approved", "collector_id", info.ID, "name", info.Name)
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleRevoke(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.svc.revokeCollector(r.Context(), id); err != nil {
		s.writeError(w, r, err)
		return
	}
	s.log.Info("collector.revoked", "collector_id", id)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleRotate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	resp, err := s.svc.rotateToken(r.Context(), id)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.log.Info("collector.token_rotated", "collector_id", id)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleDeleteCollector(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.svc.deleteCollector(r.Context(), id); err != nil {
		s.writeError(w, r, err)
		return
	}
	s.log.Info("collector.deleted", "collector_id", id)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func bearerToken(r *http.Request) string {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(h) < 7 || !strings.EqualFold(h[:7], "bearer ") {
		return ""
	}
	return strings.TrimSpace(h[7:])
}

func (s *Server) handleIngest(w http.ResponseWriter, r *http.Request) {
	start := s.now()
	c, err := s.svc.authenticateCollector(r.Context(), bearerToken(r))
	if err != nil {
		s.log.Warn("ingest.auth_failed", "remote_ip", clientIP(r), "err", err)
		s.writeError(w, r, err)
		return
	}
	var req protocol.IngestRequest
	if err := decodeJSON(w, r, &req, ingestBody, false); err != nil {
		s.writeError(w, r, err)
		return
	}
	remoteIP := collectorRemoteIP(r)
	resp, err := s.svc.ingest(r.Context(), c, req, remoteIP)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	attrs := []any{
		"collector_id", c.ID,
		"collector_name", c.Name,
		"remote_ip", remoteIP,
		"sessions_accepted", resp.AcceptedSessions,
		"sessions_stale", resp.IgnoredStaleSessions,
		"events_accepted", resp.AcceptedEvents,
		"duration_ms", durationMillis(start, s.now()),
	}
	if req.Heartbeat != nil {
		attrs = append(attrs, "outbox_pending", req.Heartbeat.OutboxPending, "paused", req.Heartbeat.Paused)
	}
	s.log.Info("ingest.accepted", attrs...)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	b, err := s.svc.dashboardJSON(r.Context())
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSONBody(w, r, http.StatusOK, b)
}

func boolParam(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func paramsFrom(r *http.Request) blocksParams {
	q := r.URL.Query()
	return blocksParams{
		From: q.Get("from"), To: q.Get("to"), IdleGap: q.Get("idle_gap"),
		Collector: q.Get("collector"), Agent: q.Get("agent"), Project: q.Get("project"), Q: q.Get("q"),
		SummaryOnly: boolParam(q.Get("summary_only")),
	}
}

func (s *Server) handleBlocks(w http.ResponseWriter, r *http.Request) {
	b, err := s.svc.blocksJSON(r.Context(), paramsFrom(r))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSONBody(w, r, http.StatusOK, b)
}

func (s *Server) handleJournal(w http.ResponseWriter, r *http.Request) {
	b, err := s.svc.journalJSON(r.Context(), r.URL.Query().Get("date"), paramsFrom(r))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSONBody(w, r, http.StatusOK, b)
}

func (s *Server) handleResummarize(w http.ResponseWriter, r *http.Request) {
	res, err := s.svc.resummarize(r.Context(), r.PathValue("block_id"), r.URL.Query().Get("idle_gap"))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.log.Info("summarizer.manual", "block_id", r.PathValue("block_id"), "status", res.Status)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	st, err := s.svc.settingsView(r.Context())
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	// Start from current (redacted) settings so partial updates are merged.
	in, err := s.svc.getSettings(r.Context())
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if err := decodeJSON(w, r, &in, smallBody, false); err != nil {
		s.writeError(w, r, err)
		return
	}
	st, err := s.svc.putSettings(r.Context(), in)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.log.Info("settings.updated",
		"timezone", st.Timezone,
		"idle_gap_minutes", st.IdleGapMinutes,
		"llm_enabled", st.LLM.Enabled,
		"llm_model", st.LLM.Model,
		"llm_schedule", st.LLM.Schedule,
	)
	writeJSON(w, http.StatusOK, st)
}

var safeHost = regexp.MustCompile(`^(?:[A-Za-z0-9.-]+(?::[0-9]+)?|\[[0-9a-fA-F:.]+\](?::[0-9]+)?)$`)

func (s *Server) handleInstall(w http.ResponseWriter, r *http.Request) {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if v := r.Header.Get("X-Forwarded-Proto"); v != "" {
		scheme = strings.TrimSpace(strings.Split(v, ",")[0])
	}
	host := r.Host
	if v := r.Header.Get("X-Forwarded-Host"); v != "" {
		host = strings.TrimSpace(strings.Split(v, ",")[0])
	}
	if (scheme != "http" && scheme != "https") || !safeHost.MatchString(host) {
		http.Error(w, "invalid request host or scheme", http.StatusBadRequest)
		return
	}
	script, contentType := scripts.InstallSH, "text/x-shellscript; charset=utf-8"
	if r.URL.Path == "/install.ps1" {
		script, contentType = scripts.InstallPS1, "text/plain; charset=utf-8"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(strings.ReplaceAll(script, "__AGENTLOG_DEFAULT_SERVER__", scheme+"://"+host)))
}
func (s *Server) handleActivityDays(w http.ResponseWriter, r *http.Request) {
	months := 6
	if raw := strings.TrimSpace(r.URL.Query().Get("months")); raw != "" {
		if isAllToken(raw) {
			months = 0 // all time
		} else {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 1 || n > maxRangeMonths {
				s.writeError(w, r, errBadRequest(`months must be a positive integer or "all"`))
				return
			}
			months = n
		}
	}
	resp, err := s.svc.activityDays(r.Context(), months)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	writeJSON(w, http.StatusOK, s.cfg.LogBuffer.Query(q.Get("level"), q.Get("event"), q.Get("q"), limit))
}
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	b, err := s.svc.metricsJSON(r.Context(), paramsFrom(r), r.URL.Query().Get("days"), r.URL.Query().Get("bucket"))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSONBody(w, r, http.StatusOK, b)
}

func viewParamsFrom(r *http.Request) viewParams {
	q := r.URL.Query()
	return viewParams{blocksParams: paramsFrom(r), Date: q.Get("date"), Days: q.Get("days"), Merge: q.Get("merge_projects")}
}

func (s *Server) handleTimelineView(w http.ResponseWriter, r *http.Request) {
	b, err := s.svc.viewJSON(r.Context(), viewTimeline, viewParamsFrom(r))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSONBody(w, r, http.StatusOK, b)
}

func (s *Server) handleProjectsView(w http.ResponseWriter, r *http.Request) {
	b, err := s.svc.viewJSON(r.Context(), viewProjects, viewParamsFrom(r))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSONBody(w, r, http.StatusOK, b)
}
