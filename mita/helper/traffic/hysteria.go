package traffic

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"mita/helper/errs"
)

type object = map[string]json.RawMessage

func rawObject(raw json.RawMessage) object {
	var result object
	if json.Unmarshal(raw, &result) != nil {
		return nil
	}
	return result
}

func strictInt(raw json.RawMessage) (int64, bool) {
	n, err := strconv.ParseInt(string(raw), 10, 64)
	return n, err == nil
}

func looseInt(raw json.RawMessage) (int64, bool) {
	if n, ok := strictInt(raw); ok {
		return n, true
	}
	switch string(raw) {
	case "true":
		return 1, true
	case "false":
		return 0, true
	}
	var text string
	if len(raw) > 0 && raw[0] == '"' && json.Unmarshal(raw, &text) == nil {
		n, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
		return n, err == nil
	}
	f, err := strconv.ParseFloat(string(raw), 64)
	if err != nil || math.IsNaN(f) || f < float64(math.MinInt64) || f >= float64(math.MaxInt64) {
		return 0, false
	}
	return int64(f), true
}

func pair(raw json.RawMessage, parse func(json.RawMessage) (int64, bool)) ([2]int64, bool) {
	var values []json.RawMessage
	var counts [2]int64
	if json.Unmarshal(raw, &values) != nil || len(values) != 2 {
		return counts, false
	}
	for i, value := range values {
		n, ok := parse(value)
		if !ok || n < 0 {
			return counts, false
		}
		counts[i] = n
	}
	return counts, true
}

func encoded(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return data
}

func hourly(buckets object, now int64, visit func(int64, [2]int64)) {
	for key, raw := range buckets {
		hour, err := strconv.ParseInt(strings.TrimSpace(key), 10, 64)
		counts, ok := pair(raw, looseInt)
		if err == nil && hour >= 0 && hour <= now && ok {
			visit(hour, counts)
		}
	}
}

func HysteriaRows(state object, nowSeconds int64) map[string]Row {
	result := map[string]Row{}
	now := nowSeconds / 3600
	samples := rawObject(state["last_activity"])
	for name, raw := range rawObject(state["hours"]) {
		buckets := rawObject(raw)
		if buckets == nil {
			continue
		}
		var totals [3][2]int64
		lastHour := int64(-1)
		hourly(buckets, now, func(hour int64, counts [2]int64) {
			age := now - hour
			for i, window := range []int64{24, 7 * 24, 30 * 24} {
				if age < window {
					totals[i][0] = sum(totals[i][0], counts[0])
					totals[i][1] = sum(totals[i][1], counts[1])
				}
			}
			if age < 30*24 && (counts[0] != 0 || counts[1] != 0) {
				lastHour = max(lastHour, hour)
			}
		})
		row := Row{"last_active": "-"}
		for i, field := range fields {
			row[field] = FormatBytes(totals[i/2][i%2])
		}
		if lastHour >= 0 {
			seconds, ok := strictInt(samples[name])
			if !ok || seconds < lastHour*3600 || seconds > nowSeconds {
				seconds = lastHour * 3600
			}
			row["last_active"] = time.Unix(seconds, 0).UTC().Format(time.RFC3339)
		}
		result[name] = row
	}
	return result
}

func Checkpoint(state, traffic object, generation string, sampledAt int64) (object, error) {
	if state == nil || traffic == nil {
		return nil, errs.Invalidf("Hysteria returned invalid traffic statistics")
	}
	history := rawObject(state["hours"])
	if history == nil {
		return nil, errs.Invalidf("invalid Hysteria traffic history")
	}
	var oldGeneration string
	_ = json.Unmarshal(state["generation"], &oldGeneration)
	previous := object{}
	if oldGeneration == generation {
		if old := rawObject(state["counters"]); old != nil {
			previous = old
		}
	}
	lastActivity := rawObject(state["last_activity"])
	if lastActivity == nil {
		lastActivity = object{}
	}
	currentHour := sampledAt / 3600
	hourKey := strconv.FormatInt(currentHour, 10)
	for name, raw := range traffic {
		counters := rawObject(raw)
		tx, txOK := strictInt(counters["tx"])
		rx, rxOK := strictInt(counters["rx"])
		if !txOK || !rxOK || tx < 0 || rx < 0 || tx > 1e15 || rx > 1e15 {
			continue
		}
		deltaTX, deltaRX := tx, rx
		if last, ok := pair(previous[name], strictInt); ok && tx >= last[0] && rx >= last[1] {
			deltaTX, deltaRX = tx-last[0], rx-last[1]
		}
		if deltaTX != 0 || deltaRX != 0 {
			buckets := rawObject(history[name])
			if buckets == nil {
				buckets = object{}
			}
			entry := [2]int64{}
			if raw, exists := buckets[hourKey]; exists {
				var ok bool
				entry, ok = pair(raw, strictInt)
				if !ok {
					return nil, errs.Invalidf("invalid Hysteria traffic bucket")
				}
			}
			entry[0] = sum(entry[0], deltaRX)
			entry[1] = sum(entry[1], deltaTX)
			buckets[hourKey] = encoded(entry)
			history[name] = encoded(buckets)
			lastActivity[name] = encoded(sampledAt)
		}
		previous[name] = encoded([2]int64{tx, rx})
	}
	floor := currentHour - 30*24
	for name, raw := range history {
		buckets := rawObject(raw)
		if buckets == nil {
			return nil, errs.Invalidf("invalid Hysteria traffic history")
		}
		for key := range buckets {
			hour, err := strconv.ParseInt(key, 10, 64)
			if err != nil {
				return nil, errs.Invalidf("invalid Hysteria traffic hour")
			}
			if hour < floor {
				delete(buckets, key)
			}
		}
		history[name] = encoded(buckets)
	}
	for name, raw := range lastActivity {
		stamp, ok := strictInt(raw)
		if _, exists := history[name]; !exists || !ok || stamp < floor*3600 || stamp > sampledAt {
			delete(lastActivity, name)
		}
	}
	state["hours"] = encoded(history)
	state["counters"] = encoded(previous)
	state["last_activity"] = encoded(lastActivity)
	state["generation"] = encoded(generation)
	return state, nil
}

func init() {
	Commands["hy2-traffic-rows"] = func(raw json.RawMessage) (any, error) {
		var req struct {
			State object
			Now   int64
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return HysteriaRows(req.State, req.Now), nil
	}
	Commands["hy2-traffic-checkpoint"] = func(raw json.RawMessage) (any, error) {
		var req struct {
			State      object
			Traffic    object
			Generation string
			Now        int64
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("decode Hysteria traffic: %w", err)
		}
		return Checkpoint(req.State, req.Traffic, req.Generation, req.Now)
	}
}

func HysteriaHistory(state object, account string, nowSeconds int64) [][]int64 {
	rows := [][]int64{}
	hourly(rawObject(rawObject(state["hours"])[account]), nowSeconds/3600, func(hour int64, counts [2]int64) {
		rows = append(rows, []int64{hour * HourMS, HourMS, counts[0], counts[1]})
	})
	return rows
}
