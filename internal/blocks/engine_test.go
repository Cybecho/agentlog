package blocks

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Cybecho/agentlog/internal/store"
	"github.com/Cybecho/agentlog/pkg/protocol"
)

var kst = loadLocation("Asia/Seoul")

func ts(h, m int) int64 { return time.Date(2026, 12, 10, h, m, 0, 0, kst).Unix() }

func ev(thread, id string, at int64, in int64) protocol.UsageEvent {
	return protocol.UsageEvent{CollectorID: "c1", Agent: "claude", ThreadID: thread, SourceEventID: id,
		EventTS: at, Model: "m-" + thread, Tokens: protocol.TokenUsage{Input: in, Output: 1, CacheRead: 100}}
}

func sess(thread, parent string) protocol.SessionMeta {
	return protocol.SessionMeta{CollectorID: "c1", Agent: "claude", ThreadID: thread, ParentRef: parent}
}

func TestParentRollupAndIdleSplit(t *testing.T) {
	sessions := []protocol.SessionMeta{
		{CollectorID: "c1", Agent: "claude", ThreadID: "root", Project: "agentlog", Title: "T",
			Evidence: protocol.SessionEvidence{FilesTouched: []string{"b.go", "a.go"}, GitBranch: "main"}},
		{CollectorID: "c1", Agent: "claude", ThreadID: "child", ParentRef: "root", Gateway: "telegram",
			Evidence: protocol.SessionEvidence{FilesTouched: []string{"a.go", "c.go"}}},
		sess("grandchild", "child"),
	}
	e1 := ev("root", "1", ts(10, 0), 10)
	e1.Snippet = "s1"
	e2 := ev("child", "2", ts(10, 10), 20)
	e2.Snippet = "s1"
	e2.ToolCounts = map[string]int{"Edit": 3}
	e3 := ev("grandchild", "3", ts(10, 25), 30) // 15 min gap: not > 15 → same block
	e3.ErrorCount = 2
	e4 := ev("root", "4", ts(10, 41), 40) // 16 min gap → new block
	blocks := BuildBlocks(sessions, []protocol.UsageEvent{e4, e3, e1, e2}, 15, kst)
	if len(blocks) != 2 {
		t.Fatalf("want 2 blocks, got %d: %+v", len(blocks), blocks)
	}
	b := blocks[0]
	if b.RootThreadID != "root" || b.EventCount != 3 || b.StartTS != ts(10, 0) || b.DurationSec != 25*60 {
		t.Fatalf("block0=%+v", b)
	}
	if strings.Join(b.ChildThreadIDs, ",") != "child,grandchild" || strings.Join(b.Gateways, ",") != "telegram" {
		t.Fatalf("children=%v gateways=%v", b.ChildThreadIDs, b.Gateways)
	}
	if strings.Join(b.Models, ",") != "m-child,m-grandchild,m-root" {
		t.Fatalf("models=%v", b.Models)
	}
	if b.Tokens.Input != 60 || b.Tokens.CacheRead != 300 || b.Errors != 2 || b.Tools["Edit"] != 3 {
		t.Fatalf("aggregates=%+v", b)
	}
	if strings.Join(b.FilesTouched, ",") != "a.go,b.go,c.go" || b.GitBranch != "main" || b.Project != "agentlog" {
		t.Fatalf("evidence=%+v", b)
	}
	if len(b.Snippets) != 1 || b.BlockID != protocol.DeterministicBlockID("c1", "claude", "root", ts(10, 0)) {
		t.Fatalf("snippets=%v id=%s", b.Snippets, b.BlockID)
	}
	if len(b.EvidenceHash) != 64 || !strings.Contains(b.RuleSummary, "10:00~10:25") || !strings.Contains(b.RuleSummary, "작업 25분") {
		t.Fatalf("hash=%s summary=%s", b.EvidenceHash, b.RuleSummary)
	}
	// determinism
	again := BuildBlocks(sessions, []protocol.UsageEvent{e1, e2, e3, e4}, 15, kst)
	if again[0].EvidenceHash != b.EvidenceHash || again[1].BlockID != blocks[1].BlockID {
		t.Fatal("non-deterministic output")
	}
}

func TestRootResolutionCycleAndMissingParent(t *testing.T) {
	sessions := []protocol.SessionMeta{
		sess("a", "b"), sess("b", "c"), sess("c", "a"), // cycle
		sess("orphan", "not-arrived"),
		sess("kid", "orphan"),
	}
	events := []protocol.UsageEvent{
		ev("a", "1", ts(9, 0), 1), ev("b", "2", ts(9, 1), 1), ev("c", "3", ts(9, 2), 1),
		ev("kid", "4", ts(9, 0), 1), ev("orphan", "5", ts(9, 1), 1),
		ev("unknown", "6", ts(9, 0), 1),
	}
	blocks := BuildBlocks(sessions, events, 15, kst)
	roots := map[string]int{}
	for _, b := range blocks {
		roots[b.RootThreadID] = b.EventCount
	}
	if len(roots) != 3 || roots["a"] != 3 || roots["orphan"] != 2 || roots["unknown"] != 1 {
		t.Fatalf("roots=%v", roots)
	}
}

func TestAnomalies(t *testing.T) {
	mk := func(start, end int64, nc int64, errs int) protocol.WorkBlock {
		return protocol.WorkBlock{StartTS: start, EndTS: end, DurationSec: end - start,
			Tokens: protocol.TokenUsage{Input: nc}, Errors: errs}
	}
	blocks := []protocol.WorkBlock{
		mk(ts(1, 30), ts(2, 0), 10_000, 0),  // night 30m
		mk(ts(0, 30), ts(1, 20), 10_000, 0), // night 20m only
		mk(ts(9, 0), ts(13, 0), 10_000, 5),  // long + errors
		mk(ts(14, 0), ts(14, 5), 200_000, 0),
		mk(ts(15, 0), ts(15, 5), 40_000, 0), // > 3x median but below 50k min
	}
	DetectAnomalies(blocks, kst)
	codes := func(b protocol.WorkBlock) string {
		var c []string
		for _, a := range b.Anomalies {
			c = append(c, a.Code)
		}
		return strings.Join(c, ",")
	}
	want := []string{"night_long", "", "high_errors,long_session", "token_spike", ""}
	for i, w := range want {
		if got := codes(blocks[i]); got != w {
			t.Errorf("block %d: got %q want %q", i, got, w)
		}
	}
	// night window across midnight span (23:00 → 03:00 next day = 2h overlap)
	if sec := nightOverlapSec(ts(23, 0), ts(23, 0)+4*3600, kst); sec != 2*3600 {
		t.Fatalf("overlap=%d", sec)
	}
}

func TestEngineComputeWithCacheAndFilters(t *testing.T) {
	ctx := context.Background()
	repo, err := store.OpenSQLite(ctx, filepath.Join(t.TempDir(), "b.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	if err := repo.CreatePairingCode(ctx, "111111", 1<<40); err != nil {
		t.Fatal(err)
	}
	if err := repo.RegisterCollectorWithCode(ctx, "111111", 1, store.Collector{ID: "c1", Hostname: "box", Color: "#abcdef", TokenHash: "h"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := repo.UpsertSessions(ctx, "c1", []protocol.SessionMeta{
		{Agent: "claude", ThreadID: "root", Project: "alpha"},
		{Agent: "codex", ThreadID: "x", Project: "beta"},
	}); err != nil {
		t.Fatal(err)
	}
	evs := []protocol.UsageEvent{ev("root", "1", ts(10, 0), 5), ev("root", "2", ts(10, 5), 5)}
	cx := ev("x", "3", ts(11, 0), 7)
	cx.Agent = "codex"
	evs = append(evs, cx)
	if _, err := repo.UpsertEvents(ctx, "c1", evs); err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(repo)
	q := Query{FromTS: ts(0, 0), ToTS: ts(23, 59)}
	resp, err := eng.Compute(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Blocks) != 2 || resp.IdleGapMin != 15 || resp.Timezone != "Asia/Seoul" {
		t.Fatalf("resp=%+v", resp)
	}
	if resp.TotalTokens.Input != 17 || resp.TokensByAgent["codex"].Input != 7 {
		t.Fatalf("tokens=%+v", resp.TokensByAgent)
	}
	b0 := resp.Blocks[0]
	if b0.CollectorName != "box" || b0.CollectorColor != "#abcdef" || b0.LLMStatus != protocol.LLMStatusNone {
		t.Fatalf("b0=%+v", b0)
	}

	// cache hit
	_ = repo.UpsertBlockSummary(ctx, store.BlockSummary{BlockID: b0.BlockID, EvidenceHash: b0.EvidenceHash,
		LLMSummary: "요약", Status: protocol.LLMStatusDone})
	// stale cache for other block
	_ = repo.UpsertBlockSummary(ctx, store.BlockSummary{BlockID: resp.Blocks[1].BlockID, EvidenceHash: "old",
		LLMSummary: "old", Status: protocol.LLMStatusDone})
	resp, _ = eng.Compute(ctx, q)
	if resp.Blocks[0].LLMSummary != "요약" || resp.Blocks[0].LLMStatus != "done" {
		t.Fatalf("cache miss: %+v", resp.Blocks[0])
	}
	if resp.Blocks[1].LLMSummary != "" || resp.Blocks[1].LLMStatus != "none" {
		t.Fatalf("stale cache used: %+v", resp.Blocks[1])
	}

	q.Project = "BETA"
	resp, _ = eng.Compute(ctx, q)
	if len(resp.Blocks) != 1 || resp.Blocks[0].Agent != "codex" {
		t.Fatalf("project filter: %+v", resp.Blocks)
	}
	q.Project, q.Q = "", "요약"
	resp, _ = eng.Compute(ctx, q)
	if len(resp.Blocks) != 1 || resp.Blocks[0].Agent != "claude" {
		t.Fatalf("q filter: %+v", resp.Blocks)
	}
	q.Q, q.Agent = "", "codex"
	resp, _ = eng.Compute(ctx, q)
	if len(resp.Blocks) != 1 {
		t.Fatalf("agent filter: %+v", resp.Blocks)
	}

	found, err := eng.FindBlock(ctx, b0.BlockID, 15, "", time.Unix(ts(12, 0), 0))
	if err != nil || found.BlockID != b0.BlockID {
		t.Fatalf("find: %v", err)
	}
	if _, err := eng.FindBlock(ctx, "blk_nope", 15, "", time.Unix(ts(12, 0), 0)); err != ErrBlockNotFound {
		t.Fatalf("find missing: %v", err)
	}
}
