package edge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/Cybecho/agentlog/internal/adapters"
	"github.com/Cybecho/agentlog/pkg/protocol"
)

// API paths on the central server.
const (
	PathIngest       = "/api/v1/ingest"
	PathPairRegister = "/api/v1/pairing/register"
)

// Client talks to the central AgentLog server.
type Client struct {
	BaseURL       string
	Token         string
	AllowInsecure bool
	Version       string
	HTTP          *http.Client
}

// NewClient builds a client from config.
func NewClient(cfg *Config, version string) *Client {
	return &Client{
		BaseURL:       cfg.ServerURL,
		Token:         cfg.Token,
		AllowInsecure: cfg.AllowInsecure,
		Version:       version,
		HTTP:          &http.Client{Timeout: 30 * time.Second},
	}
}

var privatePrefixes = []netip.Prefix{
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("100.64.0.0/10"), // CGNAT (e.g. Tailscale)
	netip.MustParsePrefix("::1/128"),
}

// IsPrivateHost reports whether host is loopback, RFC1918 or CGNAT.
func IsPrivateHost(host string) bool {
	host = strings.Trim(strings.ToLower(host), "[]")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	for _, p := range privatePrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// ValidateServerURL enforces HTTPS unless allowInsecure is set or the host is private.
func ValidateServerURL(raw string, allowInsecure bool) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("invalid server url: %w", err)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("invalid server url %q: missing host", raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !allowInsecure && !IsPrivateHost(u.Hostname()) {
			return nil, fmt.Errorf("refusing plain http to non-private host %q (use https or --allow-insecure)", u.Hostname())
		}
	default:
		return nil, fmt.Errorf("unsupported scheme %q (want https)", u.Scheme)
	}
	if u.User != nil {
		return nil, fmt.Errorf("server url must not contain credentials")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawQuery, u.Fragment = "", ""
	return u, nil
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (c *Client) postJSON(ctx context.Context, base, path, token string, in, out any) error {
	u, err := ValidateServerURL(base, c.AllowInsecure)
	if err != nil {
		return err
	}
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String()+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "agentlog-edge/"+c.Version)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return fmt.Errorf("post %s: %w", path, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &HTTPError{Status: resp.StatusCode, Body: adapters.TruncateRunes(adapters.Redact(strings.TrimSpace(string(data))), 300)}
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("decode %s response: %w", path, err)
		}
	}
	return nil
}

// HTTPError is a non-2xx server response.
type HTTPError struct {
	Status int
	Body   string
}

func (e *HTTPError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("server returned HTTP %d", e.Status)
	}
	return fmt.Sprintf("server returned HTTP %d: %s", e.Status, e.Body)
}

// Pair registers this machine with a pairing code and returns the issued credentials.
func (c *Client) Pair(ctx context.Context, serverURL, code string) (protocol.PairRegisterResponse, error) {
	var out protocol.PairRegisterResponse
	code = strings.TrimSpace(code)
	if code == "" {
		return out, fmt.Errorf("pairing code is required")
	}
	host, _ := os.Hostname()
	req := protocol.PairRegisterRequest{Code: code, Hostname: host, OS: runtime.GOOS, Arch: runtime.GOARCH, CollectorVersion: c.Version}
	if err := c.postJSON(ctx, serverURL, PathPairRegister, "", req, &out); err != nil {
		return out, err
	}
	if out.Token == "" || out.CollectorID == "" {
		return out, fmt.Errorf("pairing response missing collector_id/token")
	}
	return out, nil
}

// SendIngest posts one ingest request; only a 2xx with ok=true counts as ACK.
func (c *Client) SendIngest(ctx context.Context, req protocol.IngestRequest) (protocol.IngestResponse, error) {
	var out protocol.IngestResponse
	if c.BaseURL == "" || c.Token == "" {
		return out, fmt.Errorf("collector is not paired (run: agentlog pair <server-url> <code>)")
	}
	if req.Schema == "" {
		req.Schema = protocol.SchemaVersion
	}
	if err := c.postJSON(ctx, c.BaseURL, PathIngest, c.Token, req, &out); err != nil {
		return out, err
	}
	if !out.OK {
		return out, fmt.Errorf("server did not acknowledge ingest")
	}
	return out, nil
}
