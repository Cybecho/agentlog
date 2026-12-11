package protocol

import "testing"

func TestTokenUsageTotals(t *testing.T) {
	u := TokenUsage{Input: 100, Output: 50, CacheRead: 1000, CacheWrite: 200, Reasoning: 25}
	if got := u.NonCacheTotal(); got != 175 {
		t.Fatalf("NonCacheTotal = %d, want 175", got)
	}
	if got := u.Total(); got != 1375 {
		t.Fatalf("Total = %d, want 1375", got)
	}
	u.Add(TokenUsage{Input: 10, Output: 5})
	if u.Input != 110 || u.Output != 55 {
		t.Fatalf("Add failed: %+v", u)
	}
}

func TestValidationAndBlockID(t *testing.T) {
	if err := (SessionMeta{Agent: AgentClaude, ThreadID: "t1", SourceSeq: 1}).Validate(); err != nil {
		t.Fatalf("expected valid SessionMeta, got %v", err)
	}
	if err := (SessionMeta{Agent: AgentClaude}).Validate(); err == nil {
		t.Fatalf("expected error for missing ThreadID")
	}
	if err := (UsageEvent{Agent: AgentCodex, ThreadID: "t1", SourceEventID: "e1", EventTS: 1700000000}).Validate(); err != nil {
		t.Fatalf("expected valid UsageEvent, got %v", err)
	}
	if err := (UsageEvent{Agent: AgentCodex, ThreadID: "t1", SourceEventID: "e1", EventTS: 0}).Validate(); err == nil {
		t.Fatalf("expected error for zero EventTS")
	}
	id1 := DeterministicBlockID("c1", AgentClaude, "root-1", 1700000000)
	id2 := DeterministicBlockID("c1", AgentClaude, "root-1", 1700000000)
	if id1 != id2 || len(id1) < 10 {
		t.Fatalf("unexpected block IDs: %q vs %q", id1, id2)
	}
}
