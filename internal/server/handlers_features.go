package server

import (
	"net/http"
	"strconv"
	"strings"
)

func (s *Server) handleSetOutcome(w http.ResponseWriter, r *http.Request) {
	var req outcomeRequest
	if err := decodeJSON(w, r, &req, smallBody, false); err != nil {
		s.writeError(w, r, err)
		return
	}
	b, err := s.svc.setBlockOutcome(r.Context(), r.PathValue("block_id"), req.Outcome)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (s *Server) handleAnomalies(w http.ResponseWriter, r *http.Request) {
	groups, err := s.svc.anomalyGroups(r.Context(), paramsFrom(r), r.URL.Query().Get("state"))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"groups": groups})
}

func (s *Server) handleTriage(w http.ResponseWriter, r *http.Request) {
	var req triageRequest
	if err := decodeJSON(w, r, &req, smallBody, false); err != nil {
		s.writeError(w, r, err)
		return
	}
	n, err := s.svc.setAnomalyTriage(r.Context(), req)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "updated": n})
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	days, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("days")))
	hits, err := s.svc.searchBlocks(r.Context(), r.URL.Query().Get("q"), days)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"hits": hits})
}

func (s *Server) handleLLMTest(w http.ResponseWriter, r *http.Request) {
	res, err := s.svc.llmTest(r.Context())
	if err != nil && !res.OK {
		if res.Message == "" {
			s.writeError(w, r, err)
			return
		}
		writeJSON(w, http.StatusBadGateway, res)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleLLMBatch(w http.ResponseWriter, r *http.Request) {
	var req batchRequest
	if err := decodeJSON(w, r, &req, smallBody, true); err != nil {
		s.writeError(w, r, err)
		return
	}
	res, err := s.svc.llmBatch(r.Context(), req)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleLLMAsk(w http.ResponseWriter, r *http.Request) {
	var req askRequest
	if err := decodeJSON(w, r, &req, smallBody, false); err != nil {
		s.writeError(w, r, err)
		return
	}
	res, err := s.svc.llmAsk(r.Context(), req)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
