package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"mita/helper/adminapi"
	"mita/helper/geo"
	"mita/helper/hysteria"
	"mita/helper/outbound"
	"mita/helper/py"
)

func write(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0600)
}

func router(root string) error {
	const uuid = "11111111-1111-4111-8111-111111111111"
	realityBytes, wgBytes := make([]byte, 32), make([]byte, 32)
	for i := range realityBytes {
		realityBytes[i], wgBytes[i] = byte(i+1), byte(i+32)
	}
	realityKey := base64.RawURLEncoding.EncodeToString(realityBytes)
	wgKey := base64.StdEncoding.EncodeToString(wgBytes)
	vmess := py.Marshal(map[string]string{
		"v": "2", "ps": "vmess", "add": "vmess.example", "port": "443", "id": uuid, "aid": "0",
		"net": "ws", "host": "cdn.example", "path": "/vm", "tls": "tls", "sni": "vmess.example",
	})
	extra := url.QueryEscape(string(py.Marshal(map[string]any{
		"xmux": map[string]string{"maxConcurrency": "16-32"}, "xPaddingBytes": "100-1000",
	})))
	links := []struct {
		name  string
		value any
	}{
		{"hy2", "hysteria2://pass@hy.example:8443/?sni=hy.example&fp=firefox&obfs=salamander&obfs-password=ob#hy2"},
		{"reality", "vless://" + uuid + "@reality.example:443?security=reality&sni=www.example.com&fp=chrome&pbk=" + realityKey + "&sid=ab12&flow=xtls-rprx-vision&type=tcp#reality"},
		{"vless-ws", "vless://" + uuid + "@ws.example:443?security=tls&sni=ws.example&type=ws&path=%2Fws&host=cdn.example#ws"},
		{"vless-grpc", "vless://" + uuid + "@grpc.example:443?security=tls&sni=grpc.example&type=grpc&serviceName=gs#grpc"},
		{"trojan", "trojan://secret@trojan.example:443?sni=trojan.example&type=ws&path=%2Ft#trojan"},
		{"ss", "ss://" + base64.RawURLEncoding.EncodeToString([]byte("chacha20-ietf-poly1305:sspass")) + "@ss.example:8388#ss"},
		{"tuic", "tuic://" + uuid + ":tpass@tuic.example:443?congestion_control=bbr&alpn=h3&sni=tuic.example#tuic"},
		{"vmess", "vmess://" + base64.StdEncoding.EncodeToString(vmess)},
		{"socks", "socks5://user:pass@socks.example:1080#socks"},
		{"xhttp", "vless://" + uuid + "@xhttp.example:443?security=tls&sni=xhttp.example&type=xhttp&path=%2Fx&mode=auto&extra=" + extra + "#xhttp"},
		{"mieru", map[string]any{"type": "mieru", "server": "mieru.example", "server_port": 2022, "transport": "TCP", "username": "user", "password": "pass"}},
		{"awg", map[string]any{"type": "awg", "private_key": wgKey, "address": []string{"10.8.0.2/32"}, "jc": 4, "jmin": 40, "jmax": 70,
			"peers": []map[string]any{{"address": "awg.example", "port": 51820, "public_key": wgKey, "allowed_ips": []string{"0.0.0.0/0", "::/0"}}}}},
		{"awg31", "[Interface]\nPrivateKey = " + wgKey + "\nAddress = 10.9.0.2/32, fd00::2/128\nMTU = 1280\nJc = 4\nJmin = 40\nJmax = 70\nS1 = 15\nS2 = 16\nS3 = 17\nS4 = 18\nH1 = 100-200\nH2 = 300-400\nH3 = 500-600\nH4 = 700-800\nI1 = <b 0xf6ab3267fa><r 10>\nHeaderProtectionKey = " + wgKey + "\nContentPaddingAddition = 0-16\nRekeyAfterTime = 100-140\nRandomTrailers = true\nDisableCookies = true\n\n[Peer]\nPublicKey = " + wgKey + "\nPresharedKey = " + wgKey + "\nEndpoint = awg31.example:51821\nAllowedIPs = 0.0.0.0/0, ::/0\nPersistentKeepalive = 20-30\n"},
	}
	entries := []map[string]any{}
	for i, link := range links {
		config, _, err := outbound.ParseOutbound(py.Marshal(link.value))
		if err != nil {
			return fmt.Errorf("%s: %w", link.name, err)
		}
		entries = append(entries, map[string]any{"name": link.name, "outbound": config, "port": 1081 + i, "password": "local-" + link.name})
	}
	categories, err := geo.Commands["geo-normalize-urls"](py.Marshal(map[string]any{"urls": []string{"geosite:ci-example"}}))
	if err != nil {
		return err
	}
	var urls []string
	if json.Unmarshal(py.Marshal(categories), &urls) != nil || len(urls) != 1 {
		return errors.New("invalid Geo category")
	}
	category := urls[0]
	rules, err := py.ParseValue(json.RawMessage(`{"version":2,"rules":[{"domain":["exact.example"],"domain_suffix":["suffix.example"],"domain_keyword":["keyword"],"domain_regex":["^cdn[0-9]+\\.example$"]},{"ip_cidr":["198.51.100.0/24","2001:db8::/32"]}]}`))
	if err != nil {
		return err
	}
	file, digest, err := geo.StoreRuleSet(rules, root)
	if err != nil {
		return err
	}
	domains, ranges := geo.Counts(rules)
	settings := map[string]any{
		"router_password": "router-secret", "outbounds": entries,
		"egress": map[string]any{"proxies": []any{}, "rules": []map[string]any{
			{"name": "Russia", "domainNames": []string{"ru", "su", "xn--p1ai"}, "ipRanges": []string{"203.0.113.0/24"}, "geoUrls": []string{category}, "action": "DIRECT"},
			{"name": "Ads", "domainNames": []string{"ads.example"}, "action": "REJECT"},
			{"name": "Streaming", "domainNames": []string{"video.example"}, "action": "PROXY", "proxyNames": []string{"hy2"}},
			{"name": "Work", "ipRanges": []string{"192.0.2.0/24"}, "action": "PROXY", "proxyNames": []string{"reality"}},
		}},
		"geo_snapshots": map[string]any{category: map[string]any{"source": "json", "sha256": digest, "file": file, "domains": domains, "ip_ranges": ranges}},
		"routing_final": "trojan", "postgres_dsn": "postgresql://mita:secret@db.example:5432/mita?sslmode=require", "postgres_outbound": "vless-ws",
	}
	var cfg map[string]json.RawMessage
	if err := json.Unmarshal(py.Marshal(settings), &cfg); err != nil {
		return err
	}
	controller := adminapi.NewRoutingController(root)
	controller.Available = true
	raw, err := controller.Config(cfg)
	if err != nil {
		return err
	}
	return write(filepath.Join(root, "config.json"), raw)
}

func hy2(root string) error {
	settings := map[string]json.RawMessage{}
	raw := py.Marshal(map[string]any{"hysteria2_port": 8443, "hysteria2_auth_secret": "ci-auth-secret", "hysteria2_stats_secret": "ci-stats-secret", "routing_final": "block", "router_password": "ci-router-password"})
	if err := json.Unmarshal(raw, &settings); err != nil {
		return err
	}
	users := []hysteria.User{{Username: "alice", Password: "ci-password"}, {Username: "bob", Password: "ci-password", Private: true}}
	cfg, err := hysteria.Config(settings, users, "", "")
	if err != nil {
		return err
	}
	return write(filepath.Join(root, "server.yaml"), cfg)
}

func validate(root string) error {
	for _, path := range []string{"compose.yaml", ".github/workflows/validate.yml"} {
		raw, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			return err
		}
		var doc yaml.Node
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			return err
		}
	}
	var compose struct {
		Services map[string]struct{ Volumes []any }
	}
	raw, err := os.ReadFile(filepath.Join(root, "compose.yaml"))
	if err != nil {
		return err
	}
	if err := yaml.Unmarshal(raw, &compose); err != nil {
		return err
	}
	mounts := fmt.Sprint(compose.Services["hysteria2"].Volumes)
	if strings.Contains(mounts, "mita-data") || !strings.Contains(mounts, "hysteria-config") {
		return errors.New("Hysteria must not mount the backend data volume")
	}
	return nil
}

func run() error {
	if len(os.Args) != 3 {
		return errors.New("usage: ci-fixtures router|hysteria|validate DIRECTORY")
	}
	root, err := filepath.Abs(os.Args[2])
	if err != nil {
		return err
	}
	if os.Args[1] == "validate" {
		return validate(root)
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	switch os.Args[1] {
	case "router":
		return router(root)
	case "hysteria":
		return hy2(root)
	default:
		return errors.New("unknown fixture")
	}
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
