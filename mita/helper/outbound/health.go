package outbound

import (
	"encoding/json"
	"sort"
	"strings"

	"mita/helper/py"
)

type HealthResult struct {
	OK    bool
	Error string
}

type HealthEvent struct {
	Name string `json:"name"`
	Down bool   `json:"down"`
}

type HealthTransition struct {
	Down   []string      `json:"down"`
	Events []HealthEvent `json:"events"`
}

func Transition(previous []string, results map[string]HealthResult) HealthTransition {
	state := HealthTransition{Down: []string{}, Events: []HealthEvent{}}
	old := map[string]bool{}
	for _, name := range previous {
		old[name] = true
	}
	names := make([]string, 0, len(results))
	for name := range results {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		down := !results[name].OK
		if down {
			state.Down = append(state.Down, name)
		}
		if down != old[name] {
			state.Events = append(state.Events, HealthEvent{Name: name, Down: down})
		}
	}
	return state
}

func conciseError(reason string) string {
	if reason == "" {
		reason = "unknown error"
	}
	runes := []rune(strings.Join(strings.FieldsFunc(reason, py.IsSpace), " "))
	return string(runes[:min(len(runes), 300)])
}

type Alert struct {
	Name      string   `json:"name"`
	Down      bool     `json:"down"`
	Reason    string   `json:"reason"`
	Remaining []string `json:"remaining"`
}

type ChannelState struct {
	Down    []string `json:"down"`
	Pending []Alert  `json:"pending"`
}

func (s ChannelState) Add(active bool, name string, down bool, reason string) ChannelState {
	if !active {
		return s
	}
	old := false
	names := []string{}
	for _, current := range s.Down {
		if current == name {
			old = true
		} else {
			names = append(names, current)
		}
	}
	if old == down {
		return s
	}
	if down {
		names = append(names, name)
	}
	sort.Strings(names)
	s.Down = names
	if down && reason != "" {
		reason = conciseError(reason)
	} else {
		reason = ""
	}
	s.Pending = append(s.Pending, Alert{Name: name, Down: down, Reason: reason})
	if len(s.Pending) > 256 {
		s.Pending = s.Pending[len(s.Pending)-256:]
	}
	return s
}

func (s ChannelState) Configure(active, changed bool, results map[string]HealthResult) ChannelState {
	if changed {
		s = ChannelState{Down: []string{}, Pending: []Alert{}}
		if active {
			for _, name := range Transition(nil, results).Down {
				s = s.Add(true, name, true, results[name].Error)
			}
		}
	}
	names := []string{}
	for _, name := range s.Down {
		if _, exists := results[name]; exists {
			names = append(names, name)
		}
	}
	s.Down = names
	return s
}

func init() {
	Commands["outbound-health-transition"] = func(raw json.RawMessage) (any, error) {
		var req struct {
			Previous []string
			Results  map[string]HealthResult
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return Transition(req.Previous, req.Results), nil
	}
	Commands["outbound-alert-state"] = func(raw json.RawMessage) (any, error) {
		var req struct {
			State   ChannelState
			Active  bool
			Changed bool
			Action  string
			Name    string
			Down    bool
			Reason  string
			Results map[string]HealthResult
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if req.Action == "configure" {
			return req.State.Configure(req.Active, req.Changed, req.Results), nil
		}
		return req.State.Add(req.Active, req.Name, req.Down, req.Reason), nil
	}
}
