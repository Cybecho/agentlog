// Command agentlog is the AgentLog edge collector CLI.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/Cybecho/agentlog/internal/adapters"
	"github.com/Cybecho/agentlog/internal/edge"
	"github.com/Cybecho/agentlog/pkg/protocol"
)

// Injected at build time via -ldflags "-X main.version=... -X main.commit=...".
var (
	version = "0.1.0-dev"
	commit  = "none"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// homeOverride lets tests isolate the home directory scanned by adapters.
var homeOverride = ""

func usage(w io.Writer) {
	fmt.Fprint(w, `agentlog - AgentLog edge collector

Usage:
  agentlog pair <server-url> <code> [--allow-insecure] [--config <path>]
  agentlog scan [--once] [--full] [--since YYYY-MM-DD] [--dry-run] [--allow-insecure] [--config <path>]
  agentlog doctor [--config <path>]
  agentlog preview [--agent <name>] [--limit N] [--config <path>]
  agentlog status [--config <path>]
  agentlog pause | resume [--config <path>]
  agentlog version
`)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	cmd, rest := args[0], args[1:]
	var err error
	switch cmd {
	case "pair":
		err = cmdPair(ctx, rest, stdout)
	case "scan":
		err = cmdScan(ctx, rest, stdout, stderr)
	case "doctor":
		err = cmdDoctor(ctx, rest, stdout)
	case "preview":
		err = cmdPreview(ctx, rest, stdout)
	case "status":
		err = cmdStatus(ctx, rest, stdout)
	case "pause", "resume":
		err = cmdPause(rest, cmd == "pause", stdout)
	case "version", "--version", "-v":
		fmt.Fprintf(stdout, "agentlog %s (commit %s, schema %s)\n", version, commit, protocol.SchemaVersion)
	case "help", "-h", "--help":
		usage(stdout)
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n", cmd)
		usage(stderr)
		return 2
	}
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(stderr, "agentlog %s: %v\n", cmd, err)
		var ue usageError
		if errors.As(err, &ue) {
			return 2
		}
		return 1
	}
	return 0
}

type usageError struct{ msg string }

func (u usageError) Error() string { return u.msg }

// parseInterspersed parses flags that may appear before, between or after positionals.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		if args[0] == "--" {
			return append(pos, args[1:]...), nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

func newFlags(name string) (*flag.FlagSet, *string) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	cfgPath := fs.String("config", "", "config file path (default ~/.config/agentlog/config.json)")
	return fs, cfgPath
}

func cmdPair(ctx context.Context, args []string, stdout io.Writer) error {
	fs, cfgPath := newFlags("pair")
	insecure := fs.Bool("allow-insecure", false, "allow plain http to non-private hosts")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return usageError{err.Error()}
	}
	if len(pos) != 2 {
		return usageError{"usage: agentlog pair <server-url> <code> [--allow-insecure] [--config <path>]"}
	}
	cfg, err := edge.LoadConfig(*cfgPath)
	if err != nil {
		return err
	}
	allow := *insecure || cfg.AllowInsecure
	u, err := edge.ValidateServerURL(pos[0], allow)
	if err != nil {
		return err
	}
	client := &edge.Client{AllowInsecure: allow, Version: version}
	pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := client.Pair(pctx, u.String(), pos[1])
	if err != nil {
		return err
	}
	cfg.ServerURL, cfg.CollectorID, cfg.Token, cfg.AllowInsecure = u.String(), resp.CollectorID, resp.Token, allow
	if err := cfg.Save(); err != nil {
		return err
	}
	status := resp.Status
	if status == "" {
		status = protocol.CollectorStatusPending
		if resp.Approved {
			status = protocol.CollectorStatusOnline
		}
	}
	fmt.Fprintf(stdout, "paired with %s as %s (status: %s)\nconfig saved to %s\n", u.String(), resp.CollectorID, status, cfg.Path())
	if !resp.Approved {
		fmt.Fprintln(stdout, "approve this collector in the web UI, then run: agentlog scan")
	}
	return nil
}

func cmdScan(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs, cfgPath := newFlags("scan")
	once := fs.Bool("once", false, "scan and send once, then exit")
	full := fs.Bool("full", false, "rescan all history")
	since := fs.String("since", "", "rescan since local date YYYY-MM-DD")
	dry := fs.Bool("dry-run", false, "parse and report without touching the outbox or network")
	insecure := fs.Bool("allow-insecure", false, "allow plain http to non-private hosts")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return usageError{err.Error()}
	}
	if len(pos) != 0 {
		return usageError{"scan does not accept positional arguments"}
	}
	if *full && *since != "" {
		return usageError{"--full and --since cannot be used together"}
	}
	opt := edge.ScanOptions{Full: *full, Progress: stdout}
	if *since != "" {
		date, err := time.ParseInLocation("2006-01-02", *since, time.Local)
		if err != nil || date.Format("2006-01-02") != *since {
			return usageError{"invalid --since date; expected YYYY-MM-DD"}
		}
		opt.SinceTS = date.Unix()
		if opt.SinceTS <= 0 {
			return usageError{"--since date must be after 1970-01-01 UTC"}
		}
	}
	cfg, err := edge.LoadConfig(*cfgPath)
	if err != nil {
		return err
	}
	if *insecure {
		cfg.AllowInsecure = true
	}
	if *dry {
		sc := edge.NewScanner(cfg, nil, nil, version, homeOverride)
		rep, err := sc.ScanOnce(ctx, true, opt)
		if err != nil {
			return err
		}
		printReport(stdout, rep)
		return nil
	}
	store, err := edge.OpenStore(cfg.ResolvedDBPath())
	if err != nil {
		return err
	}
	defer store.Close()
	sc := edge.NewScanner(cfg, store, edge.NewClient(cfg, version), version, homeOverride)
	if !cfg.Paired() {
		fmt.Fprintln(stderr, "warning: not paired; data stays in the local outbox (run: agentlog pair <server-url> <code>)")
	}
	if *once {
		rep, err := sc.ScanOnce(ctx, false, opt)
		if err != nil {
			return err
		}
		printReport(stdout, rep)
		return nil
	}
	fmt.Fprintf(stdout, "agentlog %s scanning every %ds (heartbeat %ds); Ctrl-C to stop\n", version, cfg.ScanInterval(), cfg.HeartbeatInterval())
	return sc.Run(ctx, func(rep edge.Report, err error) {
		if err != nil {
			fmt.Fprintf(stderr, "%s scan error: %v\n", time.Now().Format(time.RFC3339), err)
			return
		}
		fmt.Fprintf(stdout, "%s sessions=%d events=%d enqueued=%d sent=%d pending=%d%s\n",
			time.Now().Format(time.RFC3339), rep.Sessions, rep.Events, rep.Enqueued, rep.Sent, rep.Pending, sendErrSuffix(rep))
	}, opt)
}

func sendErrSuffix(rep edge.Report) string {
	if rep.SendError == "" {
		return ""
	}
	return " send_error=" + rep.SendError
}

func printReport(w io.Writer, rep edge.Report) {
	if rep.Paused {
		fmt.Fprintf(w, "paused: collection skipped (outbox pending %d)%s\n", rep.Pending, sendErrSuffix(rep))
		return
	}
	printHealth(w, rep.Health)
	mode := ""
	if rep.DryRun {
		mode = " (dry-run: nothing enqueued or sent)"
	}
	fmt.Fprintf(w, "sessions=%d events=%d excluded=%d enqueued=%d sent=%d pending=%d%s%s\n",
		rep.Sessions, rep.Events, rep.Excluded, rep.Enqueued, rep.Sent, rep.Pending, sendErrSuffix(rep), mode)
}

func printHealth(w io.Writer, hs map[string]protocol.RuntimeHealth) {
	names := make([]string, 0, len(hs))
	for k := range hs {
		names = append(names, k)
	}
	sort.Strings(names)
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "RUNTIME\tINSTALLED\tMODE\tSESSIONS\tPARSE_ERRORS\tLAST_ERROR")
	for _, n := range names {
		h := hs[n]
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\t%s\n", n, yesNo(h.Installed), h.Mode, h.SessionCount, h.ParseErrors, adapters.TruncateRunes(h.LastError, 80))
	}
	tw.Flush()
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func cmdDoctor(ctx context.Context, args []string, stdout io.Writer) error {
	fs, cfgPath := newFlags("doctor")
	if _, err := parseInterspersed(fs, args); err != nil {
		return usageError{err.Error()}
	}
	cfg, err := edge.LoadConfig(*cfgPath)
	if err != nil {
		return err
	}
	z := adapters.NewSanitizer(homeDir())
	sc := edge.NewScanner(cfg, nil, nil, version, homeOverride)
	tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "RUNTIME\tINSTALLED\tMODE\tSESSIONS\tPARSED\tEVENTS\tPARSE_ERRORS\tPATHS")
	for _, a := range sc.Adapters {
		installed, paths, mode := a.Detect(ctx)
		res, err := a.Scan(ctx, 0)
		h := res.Health
		if err != nil {
			h.LastError = err.Error()
		}
		if h.Mode != "" {
			mode = h.Mode
		}
		shown := make([]string, 0, len(paths))
		for _, p := range paths {
			shown = append(shown, z.HomePath(p))
		}
		if len(shown) > 3 {
			shown = append(shown[:3], fmt.Sprintf("(+%d)", len(paths)-3))
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\t%d\t%d\t%s\n", a.Name(), yesNo(installed), mode, h.SessionCount, len(res.Sessions), len(res.Events), h.ParseErrors, strings.Join(shown, ", "))
		if h.LastError != "" {
			fmt.Fprintf(tw, "\t\t\t\t\t\t\tlast error: %s\n", adapters.TruncateRunes(h.LastError, 120))
		}
	}
	tw.Flush()
	fmt.Fprintf(stdout, "\nconfig: %s (paired: %s, paused: %s)\n", z.HomePath(cfg.Path()), yesNo(cfg.Paired()), yesNo(cfg.Paused))
	if cfg.ServerURL != "" {
		if _, err := edge.ValidateServerURL(cfg.ServerURL, cfg.AllowInsecure); err != nil {
			fmt.Fprintf(stdout, "server url problem: %v\n", err)
		}
	}
	return nil
}

func homeDir() string {
	if homeOverride != "" {
		return homeOverride
	}
	h, _ := os.UserHomeDir()
	return h
}

func cmdPreview(ctx context.Context, args []string, stdout io.Writer) error {
	fs, cfgPath := newFlags("preview")
	agent := fs.String("agent", "", "only this agent (claude, codex, hermes, antigravity, copilot, pi, omp)")
	limit := fs.Int("limit", 5, "max sessions to show")
	if _, err := parseInterspersed(fs, args); err != nil {
		return usageError{err.Error()}
	}
	cfg, err := edge.LoadConfig(*cfgPath)
	if err != nil {
		return err
	}
	sc := edge.NewScanner(cfg, nil, nil, version, homeOverride)
	if *agent != "" {
		var keep []adapters.Adapter
		for _, a := range sc.Adapters {
			if a.Name() == *agent {
				keep = append(keep, a)
			}
		}
		if len(keep) == 0 {
			return usageError{fmt.Sprintf("unknown agent %q", *agent)}
		}
		sc.Adapters = keep
	}
	c, err := sc.Collect(ctx, false)
	if err != nil {
		return err
	}
	edge.SortSessionsRecent(c.Sessions)
	if *limit > 0 && len(c.Sessions) > *limit {
		c.Sessions = c.Sessions[:*limit]
	}
	keepThreads := map[string]bool{}
	for _, s := range c.Sessions {
		keepThreads[s.Agent+"\x00"+s.ThreadID] = true
	}
	var events []protocol.UsageEvent
	for _, e := range c.Events {
		if keepThreads[e.Agent+"\x00"+e.ThreadID] {
			events = append(events, e)
		}
	}
	req := protocol.IngestRequest{Schema: protocol.SchemaVersion, Sessions: c.Sessions, Events: events}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(req)
}

func cmdStatus(ctx context.Context, args []string, stdout io.Writer) error {
	fs, cfgPath := newFlags("status")
	if _, err := parseInterspersed(fs, args); err != nil {
		return usageError{err.Error()}
	}
	cfg, err := edge.LoadConfig(*cfgPath)
	if err != nil {
		return err
	}
	pending := 0
	var st edge.Status
	if _, err := os.Stat(cfg.ResolvedDBPath()); err == nil {
		store, err := edge.OpenStore(cfg.ResolvedDBPath())
		if err != nil {
			return err
		}
		defer store.Close()
		pending, _ = store.PendingCount(ctx)
		st = edge.NewScanner(cfg, store, nil, version, homeOverride).LoadStatus(ctx)
	}
	conn := "unpaired"
	if cfg.Paired() {
		conn = "paired → " + cfg.ServerURL
	}
	state := "running"
	if cfg.Paused {
		state = "paused"
	}
	fmt.Fprintf(stdout, "agentlog %s  %s  collector=%s  state=%s  outbox=%d  last_scan=%s  last_ack=%s",
		version, conn, orDash(cfg.CollectorID), state, pending, fmtTS(st.LastScanAt), fmtTS(st.LastAckAt))
	if e := firstNonEmpty(st.LastSendError, st.LastError); e != "" {
		fmt.Fprintf(stdout, "  last_error=%q", e)
	}
	fmt.Fprintln(stdout)
	return nil
}

func cmdPause(args []string, pause bool, stdout io.Writer) error {
	fs, cfgPath := newFlags("pause")
	if _, err := parseInterspersed(fs, args); err != nil {
		return usageError{err.Error()}
	}
	cfg, err := edge.LoadConfig(*cfgPath)
	if err != nil {
		return err
	}
	cfg.Paused = pause
	if err := cfg.Save(); err != nil {
		return err
	}
	if pause {
		fmt.Fprintln(stdout, "collection paused (heartbeats continue with paused=true)")
	} else {
		fmt.Fprintln(stdout, "collection resumed")
	}
	return nil
}

func fmtTS(ts int64) string {
	if ts <= 0 {
		return "-"
	}
	return time.Unix(ts, 0).Format("2006-01-02 15:04:05")
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}
