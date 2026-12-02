package traffic

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestTrafficView(t *testing.T) {
	mieru := ParseUsers("User  LastActive  1DayDown  1DayUp\nalice  -  1KiB  2KiB\n")
	if len(mieru) != 1 || mieru[0]["day_down"] != "1KiB" {
		t.Fatalf("unexpected rows: %#v", mieru)
	}
	users := []User{{Username: "alice", Devices: []Device{{ID: "phone", Account: "device1", Name: "Phone"}}}}
	hy2 := map[string]Row{
		"alice":   {"day_down": "4KiB", "day_up": "1KiB", "last_active": "2026-12-01T10:00:00Z"},
		"device1": {"day_down": "10B", "day_up": "5B", "last_active": "2026-12-01T10:01:00Z"},
		"other":   {"day_down": "99GiB"},
	}
	view := View(users, mieru, hy2)
	children := view[0]["children"].([]Row)
	if len(children) != 2 || children[1]["device_id"] != "phone" || children[1]["day_down"] != "10B" {
		t.Fatalf("unexpected children: %#v", children)
	}
	if view[0]["day_down"] != "5.0KiB" || view[0]["last_active"] != "2026-12-01T10:01:00Z" {
		t.Fatalf("unexpected totals: %#v", view)
	}
}

func TestHistory(t *testing.T) {
	now := int64(500000) * HourMS
	rows := [][]int64{
		{now, HourMS, 100, 20},
		{now, HourMS, 200, 30},
		{now - HourMS, HourMS, -1, 4},
		{now + HourMS, HourMS, 999, 999},
		{now - 40*24*HourMS, HourMS, 999, 999},
	}
	want := []Bucket{
		{Start: now - HourMS, Width: HourMS, Up: 4},
		{Start: now, Width: HourMS, Down: 300, Up: 50},
	}
	if got := History(rows, now); !reflect.DeepEqual(got, want) {
		t.Fatalf("history = %#v, want %#v", got, want)
	}
}

func TestCheckpoint(t *testing.T) {
	state := rawObject(json.RawMessage(`{"version":3,"hours":{},"counters":{}}`))
	now := int64(500000) * 3600
	sample := rawObject(json.RawMessage(`{"alice":{"tx":1024,"rx":4096},"bad":{"tx":true,"rx":null}}`))
	var err error
	for i := 0; i < 2; i++ {
		state, err = Checkpoint(state, sample, "server-1", now+int64(i)*60)
		if err != nil {
			t.Fatal(err)
		}
	}
	rows := HysteriaRows(state, now+60)
	if rows["alice"]["day_down"] != "4.0KiB" || rows["alice"]["day_up"] != "1.0KiB" || len(rows) != 1 {
		t.Fatalf("unchanged counters counted twice or malformed counters accepted: %#v", rows)
	}
	state, err = Checkpoint(state, sample, "server-2", now+120)
	if err != nil {
		t.Fatal(err)
	}
	rows = HysteriaRows(state, now+120)
	if rows["alice"]["day_down"] != "8.0KiB" || rows["alice"]["day_up"] != "2.0KiB" {
		t.Fatalf("restart counters lost: %#v", rows)
	}
	if string(state["version"]) != "3" {
		t.Fatal("state version changed")
	}
}

func TestBytesAndActivity(t *testing.T) {
	if ParseBytes("1.5KiB") != 1536 || FormatBytes(1536) != "1.5KiB" || ParseBytes("bad") != 0 {
		t.Fatal("traffic units changed")
	}
	if got := Latest([]string{"-", "2026-12-01T12:00:00+03:00", "2026-12-01T10:00:00Z"}); got != "2026-12-01T10:00:00Z" {
		t.Fatalf("latest activity = %s", got)
	}
}
