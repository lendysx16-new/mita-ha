package mieru

import (
	"encoding/json"
	"strconv"
	"strings"

	"mita/helper/errs"
	"mita/helper/py"
)

type object = map[string]json.RawMessage

func ListenPorts() ([]int, error) {
	return Ports(envDefault("MITA_MIERU_LISTEN_PORTS", "2022"))
}

func Ports(value string) ([]int, error) {
	ports := []int{}
	seen := map[int]bool{}
	for _, part := range strings.Split(value, ",") {
		part = py.Strip(part)
		port, err := strconv.Atoi(part)
		if len(part) == 0 || len(part) > 5 || strings.Trim(part, "0123456789") != "" || err != nil || port < 1 || port > 65535 {
			return nil, errs.Invalidf("MITA_MIERU_LISTEN_PORTS must be a comma-separated list of TCP ports")
		}
		if !seen[port] {
			seen[port] = true
			ports = append(ports, port)
		}
	}
	return ports, nil
}

func decodeObject(raw json.RawMessage) object {
	var value object
	if json.Unmarshal(raw, &value) != nil {
		return nil
	}
	return value
}

func rawValue(value any) json.RawMessage {
	return py.Marshal(value)
}

func MigrateUsers(users []object, now string) ([]object, bool, error) {
	changed := false
	for _, user := range users {
		if user == nil {
			return nil, false, errs.Invalidf("invalid user record")
		}
		if _, ok := user["proxy_outbound"]; ok {
			delete(user, "proxy_outbound")
			changed = true
		}
		for key, value := range map[string]any{"legacy_enabled": true, "device_limit": 0} {
			if _, ok := user[key]; !ok {
				user[key] = rawValue(value)
				changed = true
			}
		}
		var devices []object
		if json.Unmarshal(user["devices"], &devices) != nil || devices == nil {
			devices = []object{}
			changed = true
		}
		for _, device := range devices {
			if device == nil {
				return nil, false, errs.Invalidf("invalid device record")
			}
			if _, ok := device["first_seen"]; !ok {
				device["first_seen"] = device["last_seen"]
				if !py.Truthy(device["first_seen"]) {
					device["first_seen"] = rawValue(now)
				}
				changed = true
			}
			if _, ok := device["last_seen"]; !ok {
				device["last_seen"] = device["first_seen"]
				changed = true
			}
		}
		user["devices"] = rawValue(devices)
	}
	return users, changed, nil
}

func BuildConfig(users []object, settings object, ports []int, egress json.RawMessage) (map[string]any, error) {
	accounts := []map[string]any{}
	add := func(record object, key string, private bool) error {
		name, ok := py.String(record[key])
		password, valid := py.String(record["password"])
		if !ok || !valid || name == "" {
			return errs.Invalidf("invalid Mieru account")
		}
		accounts = append(accounts, map[string]any{
			"name": name, "password": password, "allowPrivateIP": private, "allowLoopbackIP": false,
		})
		return nil
	}
	for _, user := range users {
		private := py.Truthy(user["allow_private_ip"])
		if legacy, exists := user["legacy_enabled"]; !exists || py.Truthy(legacy) {
			if err := add(user, "username", private); err != nil {
				return nil, err
			}
		}
		var devices []object
		if raw, ok := user["devices"]; ok && json.Unmarshal(raw, &devices) != nil {
			return nil, errs.Invalidf("invalid Mieru device list")
		}
		for _, device := range devices {
			if err := add(device, "mita_username", private); err != nil {
				return nil, err
			}
		}
	}
	bindings := []map[string]any{}
	for _, port := range ports {
		if port < 1 || port > 65535 {
			return nil, errs.Invalidf("invalid Mieru listener port")
		}
		bindings = append(bindings, map[string]any{"port": port, "protocol": "TCP"})
	}
	if len(bindings) == 0 {
		return nil, errs.Invalidf("Mieru requires at least one listener")
	}
	dns := "PREFER_IPv4"
	if prefer, ok := settings["prefer_ipv4"]; ok && !py.Truthy(prefer) {
		dns = "USE_FIRST_IP"
	}
	level := settings["log_level"]
	if len(level) == 0 {
		level = rawValue("INFO")
	}
	result := map[string]any{"portBindings": bindings, "users": accounts,
		"loggingLevel": level, "dns": map[string]string{"dualStack": dns}}
	if len(egress) > 0 && string(egress) != "null" {
		if decodeObject(egress) == nil {
			return nil, errs.Invalidf("invalid Mieru egress")
		}
		result["egress"] = egress
	}
	return result, nil
}

var Commands = map[string]func(json.RawMessage) (any, error){
	"mieru-ports": func(raw json.RawMessage) (any, error) {
		var req struct{ Value string }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return Ports(req.Value)
	},
	"mieru-migrate-users": func(raw json.RawMessage) (any, error) {
		var req struct {
			Users []object
			Now   string
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		users, changed, err := MigrateUsers(req.Users, req.Now)
		return map[string]any{"users": users, "changed": changed}, err
	},
	"mieru-build-config": func(raw json.RawMessage) (any, error) {
		var req struct {
			Users    []object
			Settings object
			Ports    []int
			Egress   json.RawMessage
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return BuildConfig(req.Users, req.Settings, req.Ports, req.Egress)
	},
}
