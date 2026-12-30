package adminapi

import (
	"encoding/json"

	"mita/helper/py"
)

func (s *Server) addClientIPs(users, projected []object) {
	var mieru map[string][]string
	var hy2 map[string]string
	if s.Clients != nil {
		mieru, hy2 = s.Clients()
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
