package hysteria

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"mita/helper/errs"
	"mita/helper/outbound"
	"mita/helper/py"
)

type object = map[string]json.RawMessage

type Device struct {
	Username string `json:"mita_username"`
	Password string
}

type User struct {
	Username string
	Password string
	Legacy   *bool `json:"legacy_enabled"`
	Private  bool  `json:"allow_private_ip"`
	Devices  []Device
}

type Account struct {
	Password string
	Private  bool
}

func Accounts(users []User) map[string]Account {
	result := map[string]Account{}
	for _, user := range users {
		if user.Legacy == nil || *user.Legacy {
			result[user.Username] = Account{user.Password, user.Private}
		}
		for _, device := range user.Devices {
			result[device.Username] = Account{device.Password, user.Private}
		}
	}
	return result
}

func Authenticate(auth string, users []User) string {
	if len(auth) == 0 || len(auth) > 4096 || strings.ContainsAny(auth, "\r\n=") {
		return ""
	}
	data, err := base64.RawURLEncoding.DecodeString(auth)
	if err != nil || !utf8.Valid(data) {
		return ""
	}
	var credentials []json.RawMessage
	if json.Unmarshal(data, &credentials) != nil || len(credentials) != 2 {
		return ""
	}
	username, uok := py.String(credentials[0])
	password, pok := py.String(credentials[1])
	if !uok || !pok || username == "" || loneSurrogate(credentials[0]) || loneSurrogate(credentials[1]) {
		return ""
	}
	for _, user := range users {
		if (user.Legacy == nil || *user.Legacy) && equal(username, user.Username) {
			if equal(password, user.Password) {
				return username
			}
			return ""
		}
		for _, device := range user.Devices {
			if equal(username, device.Username) {
				if equal(password, device.Password) {
					return username
				}
				return ""
			}
		}
	}
	return ""
}

func loneSurrogate(raw json.RawMessage) bool {
	pendingHigh := false
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			if pendingHigh {
				return true
			}
			continue
		}
		i++
		if i >= len(raw) || raw[i] != 'u' || i+4 >= len(raw) {
			if pendingHigh {
				return true
			}
			continue
		}
		var code uint64
		for _, c := range raw[i+1 : i+5] {
			code <<= 4
			switch {
			case c >= '0' && c <= '9':
				code |= uint64(c - '0')
			case c >= 'a' && c <= 'f':
				code |= uint64(c-'a') + 10
			case c >= 'A' && c <= 'F':
				code |= uint64(c-'A') + 10
			}
		}
		i += 4
		switch {
		case code >= 0xD800 && code <= 0xDBFF:
			if pendingHigh {
				return true
			}
			pendingHigh = true
		case code >= 0xDC00 && code <= 0xDFFF:
			if !pendingHigh {
				return true
			}
			pendingHigh = false
		default:
			if pendingHigh {
				return true
			}
		}
	}
	return pendingHigh
}

func equal(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func text(raw json.RawMessage) string {
	value, _ := py.String(raw)
	return value
}

func Config(settings object, users []User, cert, key string) (map[string]any, error) {
	port := int64(443)
	if raw, ok := settings["hysteria2_port"]; ok {
		var valid bool
		port, valid = py.Int(raw)
		if !valid || port < 1 || port > 65535 {
			return nil, errs.Invalidf("invalid Hysteria 2 UDP port")
		}
	}
	if cert == "" {
		cert = "/certs/fullchain.pem"
	}
	if key == "" {
		key = "/certs/privkey.pem"
	}
	allowed := []string{}
	for name, account := range Accounts(users) {
		if account.Private {
			allowed = append(allowed, name)
		}
	}
	sort.Strings(allowed)
	private := "(cidr(\"10.0.0.0/8\") || cidr(\"172.16.0.0/12\") || cidr(\"192.168.0.0/16\") || cidr(\"169.254.0.0/16\") || cidr(\"100.64.0.0/10\") || cidr(\"fc00::/7\") || cidr(\"fe80::/10\"))"
	if len(allowed) > 0 {
		values := make([]py.Value, len(allowed))
		for i, name := range allowed {
			values[i] = name
		}
		private += " && !(auth.id in " + string(py.DumpsSorted(values)) + ")"
	}
	rules := []map[string]string{
		{"outbound": "reject", "match": "cidr(\"127.0.0.0/8\") || cidr(\"::1/128\") || cidr(\"0.0.0.0/8\") || cidr(\"::/128\") || cidr(\"::ffff:127.0.0.0/104\")"},
		{"outbound": "reject", "match": private},
	}
	final := text(settings["routing_final"])
	var egress object
	_ = json.Unmarshal(settings["egress"], &egress)
	router := py.Truthy(settings["outbounds"]) || py.Truthy(egress["rules"]) || (final != "" && final != "direct")
	outbounds := []map[string]any{{"name": "direct", "type": "direct"}}
	target := "direct"
	if router {
		target = "router"
		password := text(settings["router_password"])
		if password == "" {
			var entries []object
			_ = json.Unmarshal(settings["outbounds"], &entries)
			secrets := []string{}
			for _, entry := range entries {
				secrets = append(secrets, text(entry["password"]))
			}
			sort.Strings(secrets)
			values := make([]py.Value, len(secrets))
			for i, secret := range secrets {
				values[i] = secret
			}
			digest := sha256.Sum256(append([]byte("mita-router:"), py.DumpsSorted(values)...))
			password = hex.EncodeToString(digest[:])[:32]
		}
		outbounds = []map[string]any{{"name": "router", "type": "socks5", "socks5": map[string]string{
			"addr": "127.0.0.1:1180", "username": "mita", "password": password,
		}}}
		if outbound.DomainStatsEnabled() {
			names := make([]string, 0, len(Accounts(users)))
			for name := range Accounts(users) {
				if name != "" && len(name) <= 128 {
					names = append(names, name)
				}
			}
			sort.Strings(names)
			for i, name := range names {
				tag := fmt.Sprintf("account-%d", i)
				username, credential := outbound.RouterAccount(name, password)
				outbounds = append(outbounds, map[string]any{"name": tag, "type": "socks5", "socks5": map[string]string{
					"addr": "127.0.0.1:1180", "username": username, "password": credential,
				}})
				rules = append(rules, map[string]string{"outbound": tag, "match": "auth.id == " + string(py.Marshal(name))})
			}
		}
	}
	rules = append(rules, map[string]string{"outbound": target})
	return map[string]any{
		"listen": fmt.Sprintf(":%d", port),
		"tls":    map[string]string{"cert": cert, "key": key},
		"auth": map[string]any{"type": "http", "http": map[string]string{
			"url": "http://127.0.0.1:8097/auth/" + text(settings["hysteria2_auth_secret"]),
		}},
		"trafficStats": map[string]string{"listen": "127.0.0.1:9090", "secret": text(settings["hysteria2_stats_secret"])},
		"outbounds":    outbounds,
		"acl":          map[string]any{"rules": rules},
	}, nil
}

var Commands = map[string]func(json.RawMessage) (any, error){
	"hy2-config": func(raw json.RawMessage) (any, error) {
		var req struct {
			Settings object
			Users    []User
			Cert     string
			Key      string
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return Config(req.Settings, req.Users, req.Cert, req.Key)
	},
	"hy2-authenticate": func(raw json.RawMessage) (any, error) {
		var req struct {
			Auth  string
			Users []User
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return Authenticate(req.Auth, req.Users), nil
	},
}
