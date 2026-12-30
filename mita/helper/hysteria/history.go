package hysteria

import (
	"encoding/base64"
	"encoding/json"
	"path/filepath"

	"mita/helper/errs"
	"mita/helper/py"
	"mita/helper/store"
)

type object = map[string]json.RawMessage

func Password(username, password string) string {
	return base64.RawURLEncoding.EncodeToString(py.Marshal([]string{username, password}))
}

func History(root string) (object, error) {
	raw, err := store.Read(filepath.Join(root, "hysteria2-traffic.json"), json.RawMessage("{}"), false)
	if err != nil {
		return nil, err
	}
	var state object
	if json.Unmarshal(raw, &state) != nil {
		return nil, errs.Invalidf("invalid Hysteria traffic state")
	}
	return MigrateTraffic(state)
}

func MigrateTraffic(state object) (object, error) {
	if state == nil {
		return nil, errs.Invalidf("invalid Hysteria traffic state")
	}
	if string(state["version"]) == "3" {
		return state, nil
	}
	if string(state["version"]) != "2" {
		raw, err := json.Marshal(state)
		if err != nil {
			return nil, err
		}
		state = object{"hours": raw, "counters": json.RawMessage("{}")}
	}
	var old object
	if json.Unmarshal(state["hours"], &old) != nil {
		return nil, errs.Invalidf("invalid Hysteria traffic history")
	}
	history := map[string]object{}
	for name, raw := range old {
		var buckets object
		if json.Unmarshal(raw, &buckets) != nil || buckets == nil {
			continue
		}
		swapped := object{}
		for hour, raw := range buckets {
			var counts []json.RawMessage
			if json.Unmarshal(raw, &counts) == nil && len(counts) == 2 {
				value, err := json.Marshal([]json.RawMessage{counts[1], counts[0]})
				if err != nil {
					return nil, err
				}
				swapped[hour] = value
			}
		}
		history[name] = swapped
	}
	data, err := json.Marshal(history)
	if err != nil {
		return nil, err
	}
	state["hours"], state["version"] = data, json.RawMessage("3")
	return state, nil
}
