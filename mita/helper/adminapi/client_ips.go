package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"sort"
	"time"

	"mita/helper/clientip"
	"mita/helper/py"
)

func parseMieruIPs(raw []byte) map[string][]string {
	var rows map[string][]string
	for _, line := range bytes.Split(raw, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) > 0 && line[0] == '{' && json.Unmarshal(line, &rows) == nil {
			break
		}
		rows = nil
	}
	result := map[string][]string{}
	for account, endpoints := range rows {
		if account == "" {
			continue
		}
		seen := map[string]bool{}
		for _, endpoint := range endpoints {
			ip := clientip.ParseEndpoint(endpoint)
			if ip != "" && !seen[ip] {
				seen[ip] = true
				result[account] = append(result[account], ip)
			}
		}
		sort.Strings(result[account])
	}
	return result
}

func (s *Server) addClientIPs(ctx context.Context, users, projected []object, settings object) {
	accounts := map[string]string{}
	for _, user := range users {
		devices, err := userDevices(user)
		if err != nil {
			continue
		}
		for _, device := range devices {
			if account := stringValue(device["mita_username"]); account != "" {
				accounts[account] = stringValue(device["password"])
			}
		}
	}
	if len(accounts) == 0 {
		return
	}
	run := s.MitaCommand
	if run == nil {
		run = mitaCommand
	}
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	raw, err := run(probe, "get", "connections", "json")
	mieru := map[string][]string{}
	if err == nil {
		mieru = parseMieruIPs(raw)
	}
	hy2 := map[string]string{}
	if s.HysteriaClientIPs != nil {
		hy2 = s.HysteriaClientIPs(accounts, py.Truthy(settings["hysteria2_enabled"]))
	}
	for i, user := range users {
		if i >= len(projected) {
			break
		}
		devices, err := userDevices(user)
		if err != nil {
			continue
		}
		var public []object
		if json.Unmarshal(projected[i]["devices"], &public) != nil || len(public) != len(devices) {
			continue
		}
		for j, device := range devices {
			account := stringValue(device["mita_username"])
			ips := mieru[account]
			if ips == nil {
				ips = []string{}
			}
			public[j]["mita_ips"] = py.Marshal(ips)
			if ip := hy2[account]; ip != "" {
				public[j]["hy2_last_ip"] = py.Marshal(ip)
			} else {
				public[j]["hy2_last_ip"] = json.RawMessage("null")
			}
		}
		projected[i]["devices"] = py.Marshal(public)
	}
}
