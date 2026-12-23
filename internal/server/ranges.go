package server

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Range handling shared by every read API.
//
// There is no maximum range: any span may be requested. The explicit
// all-time option is spelled "all":
//   - days=all   → from the local midnight of the earliest recorded event
//     through the end of today (metrics, views, search).
//   - from=all   → from the local midnight of the earliest recorded event
//     (wherever from is accepted: blocks, metrics, views, export, LLM batch/ask).
//   - months=all → activity calendar from the month of the earliest event.
//
// With no recorded data, "all" resolves to today only.
const (
	allRangeToken = "all"
	// maxRangeDays only guards date arithmetic against absurd inputs
	// (100 years); it is not a product limit.
	maxRangeDays   = 36_500
	maxRangeMonths = 1_200

	// Metrics trend buckets.
	bucketAuto  = "auto"
	bucketDay   = "day"
	bucketWeek  = "week"
	bucketMonth = "month"
	// Auto bucketing keeps daily_trend at roughly 180 points or fewer.
	autoDayMaxDays  = 180
	autoWeekMaxDays = 1096 // ~3 years of weekly points (≤157)
	// maxTrendPoints bounds an explicitly requested fine bucket.
	maxTrendPoints = 4000
)

func isAllToken(v string) bool { return strings.EqualFold(strings.TrimSpace(v), allRangeToken) }

// parseDaysParam parses a "days" query value: a positive integer or "all".
// Empty returns def.
func parseDaysParam(v string, def int64) (days int64, all bool, err error) {
	v = strings.TrimSpace(v)
	switch {
	case v == "":
		return def, false, nil
	case isAllToken(v):
		return 0, true, nil
	}
	n, perr := parseInt64(v)
	if perr != nil || n < 1 || n > maxRangeDays {
		return 0, false, errBadRequest(`days must be a positive integer or "all"`)
	}
	return n, false, nil
}

func localMidnight(t time.Time, loc *time.Location) time.Time {
	l := t.In(loc)
	return time.Date(l.Year(), l.Month(), l.Day(), 0, 0, 0, 0, loc)
}

// dataStart returns the local midnight of the earliest recorded event, or
// ok=false when there is no data. The lookup is an index-backed MIN, cheap
// enough to run before the response cache.
func (sv *service) dataStart(ctx context.Context, loc *time.Location) (int64, bool, error) {
	first, err := sv.repo.EarliestEventTS(ctx)
	if err != nil {
		return 0, false, err
	}
	if first <= 0 {
		return 0, false, nil
	}
	return localMidnight(time.Unix(first, 0), loc).Unix(), true, nil
}

// allTimeFrom is the start of an all-time range: the earliest data day, or
// today's midnight when nothing is recorded yet.
func (sv *service) allTimeFrom(ctx context.Context, loc *time.Location) (int64, error) {
	start, ok, err := sv.dataStart(ctx, loc)
	if err != nil {
		return 0, err
	}
	today := localMidnight(sv.now(), loc).Unix()
	if !ok || start > today {
		return today, nil
	}
	return start, nil
}

// daysRange resolves days (or all) into [from, to) ending at the end of today.
func (sv *service) daysRange(ctx context.Context, days int64, all bool, loc *time.Location) (int64, int64, error) {
	today := localMidnight(sv.now(), loc)
	to := today.AddDate(0, 0, 1).Unix()
	if all {
		from, err := sv.allTimeFrom(ctx, loc)
		return from, to, err
	}
	return today.AddDate(0, 0, 1-int(days)).Unix(), to, nil
}

// expandFrom rewrites from=all into the epoch seconds of the all-time start
// so the regular time parsers can handle it.
func (sv *service) expandFrom(ctx context.Context, from string, loc *time.Location) (string, error) {
	if !isAllToken(from) {
		return from, nil
	}
	f, err := sv.allTimeFrom(ctx, loc)
	if err != nil {
		return "", err
	}
	return strconv.FormatInt(f, 10), nil
}

// calendarDays counts the local calendar days touched by [from, to).
func calendarDays(from, to int64, loc *time.Location) int {
	if to <= from {
		return 0
	}
	f := localMidnight(time.Unix(from, 0), loc)
	l := localMidnight(time.Unix(to-1, 0), loc)
	fd := time.Date(f.Year(), f.Month(), f.Day(), 0, 0, 0, 0, time.UTC)
	ld := time.Date(l.Year(), l.Month(), l.Day(), 0, 0, 0, 0, time.UTC)
	return int(ld.Sub(fd)/(24*time.Hour)) + 1
}

// resolveBucket picks the trend bucket for a range of the given calendar days.
func resolveBucket(param string, days int) (string, error) {
	switch b := strings.ToLower(strings.TrimSpace(param)); b {
	case "", bucketAuto:
		switch {
		case days <= autoDayMaxDays:
			return bucketDay, nil
		case days <= autoWeekMaxDays:
			return bucketWeek, nil
		default:
			return bucketMonth, nil
		}
	case bucketDay, bucketWeek, bucketMonth:
		points := days
		if b == bucketWeek {
			points = days/7 + 2
		} else if b == bucketMonth {
			points = days/28 + 2
		}
		if points > maxTrendPoints {
			return "", errBadRequest(fmt.Sprintf("bucket=%s would produce more than %d points; use a coarser bucket", b, maxTrendPoints))
		}
		return b, nil
	default:
		return "", errBadRequest("bucket must be auto, day, week or month")
	}
}

// bucketStart returns the natural start (local midnight) of the bucket that
// contains day. Weeks start on Monday.
func bucketStart(day time.Time, bucket string) time.Time {
	switch bucket {
	case bucketWeek:
		offset := (int(day.Weekday()) + 6) % 7 // Monday=0
		return day.AddDate(0, 0, -offset)
	case bucketMonth:
		return time.Date(day.Year(), day.Month(), 1, 0, 0, 0, 0, day.Location())
	default:
		return day
	}
}
