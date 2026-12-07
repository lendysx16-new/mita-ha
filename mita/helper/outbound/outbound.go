package outbound

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"mita/helper/errs"
	"mita/helper/py"
)

type object = map[string]json.RawMessage

func text(raw json.RawMessage) string {
	value, _ := py.String(raw)
	return value
}

var required = map[string][]string{
	"vless": {"uuid"}, "vmess": {"uuid"}, "trojan": {"password"}, "hysteria2": {"password"},
	"shadowsocks": {"method", "password"}, "tuic": {"uuid"}, "mieru": {"username", "password", "transport"},
	"awg": {"private_key"},
}

func Validate(out object, size int) error {
	protocol := text(out["type"])
	if !py.IsString(out["type"]) {
		return errs.Invalidf("provide a share link or one sing-box outbound JSON object")
	}
	switch protocol {
	case "vless", "vmess", "trojan", "shadowsocks", "hysteria2", "hysteria", "tuic", "socks", "http", "mieru", "trusttunnel", "awg", "masque-client":
	default:
		return errs.Invalidf("unsupported awgm-box outbound type")
	}
	if _, ok := out["detour"]; ok {
		return errs.Invalidf("chaining outbounds with detour is not supported")
	}
	if protocol == "awg" {
		if raw, ok := out["useIntegratedTun"]; ok && string(raw) != "false" {
			return errs.Invalidf("AmneziaWG must use the userspace network stack (useIntegratedTun: false)")
		}
		var peers []json.RawMessage
		if !py.Truthy(out["address"]) || json.Unmarshal(out["peers"], &peers) != nil || len(peers) == 0 {
			return errs.Invalidf("AmneziaWG requires local addresses and peers")
		}
	} else {
		server := text(out["server"])
		if py.Strip(server) == "" || py.HasSpace(server) {
			return errs.Invalidf("the outbound needs a server hostname or IP")
		}
		port, valid := py.Int(out["server_port"])
		raw := string(out["server_port"])
		multi := protocol == "mieru" && (raw == "" || raw == "null" || raw == "0" || raw == "false" || raw == "0.0") && py.Truthy(out["server_ports"])
		if !multi && (!valid || py.Kind(out["server_port"]) == '"' || port < 1 || port > 65535) {
			return errs.Invalidf("the outbound needs server_port between 1 and 65535")
		}
	}
	if raw, ok := out["system"]; protocol == "masque-client" && ok && string(raw) != "false" {
		return errs.Invalidf("MASQUE must use its userspace network stack")
	}
	for _, key := range required[protocol] {
		if py.Strip(text(out[key])) == "" {
			return errs.Invalidf("%s outbound requires %s", protocol, key)
		}
	}
	if protocol == "mieru" && text(out["transport"]) != "TCP" && text(out["transport"]) != "UDP" {
		return errs.Invalidf("Mieru transport must be TCP or UDP")
	}
	if size > 64*1024 {
		return errs.Invalidf("the outbound configuration is too large")
	}
	return nil
}

func ValidName(name string) bool {
	if py.Len(name) < 1 || py.Len(name) > 64 || name != py.Strip(name) {
		return false
	}
	for _, r := range name {
		if !py.IsPrintable(r) && r != '\u200c' && r != '\u200d' {
			return false
		}
	}
	return true
}

func Allocate(ports []int) int {
	used := map[int]bool{}
	for _, port := range ports {
		used[port] = true
	}
	port := 1081
	for used[port] {
		port++
	}
	return port
}

type Entry struct {
	Name string
	Port int
}

func PlanAdd(name string, entries []Entry) (map[string]any, error) {
	name = py.Strip(name)
	if !ValidName(name) {
		return nil, errs.Invalidf("enter a name of up to 64 printable characters")
	}
	if len(entries) >= 32 {
		return nil, errs.Invalidf("at most 32 outbounds are supported")
	}
	ports := []int{}
	for _, entry := range entries {
		if entry.Name == name {
			return nil, errs.Invalidf("an outbound named %s already exists", py.Repr(name))
		}
		ports = append(ports, entry.Port)
	}
	if name == "router" {
		return nil, errs.Invalidf("an outbound named %s already exists", py.Repr(name))
	}
	password := make([]byte, 24)
	if _, err := rand.Read(password); err != nil {
		return nil, err
	}
	return map[string]any{"name": name, "port": Allocate(ports), "password": base64.RawURLEncoding.EncodeToString(password)}, nil
}

var Commands = map[string]func(json.RawMessage) (any, error){
	"outbound-validate": func(raw json.RawMessage) (any, error) {
		var req struct {
			Outbound json.RawMessage
			Size     int
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		var out object
		if json.Unmarshal(req.Outbound, &out) != nil || out == nil {
			return nil, errs.Invalidf("provide a share link or one sing-box outbound JSON object")
		}
		return nil, Validate(out, req.Size)
	},
	"outbound-name": func(raw json.RawMessage) (any, error) {
		var req struct{ Name json.RawMessage }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return ValidName(text(req.Name)), nil
	},
	"outbound-port": func(raw json.RawMessage) (any, error) {
		var req struct{ Ports []int }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return Allocate(req.Ports), nil
	},
	"outbound-add": func(raw json.RawMessage) (any, error) {
		var req struct {
			Name    json.RawMessage
			Entries []Entry
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return PlanAdd(text(req.Name), req.Entries)
	},
}

func lastLine(value []byte) string {
	lines := strings.Split(strings.TrimSpace(string(value)), "\n")
	line := []rune(lines[len(lines)-1])
	if len(line) > 300 {
		line = line[:300]
	}
	return fmt.Sprint(string(line))
}

func validateAWG(out object) error {
	var peers []json.RawMessage
	_ = json.Unmarshal(out["peers"], &peers)
	if key := text(out["header_protection_key"]); key != "" {
		decoded, err := base64.StdEncoding.DecodeString(key)
		if err != nil || len(decoded) != 32 {
			return errs.Invalidf("AmneziaWG header_protection_key must be a base64 32-byte key")
		}
		for _, field := range []string{"s1", "s2", "s3", "s4"} {
			if size, _ := py.Int(out[field]); size < 12 {
				return errs.Invalidf("AmneziaWG %s must be at least 12 when header_protection_key is set", field)
			}
		}
	}
	jmin, _ := py.Int(out["jmin"])
	jmax, _ := py.Int(out["jmax"])
	if jmin > 0 && jmax > 0 && jmin > jmax {
		return errs.Invalidf("AmneziaWG jmin must not exceed jmax")
	}
	for _, raw := range peers {
		peer := asObject(raw)
		port, _ := py.Int(peer["port"])
		if py.Strip(text(peer["address"])) == "" || port < 1 || port > 65535 || py.Strip(text(peer["public_key"])) == "" {
			return errs.Invalidf("each AmneziaWG peer needs an address, a port and a public_key")
		}
	}
	return nil
}
