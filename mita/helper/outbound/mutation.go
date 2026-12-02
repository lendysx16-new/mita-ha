package outbound

import (
	"encoding/json"
	"regexp"

	"mita/helper/errs"
	"mita/helper/py"
)

var bindingSelector = regexp.MustCompile("^[a-f0-9]{64}$")

func SubscriptionBinding(value json.RawMessage, now string) (object, error) {
	fields := asObject(value)
	if fields == nil {
		return nil, errs.Invalidf("invalid subscription selection")
	}
	source, ok := py.String(fields["url"])
	if !ok {
		return nil, errs.Invalidf("enter an HTTPS subscription URL")
	}
	if _, err := SubscriptionURL(source); err != nil {
		return nil, err
	}
	selector := text(fields["selector"])
	if !bindingSelector.MatchString(selector) {
		return nil, errs.Invalidf("choose a server from the subscription first")
	}
	headers := ""
	if raw, exists := fields["headers"]; exists {
		headers, ok = py.String(raw)
		if !ok {
			return nil, errs.Invalidf("subscription headers must be text up to 4096 characters")
		}
	}
	if _, err := ParseSubscriptionHeaders(headers); err != nil {
		return nil, err
	}
	refresh := json.RawMessage("true")
	if raw, exists := fields["refresh"]; exists {
		if string(raw) != "true" && string(raw) != "false" {
			return nil, errs.Invalidf("subscription refresh must be enabled or disabled")
		}
		refresh = raw
	}
	binding := object{
		"url":        py.Marshal(source),
		"headers":    py.Marshal(headers),
		"selector":   py.Marshal(selector),
		"refresh":    refresh,
		"checked_at": py.Marshal(now),
		"error":      py.Marshal(""),
	}
	if raw, exists := fields["server_name"]; exists && string(raw) != "null" {
		name, ok := py.String(raw)
		valid := ok && py.Len(name) >= 1 && py.Len(name) <= 160 && py.Strip(name) == name
		for _, r := range name {
			if !py.IsPrintable(r) && r != '\u200c' && r != '\u200d' {
				valid = false
			}
		}
		if !valid {
			return nil, errs.Invalidf("subscription server name must be printable and at most 160 characters")
		}
		binding["server_name"] = raw
	}
	return binding, nil
}

type MutationRequest struct {
	Action   string
	Name     string
	Body     object
	Settings object
	Now      string
}

type MutationResult struct {
	Settings object `json:"settings"`
	Entry    object `json:"entry"`
	NotFound string `json:"not_found,omitempty"`
}

func PlanMutation(req MutationRequest) (MutationResult, error) {
	result := MutationResult{Settings: object{}}
	for key, value := range req.Settings {
		result.Settings[key] = value
	}
	entries := []object{}
	if raw := req.Settings["outbounds"]; py.Truthy(raw) {
		if json.Unmarshal(raw, &entries) != nil {
			return result, errs.Invalidf("invalid outbound settings")
		}
	}
	index := -1
	for i, entry := range entries {
		if text(entry["name"]) == req.Name && index < 0 {
			index = i
		}
	}
	if req.Action == "delete" {
		if index < 0 {
			result.NotFound = "outbound not found"
			return result, nil
		}
		entries = append(entries[:index], entries[index+1:]...)
		result.Settings["outbounds"] = py.Marshal(entries)
		return result, nil
	}
	if req.Action != "add" && req.Action != "update" {
		return result, errs.Invalidf("unknown outbound operation")
	}
	config, suggested, err := ParseOutbound(req.Body["config"])
	if err != nil {
		return result, err
	}
	configRaw := py.Marshal(config)
	selection, provided := req.Body["subscription"]
	hasSelection := provided && string(selection) != "null"
	if req.Action == "add" {
		name := suggested
		if raw := req.Body["name"]; py.Truthy(raw) {
			var ok bool
			name, ok = py.String(raw)
			if !ok {
				return result, errs.Invalidf("enter a name of up to 64 printable characters")
			}
		}
		allocated := []Entry{}
		for _, entry := range entries {
			port, ok := py.Int(entry["port"])
			if !ok || port < 1 || port > 65535 {
				return result, errs.Invalidf("invalid outbound port")
			}
			allocated = append(allocated, Entry{Name: text(entry["name"]), Port: int(port)})
		}
		plan, err := PlanAdd(name, allocated)
		if err != nil {
			return result, err
		}
		entry := asObject(py.Marshal(plan))
		entry["outbound"] = configRaw
		if hasSelection {
			binding, err := SubscriptionBinding(selection, req.Now)
			if err != nil {
				return result, err
			}
			entry["subscription"] = py.Marshal(binding)
		}
		entries = append(entries, entry)
		result.Entry = entry
	} else {
		if index < 0 {
			result.NotFound = "outbound not found"
			return result, nil
		}
		entry := object{}
		for key, value := range entries[index] {
			entry[key] = value
		}
		sameConfig := equalJSON(entry["outbound"], configRaw)
		entry["outbound"] = configRaw
		options := asObject(selection)
		if string(options["stored"]) == "true" {
			binding := asObject(entry["subscription"])
			if len(binding) == 0 {
				result.NotFound = "saved subscription not found"
				return result, nil
			}
			for _, key := range []string{"selector", "server_name", "refresh"} {
				if value, ok := options[key]; ok {
					binding[key] = value
				}
			}
			updated, err := SubscriptionBinding(py.Marshal(binding), req.Now)
			if err != nil {
				return result, err
			}
			if _, exists := options["selector"]; exists {
				if _, exists := options["server_name"]; !exists {
					delete(updated, "server_name")
				}
				entry["subscription"] = py.Marshal(updated)
			} else if sameConfig {
				binding["refresh"] = updated["refresh"]
				if _, exists := options["server_name"]; exists {
					if value, exists := updated["server_name"]; exists {
						binding["server_name"] = value
					} else {
						delete(binding, "server_name")
					}
				}
				entry["subscription"] = py.Marshal(binding)
			} else {
				delete(entry, "subscription")
			}
		} else if hasSelection {
			binding, err := SubscriptionBinding(selection, req.Now)
			if err != nil {
				return result, err
			}
			entry["subscription"] = py.Marshal(binding)
		} else if provided || !sameConfig {
			delete(entry, "subscription")
		}
		entries[index] = entry
		result.Entry = entry
	}
	result.Settings["outbounds"] = py.Marshal(entries)
	return result, nil
}

func init() {
	Commands["subscription-binding"] = func(raw json.RawMessage) (any, error) {
		var req struct {
			Value json.RawMessage
			Now   string
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return SubscriptionBinding(req.Value, req.Now)
	}
	Commands["outbound-mutation"] = func(raw json.RawMessage) (any, error) {
		var req MutationRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return PlanMutation(req)
	}
}
