package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/Cybecho/agentlog/internal/blocks"
	"github.com/Cybecho/agentlog/internal/store"
	"github.com/Cybecho/agentlog/internal/summarizer"
)

// APIError is the centralized error type returned by the service layer and
// rendered by handlers as {"error": code, "message": message}.
type APIError struct {
	Status  int
	Code    string
	Message string
}

func (e *APIError) Error() string { return fmt.Sprintf("%s: %s", e.Code, e.Message) }

func newErr(status int, code, msg string) *APIError {
	return &APIError{Status: status, Code: code, Message: msg}
}

func errBadRequest(msg string) *APIError { return newErr(http.StatusBadRequest, "bad_request", msg) }

var (
	errUnauthorized         = newErr(http.StatusUnauthorized, "unauthorized", "authentication required")
	errNotFound             = newErr(http.StatusNotFound, "not_found", "resource not found")
	errRateLimited          = newErr(http.StatusTooManyRequests, "rate_limited", "too many requests, retry later")
	errWrongCurrentPassword = newErr(http.StatusUnauthorized, "invalid_credentials", "current password is incorrect")
	errInvalidLogin         = newErr(http.StatusUnauthorized, "invalid_credentials", "invalid password")
	errLLMDisabled          = newErr(http.StatusConflict, "llm_disabled", "LLM summarizer is disabled or not configured")
	errNotApproved          = newErr(http.StatusForbidden, "collector_not_approved", "collector is pending approval")
	errInvalidToken         = newErr(http.StatusUnauthorized, "invalid_token", "invalid or revoked collector token")
	errPayloadTooBig        = newErr(http.StatusRequestEntityTooLarge, "payload_too_large", "request body too large")
)

// toAPIError maps domain errors to API errors.
func toAPIError(err error) *APIError {
	var ae *APIError
	switch {
	case errors.As(err, &ae):
		return ae
	case errors.Is(err, store.ErrNotFound), errors.Is(err, blocks.ErrBlockNotFound):
		return errNotFound
	case errors.Is(err, store.ErrInvalidCode):
		return newErr(http.StatusBadRequest, "invalid_code", "pairing code is invalid")
	case errors.Is(err, store.ErrCodeExpired):
		return newErr(http.StatusGone, "code_expired", "pairing code has expired")
	case errors.Is(err, store.ErrCodeUsed):
		return newErr(http.StatusConflict, "code_used", "pairing code was already used")
	case errors.Is(err, summarizer.ErrDisabled):
		return errLLMDisabled
	default:
		return newErr(http.StatusInternalServerError, "internal", "internal server error")
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) writeError(w http.ResponseWriter, r *http.Request, err error) {
	ae := toAPIError(err)
	if ae.Status >= 500 {
		s.log.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err)
	}
	writeJSON(w, ae.Status, map[string]string{"error": ae.Code, "message": ae.Message})
}

// decodeJSON decodes a size-limited JSON body into v. An empty body is
// allowed when allowEmpty is true.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any, maxBytes int64, allowEmpty bool) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(v); err != nil {
		var mbe *http.MaxBytesError
		switch {
		case errors.As(err, &mbe):
			return errPayloadTooBig
		case errors.Is(err, io.EOF) && allowEmpty:
			return nil
		default:
			return errBadRequest("invalid JSON body: " + err.Error())
		}
	}
	return nil
}
