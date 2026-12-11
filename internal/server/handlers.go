package server

import (
	"net/http"
	"strings"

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
	writeJSON(w, http.StatusOK, map[string]any{"mode": s.cfg.AuthMode, "authenticated": id.Authenticated, "user": id.User})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if s.cfg.AuthMode != AuthPassword {
		s.writeError(w, r, errBadRequest("login is only available in password auth mode"))
		return
	}
	if !s.loginLimiter.allow(clientIP(r)) {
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
	if !s.checkPassword(body.Password) {
		s.writeError(w, r, errInvalidLogin)
		return
	}
	s.setSessionCookie(w, r, "admin")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mode": s.cfg.AuthMode, "authenticated": true, "user": "admin"})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	clearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handlePairCode(w http.ResponseWriter, r *http.Request) {
	resp, err := s.svc.createPairCode(r.Context())
	if err != nil {
		s.writeError(w, r, err)
		return
	}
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
	resp, err := s.svc.registerCollector(r.Context(), req)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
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
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleRevoke(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.revokeCollector(r.Context(), r.PathValue("id")); err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleRotate(w http.ResponseWriter, r *http.Request) {
	resp, err := s.svc.rotateToken(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleDeleteCollector(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.deleteCollector(r.Context(), r.PathValue("id")); err != nil {
		s.writeError(w, r, err)
		return
	}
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
	c, err := s.svc.authenticateCollector(r.Context(), bearerToken(r))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	var req protocol.IngestRequest
	if err := decodeJSON(w, r, &req, ingestBody, false); err != nil {
		s.writeError(w, r, err)
		return
	}
	resp, err := s.svc.ingest(r.Context(), c, req)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	d, err := s.svc.dashboard(r.Context())
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func paramsFrom(r *http.Request) blocksParams {
	q := r.URL.Query()
	return blocksParams{
		From: q.Get("from"), To: q.Get("to"), IdleGap: q.Get("idle_gap"),
		Collector: q.Get("collector"), Agent: q.Get("agent"), Project: q.Get("project"), Q: q.Get("q"),
	}
}

func (s *Server) handleBlocks(w http.ResponseWriter, r *http.Request) {
	resp, err := s.svc.blocks(r.Context(), paramsFrom(r))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleJournal(w http.ResponseWriter, r *http.Request) {
	resp, err := s.svc.journal(r.Context(), r.URL.Query().Get("date"), paramsFrom(r))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleResummarize(w http.ResponseWriter, r *http.Request) {
	res, err := s.svc.resummarize(r.Context(), r.PathValue("block_id"), r.URL.Query().Get("idle_gap"))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	st, err := s.svc.getSettings(r.Context())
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
	writeJSON(w, http.StatusOK, st)
}
