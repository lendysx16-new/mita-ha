// Package traffic implements the protocol-independent traffic calculations.
package traffic

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

var fields = []string{"day_down", "day_up", "week_down", "week_up", "month_down", "month_up"}
var units = []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}
var iecPattern = regexp.MustCompile("^([0-9]+(?:\\.[0-9]+)?)(B|KiB|MiB|GiB|TiB|PiB)$")
var columns = regexp.MustCompile("[[:space:]]{2,}")

type Row map[string]string

func ParseBytes(value string) int64 {
	match := iecPattern.FindStringSubmatch(strings.TrimSpace(value))
	if match == nil {
		return 0
	}
	n, err := strconv.ParseFloat(match[1], 64)
	if err != nil {
		return 0
	}
	for i, unit := range units {
		if unit == match[2] {
			n *= math.Pow(1024, float64(i))
			if n >= float64(math.MaxInt64) {
				return math.MaxInt64
			}
			return int64(n)
		}
	}
	return 0
}

func FormatBytes(value int64) string {
	if value < 1024 {
		return fmt.Sprintf("%dB", value)
	}
	size := float64(value)
	for i, unit := range units[1:] {
		size /= 1024
		if size < 1024 || i == len(units)-2 {
			return fmt.Sprintf("%.1f%s", size, unit)
		}
	}
	return fmt.Sprintf("%dB", value)
}

func sum(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

func Latest(values []string) string {
	best := "-"
	var last time.Time
	for _, value := range values {
		value = strings.TrimSpace(value)
		t, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			t, err = time.Parse("2006-01-02 15:04:05Z07:00", value)
		}
		if err == nil && (last.IsZero() || t.After(last)) {
			best, last = value, t
		}
	}
	return best
}

func Summarize(rows []Row) Row {
	result := Row{}
	stamps := make([]string, 0, len(rows))
	for _, field := range fields {
		var total int64
		for _, row := range rows {
			total = sum(total, ParseBytes(row[field]))
		}
		result[field] = FormatBytes(total)
	}
	for _, row := range rows {
		stamps = append(stamps, row["last_active"])
	}
	result["last_active"] = Latest(stamps)
	return result
}

func Merge(mieru, hy2 Row) Row {
	if len(hy2) == 0 {
		return mieru
	}
	result := Row{}
	for key, value := range mieru {
		result[key] = value
	}
	for _, field := range fields {
		result[field] = FormatBytes(sum(ParseBytes(mieru[field]), ParseBytes(hy2[field])))
	}
	result["last_active"] = Latest([]string{mieru["last_active"], hy2["last_active"]})
	return result
}

func ParseUsers(output string) []Row {
	aliases := map[string]string{
		"User": "username", "LastActive": "last_active",
		"1DayDown": "day_down", "1DayDownload": "day_down",
		"1DayUp": "day_up", "1DayUpload": "day_up",
		"7DaysDown": "week_down", "7DaysDownload": "week_down",
		"7DaysUp": "week_up", "7DaysUpload": "week_up",
		"30DaysDown": "month_down", "30DaysDownload": "month_down",
		"30DaysUp": "month_up", "30DaysUpload": "month_up",
	}
	rows := []Row{}
	var header []string
	for _, raw := range strings.Split(output, "\n") {
		line := strings.TrimSpace(raw)
		line = strings.TrimSpace(strings.TrimPrefix(line, "INFO "))
		if line == "" {
			continue
		}
		if header == nil {
			if strings.HasPrefix(line, "User") && strings.Contains(line, "LastActive") {
				header = columns.Split(line, -1)
			}
			continue
		}
		values := columns.Split(line, -1)
		if len(values) != len(header) {
			continue
		}
		row := Row{"username": "", "last_active": "-"}
		for _, field := range fields {
			row[field] = "-"
		}
		for i, key := range header {
			if field, ok := aliases[key]; ok {
				row[field] = values[i]
			}
		}
		if row["username"] != "" {
			rows = append(rows, row)
		}
	}
	return rows
}

type Device struct {
	ID      string
	Account string
	Name    string
}

type User struct {
	Username string
	Devices  []Device
}

func View(users []User, mieru []Row, hy2 map[string]Row) []map[string]any {
	byAccount := map[string]Row{}
	for _, row := range mieru {
		byAccount[row["username"]] = row
	}
	result := []map[string]any{}
	for _, user := range users {
		children := []Row{}
		if legacy := byAccount[user.Username]; len(legacy) > 0 || len(hy2[user.Username]) > 0 {
			if len(legacy) == 0 {
				legacy = Row{"username": user.Username}
			}
			row := Merge(legacy, hy2[user.Username])
			child := Row{"name": "Legacy", "kind": "legacy"}
			for k, v := range row {
				child[k] = v
			}
			children = append(children, child)
		}
		for _, device := range user.Devices {
			row := byAccount[device.Account]
			if len(row) == 0 {
				row = Row{"username": device.Account, "last_active": "-"}
				for _, field := range fields {
					row[field] = "0B"
				}
			}
			child := Row{"name": device.Name, "kind": "device", "device_id": device.ID}
			for k, v := range Merge(row, hy2[device.Account]) {
				child[k] = v
			}
			children = append(children, child)
		}
		total := map[string]any{"username": user.Username, "children": children}
		for k, v := range Summarize(children) {
			total[k] = v
		}
		result = append(result, total)
	}
	return result
}

const HourMS int64 = 3600000

type Bucket struct {
	Start int64 `json:"start"`
	Width int64 `json:"width"`
	Down  int64 `json:"down"`
	Up    int64 `json:"up"`
}

func History(rows [][]int64, now int64) []Bucket {
	since := now - 32*24*HourMS
	totals := map[[2]int64]Bucket{}
	for _, row := range rows {
		if len(row) != 4 {
			continue
		}
		start, width, down, up := row[0], row[1], row[2], row[3]
		if width <= 0 || start > math.MaxInt64-width || start+width <= since || start > now || (down <= 0 && up <= 0) {
			continue
		}
		key := [2]int64{start, width}
		total := totals[key]
		total.Start, total.Width = start, width
		total.Down = sum(total.Down, max(down, 0))
		total.Up = sum(total.Up, max(up, 0))
		totals[key] = total
	}
	result := make([]Bucket, 0, len(totals))
	for _, row := range totals {
		result = append(result, row)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Start == result[j].Start {
			return result[i].Width < result[j].Width
		}
		return result[i].Start < result[j].Start
	})
	return result
}

type request struct {
	Value  string
	Bytes  int64
	Values []string
	Output string
	Rows   []Row
	Mieru  Row
	Hy2    Row
}

func command(fn func(request) any) func(json.RawMessage) (any, error) {
	return func(raw json.RawMessage) (any, error) {
		var req request
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return fn(req), nil
	}
}

var Commands = map[string]func(json.RawMessage) (any, error){
	"traffic-parse-bytes":  command(func(req request) any { return ParseBytes(req.Value) }),
	"traffic-format-bytes": command(func(req request) any { return FormatBytes(req.Bytes) }),
	"traffic-latest":       command(func(req request) any { return Latest(req.Values) }),
	"traffic-parse-users":  command(func(req request) any { return ParseUsers(req.Output) }),
	"traffic-summarize":    command(func(req request) any { return Summarize(req.Rows) }),
	"traffic-merge":        command(func(req request) any { return Merge(req.Mieru, req.Hy2) }),
	"traffic-view": func(raw json.RawMessage) (any, error) {
		var req struct {
			Users []User
			Mieru []Row
			Hy2   map[string]Row
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return View(req.Users, req.Mieru, req.Hy2), nil
	},
	"traffic-history": func(raw json.RawMessage) (any, error) {
		var req struct {
			Rows [][]int64
			Now  int64
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return History(req.Rows, req.Now), nil
	},
}
