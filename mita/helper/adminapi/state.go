package adminapi

import (
	"encoding/json"
	"strconv"

	"mita/helper/errs"
	"mita/helper/mieru"
	"mita/helper/py"
)

func PublicOutbound(entry object) (object, error) {
	result := object{}
	for _, key := range []string{"name", "outbound", "port"} {
		value, ok := entry[key]
		if !ok {
			return nil, errs.Invalidf("invalid outbound settings")
		}
		result[key] = value
	}
	if raw := entry["subscription"]; py.Truthy(raw) {
		var binding object
		if json.Unmarshal(raw, &binding) != nil || binding == nil {
			return nil, errs.Invalidf("invalid subscription settings")
		}
		projected := object{
			"checked_at": getOr(binding, "checked_at", nil),
			"error":      getOr(binding, "error", nil),
			"refresh":    getOr(binding, "refresh", true),
		}
		if py.Truthy(binding["server_name"]) {
			projected["server_name"] = binding["server_name"]
		}
		result["subscription"] = py.Marshal(projected)
	}
	return result, nil
}

func geoCount(raw json.RawMessage) (int64, error) {
	if !py.Truthy(raw) {
		return 0, nil
	}
	if py.Kind(raw) == '[' {
		var values []json.RawMessage
		if err := json.Unmarshal(raw, &values); err != nil {
			return 0, err
		}
		return int64(len(values)), nil
	}
	if value, ok := py.Int(raw); ok {
		return value, nil
	}
	if value, ok := py.String(raw); ok {
		return strconv.ParseInt(py.Strip(value), 10, 64)
	}
	return 0, errs.Invalidf("invalid Geo snapshot count")
}

func PublicSettings(settings object) (object, error) {
	result := copyFields(settings)
	for _, key := range []string{"inbound_secret", "router_password", "hysteria2_auth_secret", "hysteria2_stats_secret"} {
		delete(result, key)
	}
	ports, err := mieru.ListenPorts()
	if err != nil {
		return nil, err
	}
	result["mieru_listen_ports"] = py.Marshal(ports)
	result["mieru_enabled"] = getOr(settings, "mieru_enabled", true)
	result["hysteria2_sni"] = getOr(settings, "public_mieru_host", "")
	if !py.Truthy(result["postgres_outbound"]) {
		result["postgres_outbound"] = py.Marshal("")
	}
	if !py.Truthy(result["routing_final"]) {
		result["routing_final"] = py.Marshal("direct")
	}
	var entries []object
	if raw := settings["outbounds"]; py.Truthy(raw) {
		if json.Unmarshal(raw, &entries) != nil {
			return nil, errs.Invalidf("invalid outbound settings")
		}
	}
	public := make([]object, 0, len(entries))
	for _, entry := range entries {
		item, err := PublicOutbound(entry)
		if err != nil {
			return nil, err
		}
		public = append(public, item)
	}
	result["outbounds"] = py.Marshal(public)
	snapshots := map[string]object{}
	if raw := settings["geo_snapshots"]; py.Truthy(raw) {
		if json.Unmarshal(raw, &snapshots) != nil {
			return nil, errs.Invalidf("invalid Geo snapshots")
		}
	}
	geo := map[string]object{}
	for url, snap := range snapshots {
		domains, err := geoCount(snap["domains"])
		if err != nil {
			return nil, err
		}
		ranges, err := geoCount(snap["ip_ranges"])
		if err != nil {
			return nil, err
		}
		geo[url] = object{
			"domains":    py.Marshal(domains),
			"ip_ranges":  py.Marshal(ranges),
			"updated_at": getOr(snap, "updated_at", nil),
			"source":     getOr(snap, "source", "json"),
		}
	}
	result["geo_snapshots"] = py.Marshal(geo)
	return result, nil
}

func init() {
	Commands["admin-public-users"] = func(raw json.RawMessage) (any, error) {
		var req struct {
			Users    []object
			Settings object
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		users := make([]object, 0, len(req.Users))
		for _, user := range req.Users {
			projected, err := PublicUser(user, req.Settings)
			if err != nil {
				return nil, err
			}
			users = append(users, projected)
		}
		return users, nil
	}
	Commands["admin-public-outbound"] = func(raw json.RawMessage) (any, error) {
		var req struct{ Entry object }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return PublicOutbound(req.Entry)
	}
	Commands["admin-public-settings"] = func(raw json.RawMessage) (any, error) {
		var req struct{ Settings object }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return PublicSettings(req.Settings)
	}
}
