package mieru

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"mita/helper/database"
	"mita/helper/egress"
	"mita/helper/errs"
	"mita/helper/py"
	"mita/helper/store"
)

func settingText(settings object, key string) string {
	value, _ := py.String(settings[key])
	return value
}

func ManagedEgress(settings object, available bool) (json.RawMessage, error) {
	var entries []object
	if raw, ok := settings["outbounds"]; ok && string(raw) != "null" {
		if json.Unmarshal(raw, &entries) != nil {
			return nil, errs.Invalidf("invalid outbound settings")
		}
	}
	var rawEgress object
	_ = json.Unmarshal(settings["egress"], &rawEgress)
	final := settingText(settings, "routing_final")
	if !available || (len(entries) == 0 && !py.Truthy(rawEgress["rules"]) && (final == "" || final == "direct")) {
		return nil, nil
	}
	names, passwords := []string{}, []string{}
	for _, entry := range entries {
		names = append(names, settingText(entry, "name"))
		passwords = append(passwords, settingText(entry, "password"))
	}
	if _, err := egress.Policies(settings["egress"], names); err != nil {
		return nil, err
	}
	if _, err := egress.NormalizeFinal(settings["routing_final"], names); err != nil {
		return nil, err
	}
	via, dsn := settingText(settings, "postgres_outbound"), settingText(settings, "postgres_dsn")
	if via != "" && strings.TrimSpace(dsn) != "" {
		found := false
		for _, name := range names {
			if name == via {
				found = true
			}
		}
		if !found {
			return nil, errs.Invalidf("the PostgreSQL connection uses an undefined outbound")
		}
		if _, err := database.ForwardTarget(dsn); err != nil {
			return nil, err
		}
	}
	password := settingText(settings, "router_password")
	if password == "" {
		sort.Strings(passwords)
		values := make([]py.Value, len(passwords))
		for i, value := range passwords {
			values[i] = value
		}
		digest := sha256.Sum256(append([]byte("mita-router:"), py.DumpsSorted(values)...))
		password = hex.EncodeToString(digest[:])[:32]
	}
	return py.Marshal(map[string]any{
		"proxies": []map[string]any{{"name": "router", "protocol": "SOCKS5_PROXY_PROTOCOL", "host": "127.0.0.1",
			"port": 1180, "socks5Authentication": map[string]string{"user": "mita", "password": password}}},
		"rules": []map[string]any{{"domainNames": []string{"*"}, "ipRanges": []string{"*"}, "action": "PROXY", "proxyNames": []string{"router"}}},
	}), nil
}

func ApplyUserState(root string, updated, previous []object, settings object, reload func() (bool, string, error)) (string, error) {
	portsValue, exists := os.LookupEnv("MITA_MIERU_LISTEN_PORTS")
	if !exists {
		portsValue = "2022"
	}
	ports, err := Ports(portsValue)
	if err != nil {
		return "", err
	}
	managed, err := ManagedEgress(settings, syscall.Access("/usr/local/bin/awgm-box", 1) == nil)
	if err != nil {
		return "", err
	}
	for _, users := range [][]object{updated, previous} {
		if _, err := BuildConfig(users, settings, ports, managed); err != nil {
			return "", err
		}
	}
	path := filepath.Join(root, "users.json")
	configPath := filepath.Join(root, "mita-server.json")
	return PersistAndReload(transaction{Path: path, Updated: py.Marshal(updated), Previous: py.Marshal(previous)}, func() (outcome, error) {
		raw, err := store.Read(path, nil, true)
		if err != nil {
			return outcome{}, err
		}
		var users []object
		if json.Unmarshal(raw, &users) != nil || users == nil {
			return outcome{}, errors.New("invalid users")
		}
		config, err := BuildConfig(users, settings, ports, managed)
		if err != nil {
			return outcome{}, err
		}
		if err := store.Write(configPath, py.Marshal(config)); err != nil {
			return outcome{}, err
		}
		ok, output, err := reload()
		return outcome{OK: ok, Output: output}, err
	})
}

func ReloadNative() (bool, string, error) {
	result, err := Reload(context.Background(), "/usr/bin/mita")
	return result.OK, result.Output, err
}

func ApplySettingsState(root string, users []object, updated, previous object, reload func() (bool, string, error)) (string, error) {
	portsValue, exists := os.LookupEnv("MITA_MIERU_LISTEN_PORTS")
	if !exists {
		portsValue = "2022"
	}
	ports, err := Ports(portsValue)
	if err != nil {
		return "", err
	}
	available := syscall.Access("/usr/local/bin/awgm-box", 1) == nil
	configs := map[string]json.RawMessage{}
	for _, settings := range []object{previous, updated} {
		managed, err := ManagedEgress(settings, available)
		if err != nil {
			return "", err
		}
		config, err := BuildConfig(users, settings, ports, managed)
		if err != nil {
			return "", err
		}
		configs[string(py.Marshal(settings))] = py.Marshal(config)
	}
	path := filepath.Join(root, "settings.json")
	configPath := filepath.Join(root, "mita-server.json")
	return PersistAndReload(transaction{Path: path, Updated: py.Marshal(updated), Previous: py.Marshal(previous)}, func() (outcome, error) {
		raw, err := store.Read(path, nil, true)
		if err != nil {
			return outcome{}, err
		}
		settings := decodeObject(raw)
		config, ok := configs[string(py.Marshal(settings))]
		if !ok {
			return outcome{}, errors.New("unexpected settings during Mieru reload")
		}
		if err := store.Write(configPath, config); err != nil {
			return outcome{}, err
		}
		ok, output, err := reload()
		return outcome{OK: ok, Output: output}, err
	})
}
