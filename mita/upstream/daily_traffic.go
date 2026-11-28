package cli

import (
	"encoding/json"
	"io"
	"time"

	"github.com/enfein/mieru/v3/pkg/appctl/appctlpb"
	"github.com/enfein/mieru/v3/pkg/metrics"
)

func writeDailyUserTraffic(users *appctlpb.UserWithMetricsList, username string, now time.Time, out io.Writer) error {
	now = now.UTC()
	start := now.Truncate(24 * time.Hour).AddDate(0, 0, -29)
	days := make(map[string][2]int64)
	for _, user := range users.GetItems() {
		if user.GetUser().GetName() != username {
			continue
		}
		for _, metric := range user.GetMetrics() {
			var direction int
			switch metric.GetName() {
			case metrics.UserMetricDownloadBytes:
				direction = 0
			case metrics.UserMetricUploadBytes:
				direction = 1
			default:
				continue
			}
			for _, bucket := range metric.GetHistory() {
				stamp := time.UnixMilli(bucket.GetTimeUnixMilli()).UTC()
				if stamp.Before(start) || stamp.After(now) || bucket.GetDelta() <= 0 {
					continue
				}
				date := stamp.Format(time.DateOnly)
				total := days[date]
				total[direction] += bucket.GetDelta()
				days[date] = total
			}
		}
		break
	}
	return json.NewEncoder(out).Encode(days)
}
