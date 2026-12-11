package server

import (
	"log/slog"
	"net/http"
	"strings"
	"time"
)

type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(p)
	r.bytes += n
	return n, err
}

func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

func isStaticAssetPath(path string) bool {
	return path == "/app.css" || path == "/app.js" || path == "/favicon.ico"
}

// accessLogger emits structured slog access logs without secrets, cookies, or query strings.
func (s *Server) accessLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := s.now()
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		durMs := s.now().Sub(start).Milliseconds()
		if durMs < 0 {
			durMs = 0
		}
		path := r.URL.Path

		level := slog.LevelInfo
		switch {
		case r.Method == http.MethodGet && path == "/api/v1/logs":
			level = slog.LevelDebug
		case status >= 500:
			level = slog.LevelError
		case status >= 400:
			level = slog.LevelWarn
		case path == "/healthz" || isStaticAssetPath(path):
			level = slog.LevelDebug
		case !strings.HasPrefix(path, "/api/") && !strings.HasPrefix(path, "/install.") && path != "/":
			level = slog.LevelDebug
		}

		s.log.Log(r.Context(), level, "http.request",
			"method", r.Method,
			"path", path,
			"status", status,
			"bytes", rec.bytes,
			"duration_ms", durMs,
			"remote_ip", clientIP(r),
		)
	})
}

func durationMillis(since time.Time, now time.Time) int64 {
	d := now.Sub(since).Milliseconds()
	if d < 0 {
		return 0
	}
	return d
}
