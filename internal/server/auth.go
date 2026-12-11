package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Auth modes.
const (
	AuthNone        = "none"
	AuthPassword    = "password"
	AuthProxyHeader = "proxy_header"

	sessionCookieName = "agentlog_session"
	sessionTTL        = 7 * 24 * time.Hour
	defaultProxyHdr   = "Tailscale-User-Login"
)

type ctxKey int

const userCtxKey ctxKey = 1

// identity is the result of admin authentication for a request.
type identity struct {
	Authenticated bool
	User          string
}

// cookieKey derives the HMAC key from the admin password so signed cookies
// stay valid across restarts (stateless) and are invalidated on password change.
func cookieKey(password string) []byte {
	h := sha256.Sum256([]byte("agentlog-session-v1:" + password))
	return h[:]
}

func (s *Server) signSession(user string, exp time.Time) string {
	payload := base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(exp.Unix(), 10) + "|" + user))
	mac := hmac.New(sha256.New, s.cookieKey)
	mac.Write([]byte(payload))
	return payload + "." + hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) verifySession(v string) (string, bool) {
	payload, sig, ok := strings.Cut(v, ".")
	if !ok {
		return "", false
	}
	mac := hmac.New(sha256.New, s.cookieKey)
	mac.Write([]byte(payload))
	want := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(sig), []byte(want)) {
		return "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return "", false
	}
	expStr, user, ok := strings.Cut(string(raw), "|")
	if !ok {
		return "", false
	}
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil || s.now().Unix() >= exp {
		return "", false
	}
	return user, true
}

// identify resolves the admin identity of a request according to AuthMode.
func (s *Server) identify(r *http.Request) identity {
	switch s.cfg.AuthMode {
	case AuthNone:
		return identity{Authenticated: true}
	case AuthProxyHeader:
		u := strings.TrimSpace(r.Header.Get(s.cfg.ProxyUserHeader))
		return identity{Authenticated: u != "", User: u}
	case AuthPassword:
		c, err := r.Cookie(sessionCookieName)
		if err != nil || s.cfg.AdminPassword == "" {
			return identity{}
		}
		if u, ok := s.verifySession(c.Value); ok {
			return identity{Authenticated: true, User: u}
		}
	}
	return identity{}
}

// requireAdmin wraps h so only authenticated admins reach it.
func (s *Server) requireAdmin(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := s.identify(r)
		if !id.Authenticated {
			s.writeError(w, r, errUnauthorized)
			return
		}
		h(w, r.WithContext(context.WithValue(r.Context(), userCtxKey, id.User)))
	}
}

func (s *Server) checkPassword(pw string) bool {
	if s.cfg.AdminPassword == "" {
		return false
	}
	a := sha256.Sum256([]byte(pw))
	b := sha256.Sum256([]byte(s.cfg.AdminPassword))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

func isSecureRequest(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, user string) {
	exp := s.now().Add(sessionTTL)
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    s.signSession(user, exp),
		Path:     "/",
		Expires:  exp,
		MaxAge:   int(sessionTTL.Seconds()),
		HttpOnly: true,
		Secure:   isSecureRequest(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(0, 0),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   isSecureRequest(r),
		SameSite: http.SameSiteLaxMode,
	})
}

// rateLimiter is a small fixed-window per-key limiter for auth endpoints.
// It only holds abuse counters, never user/session state.
type rateLimiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	hits   map[string]*rlEntry
	now    func() time.Time
}

type rlEntry struct {
	start time.Time
	count int
}

func newRateLimiter(limit int, window time.Duration, now func() time.Time) *rateLimiter {
	return &rateLimiter{limit: limit, window: window, hits: map[string]*rlEntry{}, now: now}
}

func (l *rateLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if len(l.hits) > 10_000 {
		for k, e := range l.hits {
			if now.Sub(e.start) >= l.window {
				delete(l.hits, k)
			}
		}
	}
	e, ok := l.hits[key]
	if !ok || now.Sub(e.start) >= l.window {
		l.hits[key] = &rlEntry{start: now, count: 1}
		return true
	}
	if e.count >= l.limit {
		return false
	}
	e.count++
	return true
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
