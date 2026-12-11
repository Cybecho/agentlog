package blocks

import (
	"fmt"
	"sort"
	"time"

	"github.com/Cybecho/agentlog/pkg/protocol"
)

// DetectAnomalies attaches rule-based anomaly flags to every block.
// night_long is evaluated in seoul (Asia/Seoul). token_spike compares each
// block's non-cache tokens against the median of all blocks in the set
// (falling back to the mean when the median is zero).
func DetectAnomalies(blocks []protocol.WorkBlock, seoul *time.Location) {
	if seoul == nil {
		seoul = loadLocation(DefaultTimezone)
	}
	median, mean := tokenBaseline(blocks)
	baseline := median
	if baseline <= 0 {
		baseline = mean
	}
	for i := range blocks {
		b := &blocks[i]
		b.Anomalies = nil
		if sec := nightOverlapSec(b.StartTS, b.EndTS, seoul); sec >= nightMinActiveSec {
			b.Anomalies = append(b.Anomalies, protocol.AnomalyFlag{
				Code:    AnomalyNightLong,
				Label:   "심야 장시간 작업",
				Details: fmt.Sprintf("01:00~06:00(KST) 구간 %s 활동", humanDuration(sec)),
			})
		}
		nc := b.Tokens.NonCacheTotal()
		if len(blocks) > 1 && nc >= tokenSpikeMinimum && baseline > 0 && float64(nc) > tokenSpikeMultiplier*baseline {
			b.Anomalies = append(b.Anomalies, protocol.AnomalyFlag{
				Code:  AnomalyTokenSpike,
				Label: "토큰 급증",
				Details: fmt.Sprintf("비캐시 토큰 %s (중앙값 %s, 평균 %s의 %.1f배)", humanTokens(nc),
					humanTokens(int64(median)), humanTokens(int64(mean)), float64(nc)/baseline),
			})
		}
		if b.Errors >= highErrorsThreshold {
			b.Anomalies = append(b.Anomalies, protocol.AnomalyFlag{
				Code:    AnomalyHighErrors,
				Label:   "오류 다발",
				Details: fmt.Sprintf("오류 %d건", b.Errors),
			})
		}
		if b.DurationSec >= longSessionSec {
			b.Anomalies = append(b.Anomalies, protocol.AnomalyFlag{
				Code:    AnomalyLongSession,
				Label:   "장시간 세션",
				Details: fmt.Sprintf("연속 %s 작업", humanDuration(b.DurationSec)),
			})
		}
	}
}

func tokenBaseline(blocks []protocol.WorkBlock) (median, mean float64) {
	if len(blocks) == 0 {
		return 0, 0
	}
	vals := make([]int64, len(blocks))
	var sum float64
	for i, b := range blocks {
		vals[i] = b.Tokens.NonCacheTotal()
		sum += float64(vals[i])
	}
	sort.Slice(vals, func(i, j int) bool { return vals[i] < vals[j] })
	n := len(vals)
	if n%2 == 1 {
		median = float64(vals[n/2])
	} else {
		median = float64(vals[n/2-1]+vals[n/2]) / 2
	}
	return median, sum / float64(n)
}

// nightOverlapSec returns how many seconds of [start,end] fall within
// 01:00–06:00 local time in loc, across all days the interval spans.
func nightOverlapSec(start, end int64, loc *time.Location) int64 {
	if end <= start {
		return 0
	}
	s := time.Unix(start, 0).In(loc)
	day := time.Date(s.Year(), s.Month(), s.Day(), 0, 0, 0, 0, loc)
	var total int64
	for !day.After(time.Unix(end, 0)) {
		ns := time.Date(day.Year(), day.Month(), day.Day(), nightStartHour, 0, 0, 0, loc).Unix()
		ne := time.Date(day.Year(), day.Month(), day.Day(), nightEndHour, 0, 0, 0, loc).Unix()
		lo, hi := max(start, ns), min(end, ne)
		if hi > lo {
			total += hi - lo
		}
		day = day.AddDate(0, 0, 1)
	}
	return total
}
