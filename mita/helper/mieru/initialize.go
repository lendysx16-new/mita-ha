package mieru

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"mita/helper/errs"
	"mita/helper/geo"
	"mita/helper/outbound"
	"mita/helper/py"
	"mita/helper/store"
)

func secret(length int) (string, error) {
	data := make([]byte, length)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func objectList(raw json.RawMessage) []object {
	var value []object
	_ = json.Unmarshal(raw, &value)
	if value == nil {
		return []object{}
	}
	return value
}

func stringList(raw json.RawMessage) []string {
	var value []string
	_ = json.Unmarshal(raw, &value)
	if value == nil {
		return []string{}
	}
	return value
}

func objectOrEmpty(raw json.RawMessage) object {
	value := decodeObject(raw)
	if value == nil {
		return object{}
	}
	return value
}

func appendLegacy(entries []object, name string, config object, password string) ([]object, error) {
	ports := []int{}
	for _, entry := range entries {
		if settingText(entry, "name") == name {
			return entries, nil
		}
		port, valid := py.Int(entry["port"])
		if !valid || port < 1 || port > 65535 {
			return nil, errs.Invalidf("invalid saved outbound port")
		}
		ports = append(ports, int(port))
	}
	if password == "" {
		var err error
		password, err = secret(24)
		if err != nil {
			return nil, err
		}
	}
	return append(entries, object{
		"name": py.Marshal(name), "outbound": py.Marshal(config),
		"port": py.Marshal(outbound.Allocate(ports)), "password": py.Marshal(password),
	}), nil
}

func MigrateLegacy(settings object) (bool, error) {
	raw := settings["sing_box"]
	delete(settings, "sing_box")
	if !py.Truthy(raw) {
		return false, nil
	}
	old := decodeObject(raw)
	if old == nil {
		return false, errs.Invalidf("invalid legacy sing-box settings")
	}
	entries := objectList(settings["outbounds"])
	if config := decodeObject(old["outbound"]); config != nil {
		var err error
		entries, err = appendLegacy(entries, "managed-sing-box", config, settingText(old, "password"))
		if err != nil {
			return false, err
		}
	}
	settings["outbounds"] = py.Marshal(entries)
	domains, ranges, urls := stringList(old["domains"]), stringList(old["ip_ranges"]), stringList(old["geo_urls"])
	if len(domains)+len(ranges)+len(urls) > 0 {
		egress := objectOrEmpty(settings["egress"])
		if _, ok := egress["proxies"]; !ok {
			egress["proxies"] = py.Marshal([]object{})
		}
		rules := []object{}
		const limit = 4096
		chunks := max(1, (max(len(domains), len(ranges))+limit-1)/limit)
		for index := 0; index < chunks; index++ {
			name := "sing-box"
			if index > 0 {
				name = fmt.Sprintf("sing-box (%d)", index+1)
			}
			rule := object{
				"name": py.Marshal(name), "action": py.Marshal("PROXY"), "proxyNames": py.Marshal([]string{"managed-sing-box"}),
				"domainNames": py.Marshal(domains[min(index*limit, len(domains)):min((index+1)*limit, len(domains))]),
				"ipRanges":    py.Marshal(ranges[min(index*limit, len(ranges)):min((index+1)*limit, len(ranges))]),
			}
			if index == 0 && len(urls) > 0 {
				rule["geoUrls"] = py.Marshal(urls)
			}
			rules = append(rules, rule)
		}
		egress["rules"] = py.Marshal(append(rules, objectList(egress["rules"])...))
		settings["egress"] = py.Marshal(egress)
		if snapshot := decodeObject(old["geo_snapshot"]); len(urls) > 0 && len(snapshot) > 0 {
			snapshots := objectOrEmpty(settings["geo_snapshots"])
			value := object{"domains": py.Marshal(stringList(snapshot["domains"])), "ip_ranges": py.Marshal(stringList(snapshot["ip_ranges"])), "skipped": py.Marshal(stringList(snapshot["skipped"])), "updated_at": json.RawMessage("null")}
			if raw, ok := old["geo_updated_at"]; ok {
				value["updated_at"] = raw
			}
			snapshots[urls[0]] = py.Marshal(value)
			settings["geo_snapshots"] = py.Marshal(snapshots)
		}
	}
	return true, nil
}

func withoutWildcard(values []string) ([]string, bool) {
	result := []string{}
	changed := false
	for _, value := range values {
		if value == "*" {
			changed = true
		} else {
			result = append(result, value)
		}
	}
	return result, changed
}

func MigrateRouter(settings object, root string) (bool, error) {
	changed := false
	if egress := decodeObject(settings["egress"]); egress != nil {
		entries := objectList(settings["outbounds"])
		for _, proxy := range objectList(egress["proxies"]) {
			name, ok := py.String(proxy["name"])
			if !ok {
				continue
			}
			config := object{"type": py.Marshal("socks"), "version": py.Marshal("5"), "server": proxy["host"], "server_port": proxy["port"]}
			auth := decodeObject(proxy["socks5Authentication"])
			if py.Truthy(auth["user"]) {
				config["username"] = auth["user"]
				config["password"] = py.Marshal(settingText(auth, "password"))
			}
			var err error
			entries, err = appendLegacy(entries, name, config, "")
			if err != nil {
				return false, err
			}
		}
		settings["outbounds"] = py.Marshal(entries)
		if py.Truthy(egress["proxies"]) {
			egress["proxies"] = py.Marshal([]object{})
			changed = true
		}
		kept := []object{}
		for _, rule := range objectList(egress["rules"]) {
			if rule == nil {
				continue
			}
			proxies := stringList(rule["proxyNames"])
			if len(proxies) > 1 {
				proxies = proxies[:1]
				rule["proxyNames"] = py.Marshal(proxies)
				changed = true
			}
			domains, domainChanged := withoutWildcard(stringList(rule["domainNames"]))
			ranges, rangeChanged := withoutWildcard(stringList(rule["ipRanges"]))
			if domainChanged || rangeChanged {
				changed = true
				rule["domainNames"], rule["ipRanges"] = py.Marshal(domains), py.Marshal(ranges)
				if len(domains)+len(ranges)+len(stringList(rule["geoUrls"])) == 0 {
					if !py.Truthy(settings["routing_final"]) {
						final := "direct"
						switch settingText(rule, "action") {
						case "REJECT":
							final = "block"
						case "PROXY":
							if len(proxies) > 0 {
								final = proxies[0]
							}
						}
						settings["routing_final"] = py.Marshal(final)
					}
					continue
				}
			}
			kept = append(kept, rule)
		}
		egress["rules"] = py.Marshal(kept)
		settings["egress"] = py.Marshal(egress)
	}
	snapshots := decodeObject(settings["geo_snapshots"])
	for url, raw := range snapshots {
		snapshot := decodeObject(raw)
		if py.Kind(snapshot["domains"]) != '[' && py.Kind(snapshot["ip_ranges"]) != '[' {
			continue
		}
		rule := object{}
		if py.Truthy(snapshot["domains"]) {
			rule["domain_suffix"] = snapshot["domains"]
		}
		if py.Truthy(snapshot["ip_ranges"]) {
			rule["ip_cidr"] = snapshot["ip_ranges"]
		}
		if len(rule) == 0 {
			delete(snapshots, url)
		} else {
			value, err := py.ParseValue(py.Marshal(map[string]any{"version": 2, "rules": []object{rule}}))
			if err != nil {
				return false, err
			}
			file, digest, err := geo.StoreRuleSet(value, root)
			if err != nil {
				return false, err
			}
			domains, ranges := geo.Counts(value)
			source := "json"
			if raw, exists := snapshot["source"]; exists {
				source, _ = py.String(raw)
			}
			stamp := snapshot["updated_at"]
			if stamp == nil {
				stamp = json.RawMessage("null")
			}
			snapshots[url] = py.Marshal(map[string]any{"source": source, "updated_at": stamp, "sha256": digest, "file": file, "domains": domains, "ip_ranges": ranges})
		}
		changed = true
	}
	if snapshots != nil {
		settings["geo_snapshots"] = py.Marshal(snapshots)
	}
	if _, ok := settings["router_password"]; !ok {
		password, err := secret(24)
		if err != nil {
			return false, err
		}
		settings["router_password"] = py.Marshal(password)
		changed = true
	}
	return changed, nil
}

func envDefault(key, fallback string) string {
	if value, ok := os.LookupEnv(key); ok {
		return value
	}
	return fallback
}

func envPort(key string, fallback int) (int, error) {
	port, err := strconv.Atoi(strings.TrimSpace(envDefault(key, strconv.Itoa(fallback))))
	if err != nil || port < 1 || port > 65535 {
		return 0, errs.Invalidf("%s must be an integer between 1 and 65535", key)
	}
	return port, nil
}

func Initialize(root string, available bool) ([]string, error) {
	logs := []string{}
	if _, err := os.Stat(filepath.Join(root, ".restore-in-progress")); err == nil {
		return nil, errs.Invalidf("restore was interrupted; rerun the restore command before starting Mita")
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	usersPath, settingsPath := filepath.Join(root, "users.json"), filepath.Join(root, "settings.json")
	raw, err := store.Read(usersPath, nil, true)
	if err != nil {
		return nil, err
	}
	var users []object
	if raw == nil {
		password, err := secret(24)
		if err != nil {
			return nil, err
		}
		token, err := secret(24)
		if err != nil {
			return nil, err
		}
		raw = py.Marshal([]map[string]any{{"username": "change-me", "password": password, "token": token,
			"allow_private_ip": false, "allow_loopback_ip": false, "legacy_enabled": true, "device_limit": 0, "devices": []object{}}})
		if err := store.Write(usersPath, raw); err != nil {
			return nil, err
		}
	}
	if json.Unmarshal(raw, &users) != nil || users == nil {
		return nil, errs.Invalidf("users.json has an invalid structure; restore it from a backup")
	}
	for _, user := range users {
		if !py.IsString(user["username"]) {
			return nil, errs.Invalidf("users.json has an invalid structure; restore it from a backup")
		}
		if settingText(user, "password") == "change-this-password" {
			logs = append(logs, fmt.Sprintf("[init] WARNING: user '%s' still uses the public placeholder password; reset it in the admin UI", settingText(user, "username")))
		}
	}
	users, changed, err := MigrateUsers(users, time.Now().UTC().Format("2006-01-02T15:04:05.000000Z"))
	if err != nil {
		return nil, err
	}
	if changed {
		if err := store.Write(usersPath, py.Marshal(users)); err != nil {
			return nil, err
		}
	}
	raw, err = store.Read(settingsPath, nil, true)
	if err != nil {
		return nil, err
	}
	settings := object{}
	newSettings := raw == nil
	if newSettings {
		publicPort, err := envPort("MITA_PUBLIC_PORT", 2022)
		if err != nil {
			return nil, err
		}
		hy2Port, err := envPort("MITA_HY2_PORT", 443)
		if err != nil {
			return nil, err
		}
		host := strings.TrimSpace(envDefault("MITA_PUBLIC_HOST", "localhost"))
		if host == "" {
			host = "localhost"
		}
		settings = decodeObject(py.Marshal(map[string]any{
			"public_mieru_host": host, "public_mieru_port": publicPort,
			"subscription_base_url": strings.TrimRight(envDefault("MITA_SUBSCRIPTION_BASE_URL", "http://localhost:8099"), "/"),
			"log_level":             "INFO", "prefer_ipv4": true, "default_allow_private_ip": false, "default_allow_loopback_ip": false,
			"postgres_dsn": strings.TrimSpace(os.Getenv("MITA_POSTGRES_DSN")), "contact_email": "",
			"hysteria2_enabled": false, "hysteria2_host": strings.TrimSpace(os.Getenv("MITA_HY2_HOST")),
			"hysteria2_port": hy2Port, "hysteria2_sni": "",
		}))
	} else if json.Unmarshal(raw, &settings) != nil || settings == nil {
		return nil, errs.Invalidf("settings.json has an invalid structure; restore it from a backup")
	}
	changed = newSettings
	for _, key := range []string{"hysteria2_auth_secret", "hysteria2_stats_secret"} {
		if !py.Truthy(settings[key]) {
			value, err := secret(32)
			if err != nil {
				return nil, err
			}
			settings[key] = py.Marshal(value)
			changed = true
		}
	}
	legacy, err := MigrateLegacy(settings)
	if err != nil {
		return nil, err
	}
	moved, err := MigrateRouter(settings, root)
	if err != nil {
		return nil, err
	}
	if legacy || moved {
		logs = append(logs, "[init] routing settings moved to the sing-box router model")
	}
	ports, err := Ports(envDefault("MITA_MIERU_LISTEN_PORTS", "2022"))
	if err != nil {
		return nil, err
	}
	managed, err := ManagedEgress(settings, available)
	if err != nil {
		return nil, err
	}
	config, err := BuildConfig(users, settings, ports, managed)
	if err != nil {
		return nil, err
	}
	if changed || legacy || moved {
		if err := store.Write(settingsPath, py.Marshal(settings)); err != nil {
			return nil, err
		}
	}
	return logs, store.Write(filepath.Join(root, "mita-server.json"), py.Marshal(config))
}

func init() {
	Commands["mieru-initialize"] = func(raw json.RawMessage) (any, error) {
		var req struct {
			Root      string
			Available *bool
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		available := syscall.Access("/usr/local/bin/awgm-box", 1) == nil
		if req.Available != nil {
			available = *req.Available
		}
		return Initialize(req.Root, available)
	}
	for name, migrate := range map[string]func(object, string) (bool, error){
		"mieru-migrate-legacy": func(settings object, _ string) (bool, error) { return MigrateLegacy(settings) },
		"mieru-migrate-router": MigrateRouter,
	} {
		migrate := migrate
		Commands[name] = func(raw json.RawMessage) (any, error) {
			var req struct {
				Settings object
				Root     string
			}
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			changed, err := migrate(req.Settings, req.Root)
			return map[string]any{"settings": req.Settings, "changed": changed}, err
		}
	}
}
