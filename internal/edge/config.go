// Package edge implements the local collector: configuration, SQLite
// checkpoint/outbox, the ingest HTTP client and the scan/flush loop.
package edge

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Config is the edge collector configuration (~/.config/agentlog/config.json).
type Config struct {
	ServerURL        string              `json:"server_url,omitempty"`
	CollectorID      string              `json:"collector_id,omitempty"`
	Token            string              `json:"token,omitempty"`
	AllowInsecure    bool                `json:"allow_insecure,omitempty"`
	Paused           bool                `json:"paused,omitempty"`
	IncludeSnippets  bool                `json:"include_snippets,omitempty"`
	ExcludedProjects []string            `json:"excluded_projects,omitempty"`
	RuntimePaths     map[string][]string `json:"runtime_paths,omitempty"`

	// DBPath overrides the outbox location (~/.local/share/agentlog/edge.db).
	DBPath string `json:"db_path,omitempty"`
	// ScanIntervalSec defaults to 300; HeartbeatIntervalSec defaults to 60.
	ScanIntervalSec      int `json:"scan_interval_sec,omitempty"`
	HeartbeatIntervalSec int `json:"heartbeat_interval_sec,omitempty"`

	path string
}

// DefaultConfigPath returns ~/.config/agentlog/config.json (honoring XDG_CONFIG_HOME).
func DefaultConfigPath() string {
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "agentlog", "config.json")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "agentlog", "config.json")
}

// DefaultDBPath returns ~/.local/share/agentlog/edge.db (honoring XDG_DATA_HOME).
func DefaultDBPath() string {
	if x := os.Getenv("XDG_DATA_HOME"); x != "" {
		return filepath.Join(x, "agentlog", "edge.db")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "agentlog", "edge.db")
}

// LoadConfig reads the config at path ("" = default). A missing file yields defaults.
func LoadConfig(path string) (*Config, error) {
	if path == "" {
		path = DefaultConfigPath()
	}
	cfg := &Config{path: path}
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return cfg, nil
		}
		return nil, fmt.Errorf("read config: %w", err)
	}
	if len(strings.TrimSpace(string(b))) > 0 {
		if err := json.Unmarshal(b, cfg); err != nil {
			return nil, fmt.Errorf("parse config %s: %w", path, err)
		}
	}
	cfg.path = path
	return cfg, nil
}

// Path returns the file this config is loaded from / saved to.
func (c *Config) Path() string { return c.path }

// SetPath changes where Save writes.
func (c *Config) SetPath(p string) { c.path = p }

// Save writes the config atomically with 0600 permissions (it holds the bearer token).
func (c *Config) Save() error {
	if c.path == "" {
		c.path = DefaultConfigPath()
	}
	if err := os.MkdirAll(filepath.Dir(c.path), 0o700); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(c.path), ".config-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, c.path)
}

// ResolvedDBPath returns the outbox path.
func (c *Config) ResolvedDBPath() string {
	if c.DBPath != "" {
		return c.DBPath
	}
	return DefaultDBPath()
}

// ScanInterval returns the scan interval in seconds.
func (c *Config) ScanInterval() int {
	if c.ScanIntervalSec > 0 {
		return c.ScanIntervalSec
	}
	return 300
}

// HeartbeatInterval returns the heartbeat interval in seconds.
func (c *Config) HeartbeatInterval() int {
	if c.HeartbeatIntervalSec > 0 {
		return c.HeartbeatIntervalSec
	}
	return 60
}

// Paired reports whether the collector has credentials.
func (c *Config) Paired() bool {
	return c.ServerURL != "" && c.Token != ""
}

// IsExcluded reports whether a project name is excluded (case-insensitive, glob allowed).
func (c *Config) IsExcluded(project string) bool {
	if project == "" {
		return false
	}
	p := strings.ToLower(project)
	for _, ex := range c.ExcludedProjects {
		ex = strings.ToLower(strings.TrimSpace(ex))
		if ex == "" {
			continue
		}
		if ex == p {
			return true
		}
		if base := strings.ToLower(filepath.Base(ex)); base == p {
			return true
		}
		if ok, _ := filepath.Match(ex, p); ok {
			return true
		}
	}
	return false
}
