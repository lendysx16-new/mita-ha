package cli

import (
	"encoding/json"
	"io"
	"time"

	"github.com/enfein/mieru/v3/pkg/appctl/appctlpb"
	"github.com/enfein/mieru/v3/pkg/metrics"
	"github.com/enfein/mieru/v3/pkg/metrics/metricspb"
)

// historyWidthMs is the bucket width of each metric history tier.
var historyWidthMs = map[metricspb.RollUpLabel]int64{
	metricspb.RollUpLabel_ROLL_UP_TO_SECOND: time.Second.Milliseconds(),
	metricspb.RollUpLabel_ROLL_UP_TO_MINUTE: time.Minute.Milliseconds(),
	metricspb.RollUpLabel_ROLL_UP_TO_HOUR:   time.Hour.Milliseconds(),
	metricspb.RollUpLabel_ROLL_UP_TO_DAY:    (24 * time.Hour).Milliseconds(),
}

type historyKey struct {
	start int64
	width int64
}

// writeUserTrafficHistory prints one user's download and upload history for the last 32 days as
// JSON [[start_unix_ms, width_ms, download_bytes, upload_bytes], ...]. Mieru keeps hourly buckets
// for 8 days and UTC days after that; buckets finer than an hour are merged into their hour, so
// the caller can group them into calendar days in any time zone.
func writeUserTrafficHistory(users *appctlpb.UserWithMetricsList, username string, now time.Time, out io.Writer) error {
	hour := time.Hour.Milliseconds()
	until := now.UnixMilli()
	since := until - 32*24*hour
	totals := make(map[historyKey]*[2]int64)
	order := make([]historyKey, 0)
	for _, user := range users.GetItems() {
		if user.GetUser().GetName() != username {
			continue
		}
		for _, metric := range user.GetMetrics() {
			direction := -1
			switch metric.GetName() {
			case metrics.UserMetricDownloadBytes:
				direction = 0
			case metrics.UserMetricUploadBytes:
				direction = 1
			}
			if direction < 0 {
				continue
			}
			for _, bucket := range metric.GetHistory() {
				width, ok := historyWidthMs[bucket.GetRollUp()]
				start := bucket.GetTimeUnixMilli()
				if !ok || bucket.GetDelta() <= 0 || start+width <= since || start > until {
					continue
				}
				if width < hour {
					start -= start % hour
					width = hour
				}
				key := historyKey{start: start, width: width}
				if totals[key] == nil {
					totals[key] = &[2]int64{}
					order = append(order, key)
				}
				totals[key][direction] += bucket.GetDelta()
			}
		}
		break
	}
	rows := make([][4]int64, 0, len(order))
	for _, key := range order {
		rows = append(rows, [4]int64{key.start, key.width, totals[key][0], totals[key][1]})
	}
	return json.NewEncoder(out).Encode(rows)
}
