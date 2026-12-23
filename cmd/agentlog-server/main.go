// Command agentlog-server runs the AgentLog central server: HTTP API, web UI,
// SQLite store and the optional LLM summarizer.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Cybecho/agentlog/internal/blocks"
	"github.com/Cybecho/agentlog/internal/server"
	"github.com/Cybecho/agentlog/internal/store"
	"github.com/Cybecho/agentlog/internal/summarizer"
	"github.com/Cybecho/agentlog/internal/web"
)

// Injected at build time: -ldflags "-X main.version=... -X main.commit=...".
var (
	version = "dev"
	commit  = "none"
)

const (
	defaultListenAddr  = ":8080"
	defaultDataDir     = "./data"
	defaultAuthMode    = server.AuthPassword
	defaultProxyHeader = "X-Forwarded-User"
	defaultLogFormat   = "text"
	defaultLogLevel    = "info"
	dbFileName         = "agentlog.db"
	healthcheckTimeout = 3 * time.Second
)

// appConfig is the process configuration resolved from the environment.
type appConfig struct {
	ListenAddr         string
	DataDir            string
	AuthMode           string
	AdminPassword      string
	ProxyUserHeader    string
	AutoApprovePairing bool
	LogFormat          string
	LogLevel           string
}

func (c appConfig) dbPath() string { return filepath.Join(c.DataDir, dbFileName) }

func (c appConfig) serverConfig(log *slog.Logger, buffers ...*server.LogBuffer) server.Config {
	var buf *server.LogBuffer
	if len(buffers) > 0 {
		buf = buffers[0]
	}
	return server.Config{
		LogBuffer:          buf,
		ListenAddr:         c.ListenAddr,
		AuthMode:           c.AuthMode,
		AdminPassword:      c.AdminPassword,
		ProxyUserHeader:    c.ProxyUserHeader,
		AutoApprovePairing: c.AutoApprovePairing,
		Version:            version,
		Logger:             log,
	}
}

func envOr(getenv func(string) string, key, def string) string {
	if v := strings.TrimSpace(getenv(key)); v != "" {
		return v
	}
	return def
}

// normalizeAuthMode maps AGENTLOG_AUTH_MODE values to server auth modes.
// Both "proxy" (.env.example) and "proxy_header" select proxy_header.
func normalizeAuthMode(v string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "password":
		return server.AuthPassword, nil
	case "proxy", "proxy_header":
		return server.AuthProxyHeader, nil
	case "none":
		return server.AuthNone, nil
	default:
		return "", fmt.Errorf("invalid AGENTLOG_AUTH_MODE %q (want password, proxy or none)", v)
	}
}

func parseBool(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func parseLogLevel(v string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "info":
		return slog.LevelInfo, nil
	case "debug":
		return slog.LevelDebug, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return slog.LevelInfo, fmt.Errorf("invalid AGENTLOG_LOG_LEVEL %q (want debug, info, warn or error)", v)
	}
}

func newLogger(w io.Writer, format, level string, buffers ...*server.LogBuffer) (*slog.Logger, error) {
	lvl, err := parseLogLevel(level)
	if err != nil {
		return nil, err
	}
	opts := &slog.HandlerOptions{Level: lvl}
	var handler slog.Handler
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "text":
		handler = slog.NewTextHandler(w, opts)
	case "json":
		handler = slog.NewJSONHandler(w, opts)
	default:
		return nil, fmt.Errorf("invalid AGENTLOG_LOG_FORMAT %q (want text or json)", format)
	}
	if len(buffers) > 0 {
		handler = server.NewTeeHandler(handler, buffers[0])
	}
	return slog.New(handler), nil
}

func loadConfig(getenv func(string) string) (appConfig, error) {
	mode, err := normalizeAuthMode(envOr(getenv, "AGENTLOG_AUTH_MODE", defaultAuthMode))
	if err != nil {
		return appConfig{}, err
	}
	logFormat := strings.ToLower(envOr(getenv, "AGENTLOG_LOG_FORMAT", defaultLogFormat))
	if logFormat != "text" && logFormat != "json" {
		return appConfig{}, fmt.Errorf("invalid AGENTLOG_LOG_FORMAT %q (want text or json)", logFormat)
	}
	logLevel := strings.ToLower(envOr(getenv, "AGENTLOG_LOG_LEVEL", defaultLogLevel))
	if _, err := parseLogLevel(logLevel); err != nil {
		return appConfig{}, err
	}
	return appConfig{
		ListenAddr:         envOr(getenv, "AGENTLOG_LISTEN_ADDR", defaultListenAddr),
		DataDir:            envOr(getenv, "AGENTLOG_DATA_DIR", defaultDataDir),
		AuthMode:           mode,
		AdminPassword:      getenv("AGENTLOG_ADMIN_PASSWORD"),
		ProxyUserHeader:    envOr(getenv, "AGENTLOG_PROXY_USER_HEADER", defaultProxyHeader),
		AutoApprovePairing: parseBool(getenv("AGENTLOG_AUTO_APPROVE_PAIRING")),
		LogFormat:          logFormat,
		LogLevel:           logLevel,
	}, nil
}

// healthcheckURL returns the loopback /healthz URL for a listen address.
func healthcheckURL(listenAddr string) (string, error) {
	addr := strings.TrimSpace(listenAddr)
	if addr == "" {
		addr = defaultListenAddr
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("invalid listen address %q: %w", listenAddr, err)
	}
	if port == "" || port == "0" {
		return "", fmt.Errorf("listen address %q has no fixed port", listenAddr)
	}
	return "http://" + net.JoinHostPort("127.0.0.1", port) + "/healthz", nil
}

func runHealthcheck(ctx context.Context, listenAddr string, stderr io.Writer) int {
	u, err := healthcheckURL(listenAddr)
	if err != nil {
		fmt.Fprintln(stderr, "healthcheck:", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(ctx, healthcheckTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		fmt.Fprintln(stderr, "healthcheck:", err)
		return 1
	}
	resp, err := (&http.Client{Timeout: healthcheckTimeout}).Do(req)
	if err != nil {
		fmt.Fprintln(stderr, "healthcheck:", err)
		return 1
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(stderr, "healthcheck: unexpected status %d\n", resp.StatusCode)
		return 1
	}
	return 0
}

func openStore(ctx context.Context, cfg appConfig) (*store.SQLiteStore, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o750); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	return store.OpenSQLite(ctx, cfg.dbPath())
}

func runBackup(ctx context.Context, cfg appConfig, dst string, stdout io.Writer) error {
	if strings.TrimSpace(dst) == "" {
		return errors.New("--backup requires a destination path")
	}
	if dir := filepath.Dir(dst); dir != "" {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("create backup dir: %w", err)
		}
	}
	repo, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer repo.Close()
	if err := repo.BackupTo(ctx, dst); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "backup written to %s\n", dst)
	return nil
}

// runResetPassword deletes the Web-UI-managed admin credentials so the
// AGENTLOG_ADMIN_PASSWORD environment variable applies again.
func runResetPassword(ctx context.Context, cfg appConfig, stdout io.Writer) error {
	repo, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer repo.Close()
	err = repo.DeleteAdminAuth(ctx)
	switch {
	case errors.Is(err, store.ErrNotFound):
		fmt.Fprintln(stdout, "no Web UI admin password is stored; AGENTLOG_ADMIN_PASSWORD is already in effect")
	case err != nil:
		return err
	default:
		fmt.Fprintln(stdout, "Web UI admin password removed; AGENTLOG_ADMIN_PASSWORD is in effect again (existing sessions were signed out)")
	}
	if cfg.AdminPassword == "" {
		fmt.Fprintln(stdout, "warning: AGENTLOG_ADMIN_PASSWORD is empty, so admin login stays disabled until it is set")
	}
	return nil
}

// serve wires store -> engine -> summarizer -> web -> server and runs until
// ctx is cancelled.
func serve(ctx context.Context, cfg appConfig, log *slog.Logger, buffers ...*server.LogBuffer) error {
	if cfg.AuthMode == server.AuthPassword && cfg.AdminPassword == "" {
		log.Warn("AGENTLOG_ADMIN_PASSWORD is empty: admin login is disabled until it is set")
	}
	if cfg.AuthMode == server.AuthNone {
		log.Warn("AGENTLOG_AUTH_MODE=none: admin API is unauthenticated; use only on a trusted network")
	}
	repo, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer repo.Close()

	engine := blocks.NewEngine(repo)
	sum := summarizer.New(repo, engine, summarizer.WithLogger(log))
	webHandler := web.NewHandler()
	srv := server.New(cfg.serverConfig(log, buffers...), repo, engine, sum, webHandler)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := sum.Run(runCtx); err != nil {
			log.Error("summarizer stopped", "err", err)
		}
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = sum.RunTopics(runCtx) // nil: it only stops with runCtx
	}()

	log.Info("agentlog-server starting", "version", version, "commit", commit,
		"listen", cfg.ListenAddr, "db", cfg.dbPath(), "auth_mode", cfg.AuthMode,
		"log_format", cfg.LogFormat, "log_level", cfg.LogLevel)
	err = srv.Run(runCtx)
	cancel()
	wg.Wait()
	if err != nil {
		return fmt.Errorf("http server: %w", err)
	}
	log.Info("agentlog-server stopped")
	return nil
}

// run is the testable entry point; it returns the process exit code.
func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("agentlog-server", flag.ContinueOnError)
	fs.SetOutput(stderr)
	healthcheck := fs.Bool("healthcheck", false, "probe http://127.0.0.1:<port>/healthz and exit 0 if healthy (container HEALTHCHECK)")
	showVersion := fs.Bool("version", false, "print version and exit")
	backup := fs.String("backup", "", "write an online SQLite backup to `path` and exit")
	resetPassword := fs.Bool("reset-password", false, "delete the Web UI admin password so AGENTLOG_ADMIN_PASSWORD applies again, then exit")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	if *showVersion {
		fmt.Fprintf(stdout, "agentlog-server %s (commit %s)\n", version, commit)
		return 0
	}
	if *healthcheck {
		return runHealthcheck(ctx, envOr(getenv, "AGENTLOG_LISTEN_ADDR", defaultListenAddr), stderr)
	}

	cfg, err := loadConfig(getenv)
	if err != nil {
		fmt.Fprintln(stderr, "config:", err)
		return 2
	}
	logBuf := server.NewLogBuffer(1000)
	log, err := newLogger(stderr, cfg.LogFormat, cfg.LogLevel, logBuf)
	if err != nil {
		fmt.Fprintln(stderr, "config:", err)
		return 2
	}
	slog.SetDefault(log)

	if *backup != "" {
		if err := runBackup(ctx, cfg, *backup, stdout); err != nil {
			fmt.Fprintln(stderr, "backup:", err)
			return 1
		}
		return 0
	}
	if *resetPassword {
		if err := runResetPassword(ctx, cfg, stdout); err != nil {
			fmt.Fprintln(stderr, "reset-password:", err)
			return 1
		}
		return 0
	}
	if err := serve(ctx, cfg, log, logBuf); err != nil {
		log.Error("fatal", "err", err)
		return 1
	}
	return 0
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
