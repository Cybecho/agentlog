// Package server implements the AgentLog central HTTP API.
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Cybecho/agentlog/internal/blocks"
	"github.com/Cybecho/agentlog/internal/store"
	"github.com/Cybecho/agentlog/internal/summarizer"
)

// Config configures the HTTP server.
type Config struct {
	ListenAddr         string
	AuthMode           string // "none" | "password" | "proxy_header"
	AdminPassword      string
	ProxyUserHeader    string // e.g. "Tailscale-User-Login"
	AutoApprovePairing bool
	Version            string
	Logger             *slog.Logger
	LogBuffer          *LogBuffer
}

// Server is the AgentLog HTTP API server.
type Server struct {
	cfg     Config
	repo    store.Repository
	engine  *blocks.Engine
	sum     *summarizer.Summarizer
	web     http.Handler
	svc     *service
	mux     *http.ServeMux
	handler http.Handler
	log     *slog.Logger
	now     func() time.Time

	loginLimiter    *rateLimiter
	passwordLimiter *rateLimiter
	pairLimiter     *rateLimiter
}

// New wires the server. engine may be nil (a default engine is created);
// sum and webHandler may be nil.
func New(cfg Config, repo store.Repository, engine *blocks.Engine, sum *summarizer.Summarizer, webHandler http.Handler) *Server {
	cfg.AuthMode = strings.ToLower(strings.TrimSpace(cfg.AuthMode))
	switch cfg.AuthMode {
	case AuthNone, AuthPassword, AuthProxyHeader:
	case "":
		cfg.AuthMode = AuthPassword
	default:
		// Unknown modes fail closed.
		cfg.AuthMode = AuthPassword
	}
	if cfg.ProxyUserHeader == "" {
		cfg.ProxyUserHeader = defaultProxyHdr
	}
	if engine == nil {
		engine = blocks.NewEngine(repo)
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{
		cfg:    cfg,
		repo:   repo,
		engine: engine,
		sum:    sum,
		web:    webHandler,
		log:    logger,
		now:    time.Now,
	}
	clock := func() time.Time { return s.now() }
	s.loginLimiter = newRateLimiter(10, time.Minute, clock)
	s.passwordLimiter = newRateLimiter(10, time.Minute, clock)
	s.pairLimiter = newRateLimiter(20, time.Minute, clock)
	s.svc = &service{repo: repo, engine: engine, sum: sum, now: clock, autoApprove: cfg.AutoApprovePairing,
		cache: newResponseCache(responseCacheMax, clock)}
	s.routes()
	return s
}

func (s *Server) routes() {
	m := http.NewServeMux()
	m.HandleFunc("GET /healthz", s.handleHealth)
	m.HandleFunc("GET /install.sh", s.handleInstall)
	m.HandleFunc("GET /install.ps1", s.handleInstall)

	m.HandleFunc("GET /api/v1/auth/status", s.handleAuthStatus)
	m.HandleFunc("POST /api/v1/auth/login", s.handleLogin)
	m.HandleFunc("POST /api/v1/auth/logout", s.handleLogout)
	m.HandleFunc("POST /api/v1/auth/password", s.requireAdmin(s.handleChangePassword))

	m.HandleFunc("POST /api/v1/pairing/codes", s.requireAdmin(s.handlePairCode))
	m.HandleFunc("POST /api/v1/pairing/register", s.handlePairRegister)

	m.HandleFunc("GET /api/v1/collectors", s.requireAdmin(s.handleListCollectors))
	m.HandleFunc("GET /api/v1/collectors/{id}", s.requireAdmin(s.handleGetCollector))
	m.HandleFunc("PATCH /api/v1/collectors/{id}", s.requireAdmin(s.handleUpdateCollector))
	m.HandleFunc("POST /api/v1/collectors/{id}/approve", s.requireAdmin(s.handleApprove))
	m.HandleFunc("POST /api/v1/collectors/{id}/revoke", s.requireAdmin(s.handleRevoke))
	m.HandleFunc("POST /api/v1/collectors/{id}/rotate", s.requireAdmin(s.handleRotate))
	m.HandleFunc("DELETE /api/v1/collectors/{id}", s.requireAdmin(s.handleDeleteCollector))

	m.HandleFunc("POST /api/v1/ingest", s.handleIngest)

	m.HandleFunc("GET /api/v1/activity-days", s.requireAdmin(s.handleActivityDays))
	m.HandleFunc("GET /api/v1/logs", s.requireAdmin(s.handleLogs))
	m.HandleFunc("GET /api/v1/metrics", s.requireAdmin(s.handleMetrics))
	m.HandleFunc("GET /api/v1/keywords", s.requireAdmin(s.handleKeywords))
	m.HandleFunc("GET /api/v1/keywords/story", s.requireAdmin(s.handleKeywordStory))
	m.HandleFunc("POST /api/v1/keywords/regroup", s.requireAdmin(s.handleKeywordRegroup))
	m.HandleFunc("GET /api/v1/dashboard", s.requireAdmin(s.handleDashboard))
	m.HandleFunc("GET /api/v1/blocks", s.requireAdmin(s.handleBlocks))
	m.HandleFunc("GET /api/v1/journal", s.requireAdmin(s.handleJournal))
	m.HandleFunc("GET /api/v1/views/timeline", s.requireAdmin(s.handleTimelineView))
	m.HandleFunc("GET /api/v1/views/projects", s.requireAdmin(s.handleProjectsView))
	m.HandleFunc("GET /api/v1/export", s.requireAdmin(s.handleExport))
	m.HandleFunc("POST /api/v1/blocks/{block_id}/resummarize", s.requireAdmin(s.handleResummarize))
	m.HandleFunc("PUT /api/v1/blocks/{block_id}/outcome", s.requireAdmin(s.handleSetOutcome))
	m.HandleFunc("GET /api/v1/anomalies", s.requireAdmin(s.handleAnomalies))
	m.HandleFunc("PUT /api/v1/anomalies/triage", s.requireAdmin(s.handleTriage))
	m.HandleFunc("GET /api/v1/search", s.requireAdmin(s.handleSearch))
	m.HandleFunc("POST /api/v1/llm/test", s.requireAdmin(s.handleLLMTest))
	m.HandleFunc("POST /api/v1/llm/batch", s.requireAdmin(s.handleLLMBatch))
	m.HandleFunc("POST /api/v1/llm/ask", s.requireAdmin(s.handleLLMAsk))

	m.HandleFunc("GET /api/v1/settings", s.requireAdmin(s.handleGetSettings))
	m.HandleFunc("PUT /api/v1/settings", s.requireAdmin(s.handlePutSettings))

	m.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) { s.writeError(w, r, errNotFound) })
	m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if s.web == nil {
			s.writeError(w, r, errNotFound)
			return
		}
		s.web.ServeHTTP(w, r)
	})
	s.mux = m
	// gzip sits inside the access logger so logged bytes are wire bytes.
	s.handler = s.recoverer(s.accessLogger(gzipMiddleware(securityHeaders(m))))
}

// Handler returns the root HTTP handler.
func (s *Server) Handler() http.Handler { return s.handler }

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.handler.ServeHTTP(w, r) }

// Run listens on cfg.ListenAddr until ctx is cancelled, then shuts down gracefully.
func (s *Server) Run(ctx context.Context) error {
	hs := &http.Server{
		Addr:              s.cfg.ListenAddr,
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      180 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	errCh := make(chan error, 1)
	go func() { errCh <- hs.ListenAndServe() }()
	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := hs.Shutdown(shCtx); err != nil {
			return fmt.Errorf("server: shutdown: %w", err)
		}
		return nil
	}
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if p := recover(); p != nil {
				if p == http.ErrAbortHandler {
					panic(p)
				}
				s.writeError(w, r, fmt.Errorf("panic: %v", p))
			}
		}()
		next.ServeHTTP(w, r)
	})
}
