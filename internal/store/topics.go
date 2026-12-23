package store

import (
	"context"
	"database/sql"
	"errors"
)

// RequestLabel is the LLM reading of one distinct first request, keyed by a
// hash of its text (see keywords.Candidate). Label is the free-form subject;
// topic_members maps it to one of the area's topics.
type RequestLabel struct {
	Key       string
	Area      string
	Kind      string
	Mood      string
	Label     string
	Model     string
	UpdatedAt int64
}

// TopicGroup is one named topic of an area.
type TopicGroup struct {
	Area   string
	Topic  string
	Detail string
}

// TopicMember maps a free-form label to a topic of the same area. An empty
// Topic records that no topic fits.
type TopicMember struct {
	Area  string
	Label string
	Topic string
}

func (s *SQLiteStore) ListRequestLabels(ctx context.Context) ([]RequestLabel, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT req_key, area, kind, mood, label, model, updated_at FROM request_labels`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RequestLabel
	for rows.Next() {
		var l RequestLabel
		if err := rows.Scan(&l.Key, &l.Area, &l.Kind, &l.Mood, &l.Label, &l.Model, &l.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) UpsertRequestLabels(ctx context.Context, labels []RequestLabel) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		for _, l := range labels {
			if _, err := tx.ExecContext(ctx, `INSERT INTO request_labels(req_key, area, kind, mood, label, model, updated_at) VALUES (?,?,?,?,?,?,?)
				ON CONFLICT(req_key) DO UPDATE SET area=excluded.area, kind=excluded.kind, mood=excluded.mood,
				label=excluded.label, model=excluded.model, updated_at=excluded.updated_at`,
				l.Key, l.Area, l.Kind, l.Mood, l.Label, l.Model, l.UpdatedAt); err != nil {
				return err
			}
		}
		return nil
	})
}

// ListTopics returns every topic group and label mapping.
func (s *SQLiteStore) ListTopics(ctx context.Context) ([]TopicGroup, []TopicMember, error) {
	var groups []TopicGroup
	rows, err := s.db.QueryContext(ctx, `SELECT area, topic, detail FROM topic_groups ORDER BY area, topic`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var g TopicGroup
		if err := rows.Scan(&g.Area, &g.Topic, &g.Detail); err != nil {
			return nil, nil, err
		}
		groups = append(groups, g)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	var members []TopicMember
	mrows, err := s.db.QueryContext(ctx, `SELECT area, label, topic FROM topic_members`)
	if err != nil {
		return nil, nil, err
	}
	defer mrows.Close()
	for mrows.Next() {
		var m TopicMember
		if err := mrows.Scan(&m.Area, &m.Label, &m.Topic); err != nil {
			return nil, nil, err
		}
		members = append(members, m)
	}
	return groups, members, mrows.Err()
}

func (s *SQLiteStore) SaveTopics(ctx context.Context, groups []TopicGroup, members []TopicMember) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		for _, g := range groups {
			if _, err := tx.ExecContext(ctx, `INSERT INTO topic_groups(area, topic, detail) VALUES (?,?,?)
				ON CONFLICT(area, topic) DO UPDATE SET detail=excluded.detail`, g.Area, g.Topic, g.Detail); err != nil {
				return err
			}
		}
		for _, m := range members {
			if _, err := tx.ExecContext(ctx, `INSERT INTO topic_members(area, label, topic) VALUES (?,?,?)
				ON CONFLICT(area, label) DO UPDATE SET topic=excluded.topic`, m.Area, m.Label, m.Topic); err != nil {
				return err
			}
		}
		return nil
	})
}

// ResetTopics forgets the grouping; request labels are kept, so topics can
// be rebuilt without reading the requests again. Cached stories name the old
// topics and go too.
func (s *SQLiteStore) ResetTopics(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM topic_members; DELETE FROM topic_groups; DELETE FROM insight_stories;`)
	return err
}

// GetInsightStory returns a cached story body or ErrNotFound.
func (s *SQLiteStore) GetInsightStory(ctx context.Context, key string) (string, error) {
	var body string
	err := s.db.QueryRowContext(ctx, `SELECT body FROM insight_stories WHERE cache_key = ?`, key).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return body, err
}

// SaveInsightStory stores a story and drops ones older than 60 days.
func (s *SQLiteStore) SaveInsightStory(ctx context.Context, key, body string, now int64) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM insight_stories WHERE created_at < ?`, now-60*86400); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO insight_stories(cache_key, body, created_at) VALUES (?,?,?)
		ON CONFLICT(cache_key) DO UPDATE SET body=excluded.body, created_at=excluded.created_at`, key, body, now)
	return err
}
