package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestTopicStorage(t *testing.T) {
	ctx := context.Background()
	s, err := OpenSQLite(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.UpsertRequestLabels(ctx, []RequestLabel{{Key: "k", Area: "dev", Label: "a"}, {Key: "k2", Area: "dev", Label: "b"}}))
	must(s.UpsertRequestLabels(ctx, []RequestLabel{{Key: "k", Area: "life", Label: "c", Mood: "calm"}}))
	ls, err := s.ListRequestLabels(ctx)
	must(err)
	if len(ls) != 2 {
		t.Fatalf("labels=%+v", ls)
	}
	must(s.SaveTopics(ctx, []TopicGroup{{"dev", "웹", "old"}}, []TopicMember{{"dev", "b", ""}}))
	must(s.SaveTopics(ctx, []TopicGroup{{"dev", "웹", "new"}}, []TopicMember{{"dev", "b", "웹"}}))
	g, m, err := s.ListTopics(ctx)
	must(err)
	if len(g) != 1 || g[0].Detail != "new" || len(m) != 1 || m[0].Topic != "웹" {
		t.Fatalf("groups=%+v members=%+v", g, m)
	}
	must(s.ResetTopics(ctx))
	g, m, err = s.ListTopics(ctx)
	must(err)
	if ls, _ = s.ListRequestLabels(ctx); len(g) != 0 || len(m) != 0 || len(ls) != 2 {
		t.Fatalf("after reset: groups=%d members=%d labels=%d", len(g), len(m), len(ls))
	}

	const day = 86400
	must(s.SaveInsightStory(ctx, "a", "one", 100*day))
	must(s.SaveInsightStory(ctx, "a", "two", 101*day))
	if b, err := s.GetInsightStory(ctx, "a"); err != nil || b != "two" {
		t.Fatalf("story=%q err=%v", b, err)
	}
	must(s.SaveInsightStory(ctx, "b", "x", 200*day))
	if _, err := s.GetInsightStory(ctx, "a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old story kept: %v", err)
	}
}
