package traffic

import (
	"time"

	"github.com/enfein/mieru/v3/pkg/metrics"
	pb "github.com/enfein/mieru/v3/pkg/metrics/metricspb"
)

func direction(name string) int {
	switch name {
	case metrics.UserMetricDownloadBytes:
		return 0
	case metrics.UserMetricUploadBytes:
		return 1
	default:
		return -1
	}
}

func MieruRow(account string, now time.Time) Row {
	row := Row{"username": account, "last_active": "-"}
	for _, field := range fields {
		row[field] = "-"
	}
	var last time.Time
	for _, m := range metrics.GetMetricsForUser(account) {
		counter, ok := m.(*metrics.Counter)
		d := direction(m.Name())
		if !ok || d < 0 || counter.Type() != metrics.COUNTER_TIME_SERIES {
			continue
		}
		for i, days := range []int{1, 7, 30} {
			row[fields[2*i+d]] = FormatBytes(counter.DeltaBetween(now.Add(-time.Duration(days)*24*time.Hour), now))
		}
		if stamp := counter.LastUpdateTime(); stamp.After(last) {
			last = stamp
		}
	}
	if !last.IsZero() {
		row["last_active"] = last.UTC().Format(time.RFC3339)
	}
	return row
}

func MieruHistory(account string) [][]int64 {
	var rows [][]int64
	for _, m := range metrics.GetMetricsForUser(account) {
		d := direction(m.Name())
		if d < 0 {
			continue
		}
		for _, point := range metrics.ToMetricPB(m).GetHistory() {
			width := HourMS
			if point.GetRollUp() == pb.RollUpLabel_ROLL_UP_TO_DAY {
				width = 24 * HourMS
			}
			start := point.GetTimeUnixMilli()
			row := []int64{start - start%width, width, 0, 0}
			row[2+d] = point.GetDelta()
			rows = append(rows, row)
		}
	}
	return rows
}
