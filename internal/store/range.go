package store

import (
	"context"
	"database/sql"
)

// earliestEventSQL must stay a bare MIN() so SQLite answers it from the
// event_ts index in O(log n) instead of scanning usage_events.
const earliestEventSQL = `SELECT MIN(event_ts) FROM usage_events`

// EarliestEventTS returns the timestamp of the earliest recorded usage event
// (epoch seconds), or 0 when there is no data. It backs the "all time"
// range option of the read APIs.
func (s *SQLiteStore) EarliestEventTS(ctx context.Context) (int64, error) {
	var ts sql.NullInt64
	if err := s.db.QueryRowContext(ctx, earliestEventSQL).Scan(&ts); err != nil {
		return 0, err
	}
	return ts.Int64, nil
}
