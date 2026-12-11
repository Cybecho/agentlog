package server

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Cybecho/agentlog/internal/store"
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

// Password sources reported by GET /api/v1/auth/status.
const (
	PasswordSourceDB   = "db"
	PasswordSourceEnv  = "env"
	PasswordSourceNone = "none"

	minPasswordLen = 8
	maxPasswordLen = 128
)

// adminCreds are the effective admin credentials for password mode. Web-UI
// managed credentials in the DB take precedence over AGENTLOG_ADMIN_PASSWORD.
type adminCreds struct {
	source      string
	hash        string // PBKDF2 hash (source == db)
	envPassword string // plaintext env password (source == env)
	key         []byte // HMAC key for session cookies
}

// cookieKey derives the HMAC key from the env admin password so signed cookies
// stay valid across restarts (stateless) and are invalidated on password change.
func cookieKey(password string) []byte {
	h := sha256.Sum256([]byte("agentlog-session-v1:" + password))
	return h[:]
}

// secretCookieKey derives the HMAC key from a DB-stored cookie secret.
func secretCookieKey(secret string) []byte {
	h := sha256.Sum256([]byte("agentlog-session-v2:" + secret))
	return h[:]
}

// loadCreds resolves the current admin credentials (read per request so the
// server stays stateless and picks up changes from other instances).
func (s *Server) loadCreds(ctx context.Context) (adminCreds, error) {
	a, err := s.repo.GetAdminAuth(ctx)
	switch {
	case err == nil:
		return adminCreds{source: PasswordSourceDB, hash: a.PasswordHash, key: secretCookieKey(a.CookieSecret)}, nil
	case errors.Is(err, store.ErrNotFound):
		if s.cfg.AdminPassword != "" {
			return adminCreds{source: PasswordSourceEnv, envPassword: s.cfg.AdminPassword, key: cookieKey(s.cfg.AdminPassword)}, nil
		}
		return adminCreds{source: PasswordSourceNone}, nil
	default:
		return adminCreds{}, err
	}
}

// checkPassword verifies pw against the effective credentials in constant time.
func (c adminCreds) checkPassword(pw string) bool {
	switch c.source {
	case PasswordSourceDB:
		return store.VerifyPassword(pw, c.hash)
	case PasswordSourceEnv:
		a := sha256.Sum256([]byte(pw))
		b := sha256.Sum256([]byte(c.envPassword))
		return subtle.ConstantTimeCompare(a[:], b[:]) == 1
	default:
		return false
	}
}

func signSession(key []byte, user string, exp time.Time) string {
	payload := base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(exp.Unix(), 10) + "|" + user))
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(payload))
	return payload + "." + hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) verifySession(key []byte, v string) (string, bool) {
	if len(key) == 0 {
		return "", false
	}
	payload, sig, ok := strings.Cut(v, ".")
	if !ok {
		return "", false
	}
	mac := hmac.New(sha256.New, key)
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
		if err != nil {
			return identity{}
		}
		creds, err := s.loadCreds(r.Context())
		if err != nil {
			s.log.Error("auth: load admin credentials", "err", err)
			return identity{} // fail closed
		}
		if creds.source == PasswordSourceNone {
			return identity{}
		}
		if u, ok := s.verifySession(creds.key, c.Value); ok {
			return identity{Authenticated: true, User: u}
		}
	}
	return identity{}
}

// passwordSource reports where the effective admin password comes from.
func (s *Server) passwordSource(ctx context.Context) string {
	if s.cfg.AuthMode != AuthPassword {
		return PasswordSourceNone
	}
	creds, err := s.loadCreds(ctx)
	if err != nil {
		return PasswordSourceNone
	}
	return creds.source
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

// changePassword verifies the current password, stores a new PBKDF2 hash and
// a fresh cookie secret (invalidating every existing session) and returns the
// new credentials.
func (s *Server) changePassword(ctx context.Context, current, next string) (store.AdminAuth, error) {
	if s.cfg.AuthMode != AuthPassword {
		return store.AdminAuth{}, errBadRequest("password authentication mode is not enabled")
	}
	creds, err := s.loadCreds(ctx)
	if err != nil {
		return store.AdminAuth{}, err
	}
	if !creds.checkPassword(current) {
		return store.AdminAuth{}, errWrongCurrentPassword
	}
	if len(next) < minPasswordLen || len(next) > maxPasswordLen {
		return store.AdminAuth{}, errBadRequest(fmt.Sprintf("new password must be %d-%d characters", minPasswordLen, maxPasswordLen))
	}
	hash, err := store.HashPassword(next)
	if err != nil {
		return store.AdminAuth{}, err
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return store.AdminAuth{}, err
	}
	a := store.AdminAuth{PasswordHash: hash, CookieSecret: hex.EncodeToString(secret), UpdatedAt: s.now().Unix()}
	if err := s.repo.SaveAdminAuth(ctx, a); err != nil {
		return store.AdminAuth{}, err
	}
	return a, nil
}

func isSecureRequest(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, key []byte, user string) {
	exp := s.now().Add(sessionTTL)
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    signSession(key, user, exp),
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

// collectorRemoteIP returns the collector's remote IP address for display and
// infrastructure grouping, preferring valid X-Forwarded-For / X-Real-IP headers
// when deployed behind a reverse proxy.
func collectorRemoteIP(r *http.Request) string {
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		first := strings.TrimSpace(strings.Split(xff, ",")[0])
		if ip := net.ParseIP(first); ip != nil {
			return ip.String()
		}
	}
	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		if ip := net.ParseIP(xri); ip != nil {
			return ip.String()
		}
	}
	ip := strings.TrimSpace(clientIP(r))
	if parsed := net.ParseIP(ip); parsed != nil {
		return parsed.String()
	}
	return clip(ip, 64)
}
