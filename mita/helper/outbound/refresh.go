package outbound

import (
	"encoding/json"
	"reflect"
	"time"

	"mita/helper/errs"
	"mita/helper/py"
)

func equalJSON(a, b json.RawMessage) bool {
	if len(a) == 0 {
		a = json.RawMessage("null")
	}
	if len(b) == 0 {
		b = json.RawMessage("null")
	}
	var av, bv any
	if json.Unmarshal(a, &av) != nil || json.Unmarshal(b, &bv) != nil {
		return false
	}
	return reflect.DeepEqual(av, bv)
}

func SelectServer(result, binding, current object) (object, error) {
	candidates := []object{}
	for _, raw := range asList(result["servers"]) {
		server := asObject(raw)
		if text(server["selector"]) == text(binding["selector"]) {
			candidates = append(candidates, server)
		}
	}
	if len(candidates) == 0 {
		return nil, errs.Invalidf("Selected server was not found in the subscription")
	}
	if len(candidates) == 1 {
		return candidates[0], nil
	}
	currentRaw := py.Marshal(current)
	for _, server := range candidates {
		if equalJSON(server["config"], currentRaw) {
			return server, nil
		}
	}
	matching := []object{}
	for _, server := range candidates {
		cfg := asObject(server["config"])
		if equalJSON(cfg["server"], current["server"]) && equalJSON(cfg["server_port"], current["server_port"]) && equalJSON(cfg["peers"], current["peers"]) {
			matching = append(matching, server)
		}
	}
	if len(matching) == 1 {
		return matching[0], nil
	}
	return nil, errs.Invalidf("Several subscription servers have the same name and protocol")
}

func RefreshDue(binding object, now float64) bool {
	if raw, ok := binding["refresh"]; ok && !py.Truthy(raw) {
		return false
	}
	if !py.Truthy(binding["server_name"]) && !py.Truthy(binding["error"]) {
		return true
	}
	stamp := text(binding["checked_at"])
	checked, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		checked, err = time.Parse("2006-01-02T15:04:05.999999999", stamp)
	}
	if err != nil {
		return true
	}
	elapsed := now - (float64(checked.Unix()) + float64(checked.Nanosecond())/1e9)
	delay := float64(24 * 60 * 60)
	if py.Truthy(binding["error"]) {
		delay = 60 * 60
	}
	return elapsed >= delay
}

type RefreshResult struct {
	Entry  json.RawMessage
	Server object
	Error  string
}

type RefreshPlan struct {
	Settings object `json:"settings"`
	Changed  bool   `json:"changed"`
}

func PlanRefresh(previous object, results map[string]RefreshResult, checked string) RefreshPlan {
	updated := object{}
	for key, value := range previous {
		updated[key] = value
	}
	plan := RefreshPlan{Settings: updated}
	if !py.Truthy(previous["outbounds"]) {
		return plan
	}
	entries := asList(previous["outbounds"])
	for i, raw := range entries {
		entry := asObject(raw)
		result, found := results[text(entry["name"])]
		if !found || !equalJSON(result.Entry, raw) {
			continue
		}
		binding := asObject(entry["subscription"])
		if binding == nil {
			continue
		}
		binding["error"] = py.Marshal(result.Error)
		binding["checked_at"] = py.Marshal(checked)
		if result.Server != nil {
			binding["server_name"] = result.Server["name"]
			if !equalJSON(result.Server["config"], entry["outbound"]) {
				entry["outbound"] = result.Server["config"]
				plan.Changed = true
			}
		}
		entry["subscription"] = py.Marshal(binding)
		entries[i] = py.Marshal(entry)
	}
	updated["outbounds"] = py.Marshal(entries)
	return plan
}

func RollbackRefresh(updated, previous object) object {
	entries := asList(updated["outbounds"])
	old := asList(previous["outbounds"])
	for i, raw := range entries {
		if i >= len(old) {
			break
		}
		entry, prior := asObject(raw), asObject(old[i])
		if entry == nil || prior == nil || equalJSON(entry["outbound"], prior["outbound"]) {
			continue
		}
		entry["outbound"] = prior["outbound"]
		if binding := asObject(entry["subscription"]); binding != nil {
			binding["error"] = py.Marshal("Could not apply the updated server configuration")
			entry["subscription"] = py.Marshal(binding)
		}
		entries[i] = py.Marshal(entry)
	}
	updated["outbounds"] = py.Marshal(entries)
	return updated
}

func init() {
	Commands["subscription-select-server"] = func(raw json.RawMessage) (any, error) {
		var req struct {
			Result  object
			Binding object
			Current object
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return SelectServer(req.Result, req.Binding, req.Current)
	}
	Commands["subscription-refresh-due"] = func(raw json.RawMessage) (any, error) {
		var req struct {
			Binding object
			Now     float64
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return RefreshDue(req.Binding, req.Now), nil
	}
	Commands["subscription-refresh-plan"] = func(raw json.RawMessage) (any, error) {
		var req struct {
			Previous object
			Results  map[string]RefreshResult
			Checked  string
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return PlanRefresh(req.Previous, req.Results, req.Checked), nil
	}
	Commands["subscription-refresh-rollback"] = func(raw json.RawMessage) (any, error) {
		var req struct {
			Updated  object
			Previous object
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return RollbackRefresh(req.Updated, req.Previous), nil
	}
}
