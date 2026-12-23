package store

import (
	"context"
	"strings"
	"testing"

	"github.com/Cybecho/agentlog/pkg/protocol"
)

func TestEarliestEventTS(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	if ts, err := s.EarliestEventTS(ctx); err != nil || ts != 0 {
		t.Fatalf("empty: ts=%d err=%v", ts, err)
	}
	registerTest(t, s, "c1", "tok")
	if _, err := s.UpsertEvents(ctx, "c1", []protocol.UsageEvent{
		{Agent: "claude", ThreadID: "t", SourceEventID: "a", EventTS: 500},
		{Agent: "claude", ThreadID: "t", SourceEventID: "b", EventTS: 120},
		{Agent: "codex", ThreadID: "u", SourceEventID: "c", EventTS: 900},
	}); err != nil {
		t.Fatal(err)
	}
	if ts, err := s.EarliestEventTS(ctx); err != nil || ts != 120 {
		t.Fatalf("ts=%d err=%v", ts, err)
	}
	// The lookup must be index-backed, not a table scan.
	rows, err := s.db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+earliestEventSQL)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if p := strings.Join(plan, "; "); !strings.Contains(p, "INDEX") || strings.HasPrefix(p, "SCAN usage_events") {
		t.Fatalf("EarliestEventTS is not index-backed: %s", p)
	}
}
