package cli

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/enfein/mieru/v3/pkg/appctl/appctlpb"
	"github.com/enfein/mieru/v3/pkg/metrics"
	"github.com/enfein/mieru/v3/pkg/metrics/metricspb"
	"google.golang.org/protobuf/proto"
)

func TestWriteUserTrafficHistory(t *testing.T) {
	now := time.UnixMilli(1800000000000 + 10*60*1000) // ten minutes into an hour
	hour := time.Hour.Milliseconds()
	start := now.UnixMilli() - now.UnixMilli()%hour
	bucket := func(at, delta int64, label metricspb.RollUpLabel) *metricspb.History {
		return &metricspb.History{TimeUnixMilli: proto.Int64(at), Delta: proto.Int64(delta), RollUp: label.Enum()}
	}
	metric := func(name string, history ...*metricspb.History) *metricspb.Metric {
		return &metricspb.Metric{Name: proto.String(name), History: history}
	}
	users := &appctlpb.UserWithMetricsList{Items: []*appctlpb.UserWithMetrics{
		{User: &appctlpb.User{Name: proto.String("other")}, Metrics: []*metricspb.Metric{
			metric(metrics.UserMetricDownloadBytes, bucket(start, 999, metricspb.RollUpLabel_ROLL_UP_TO_HOUR)),
		}},
		{User: &appctlpb.User{Name: proto.String("alice")}, Metrics: []*metricspb.Metric{
			metric(metrics.UserMetricDownloadBytes,
				bucket(start-40*24*hour, 5, metricspb.RollUpLabel_ROLL_UP_TO_DAY),
				bucket(start-hour, 100, metricspb.RollUpLabel_ROLL_UP_TO_HOUR),
				bucket(start+60000, 7, metricspb.RollUpLabel_ROLL_UP_TO_MINUTE),
				bucket(start+120000, 3, metricspb.RollUpLabel_ROLL_UP_TO_MINUTE),
				bucket(start+hour, 50, metricspb.RollUpLabel_ROLL_UP_TO_HOUR)),
			metric(metrics.UserMetricUploadBytes, bucket(start-hour, 10, metricspb.RollUpLabel_ROLL_UP_TO_HOUR)),
		}},
	}}
	var out bytes.Buffer
	if err := writeUserTrafficHistory(users, "alice", now, &out); err != nil {
		t.Fatal(err)
	}
	var rows [][4]int64
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	want := [][4]int64{{start - hour, hour, 100, 10}, {start, hour, 10, 0}}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("got %v, want %v", rows, want)
	}
}
