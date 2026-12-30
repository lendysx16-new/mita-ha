package publicapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"regexp"
	"strings"

	"mita/helper/connections"
	"mita/helper/hysteria"
	"mita/helper/py"
	"mita/helper/settings"
)

type ProfileUser struct {
	Username      string
	Password      string
	Token         string
	LegacyEnabled *bool `json:"legacy_enabled"`
}

type Credential struct {
	Username string
	Password string
	Label    string
}

type ProfileSettings struct {
	connections.Options
	BaseURL      string          `json:"subscription_base_url"`
	ContactEmail json.RawMessage `json:"contact_email"`
}

func jsonText(value any) string {
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		panic(err)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func Profile(user ProfileUser, credential *Credential, cfg ProfileSettings) string {
	if credential == nil {
		credential = &Credential{Username: user.Username, Password: user.Password, Label: user.Username}
	}
	suffix := ""
	if label := strings.TrimSpace(credential.Label); label != "" && label != user.Username {
		suffix = " · " + label
	}
	var b, members strings.Builder
	b.WriteString("mixed-port: 7890\nallow-lan: false\nmode: global\nlog-level: info\nipv6: true\n\nproxies:\n")
	for _, node := range cfg.Nodes() {
		name := jsonText(node.Label + " " + user.Username + suffix)
		host := cfg.PublicHost
		if node.Type == "hysteria2" && cfg.Hy2Host != "" {
			host = cfg.Hy2Host
		}
		fmt.Fprintf(&members, "      - %s\n", name)
		fmt.Fprintf(&b, "  - name: %s\n    type: %s\n    server: %s\n    port: %d\n", name, node.Type, jsonText(host), node.Port)
		username, password := credential.Username, credential.Password
		switch node.Type {
		case "mieru":
			fmt.Fprintf(&b, "    transport: TCP\n    udp: true\n    username: %s\n    password: %s\n    multiplexing: MULTIPLEXING_HIGH\n", jsonText(username), jsonText(password))
		case "hysteria2":
			fmt.Fprintf(&b, "    password: %s\n    sni: %s\n    skip-cert-verify: false\n    udp: true\n", jsonText(hysteria.Password(username, password)), jsonText(cfg.PublicHost))
		case "vless":
			_, public := cfg.ServerKeys("vless")
			fmt.Fprintf(&b, "    uuid: %s\n    tls: true\n    servername: %s\n    client-fingerprint: chrome\n    network: xhttp\n    udp: true\n"+
				"    xhttp-opts:\n      path: %s\n      host: %s\n      mode: stream-one\n    reality-opts:\n      public-key: %s\n      short-id: %s\n",
				jsonText(cfg.UUID(username, password)), jsonText(host), connections.XHTTPPath, jsonText(host), jsonText(public), jsonText(cfg.ShortID()))
		case "naive":
			fmt.Fprintf(&b, "    protocol: https\n    username: %s\n    password: %s\n    sni: %s\n    udp: true\n    udp-over-tcp: true\n",
				jsonText(username), jsonText(cfg.Password(node.Type, username, password)), jsonText(host))
		case "anytls":
			fmt.Fprintf(&b, "    password: %s\n    sni: %s\n    skip-cert-verify: false\n    udp: true\n", jsonText(cfg.Password(node.Type, username, password)), jsonText(host))
		case "sudoku":
			_, public := cfg.ServerKeys("sudoku")
			fmt.Fprintf(&b, "    key: %s\n    server-key: %s\n    udp-mode: \"on\"\n", jsonText(cfg.Password(node.Type, username, password)), jsonText(public))
		}
	}
	choices := "      - AUTO\n" + members.String()
	b.WriteString("\nproxy-groups:\n  - name: PROXY\n    type: select\n    proxies:\n")
	b.WriteString(choices)
	b.WriteString("  - name: AUTO\n    type: url-test\n    url: https://www.gstatic.com/generate_204\n" +
		"    interval: 60\n    tolerance: 50\n    proxies:\n")
	b.WriteString(members.String())
	b.WriteString("  - name: GLOBAL\n    type: select\n    proxies:\n      - PROXY\n")
	b.WriteString(choices)
	b.WriteString("      - DIRECT\n      - REJECT\n")
	b.WriteString("\nrules:\n  - MATCH,PROXY\n")
	return b.String()
}

func Platform(agent string) string {
	ua := strings.ToLower(agent)
	if strings.Contains(ua, "android") {
		return "android"
	}
	for _, token := range []string{"iphone", "ipad", "ipod", "fxios/", "crios/", "edgios/", "opios/"} {
		if strings.Contains(ua, token) {
			return "ios"
		}
	}
	if strings.Contains(ua, "macintosh") && strings.Contains(ua, "mobile/") {
		return "ios"
	}
	if strings.Contains(ua, "windows") {
		return "windows"
	}
	if strings.Contains(ua, "macintosh") || strings.Contains(ua, "mac os x") {
		return "macos"
	}
	if strings.Contains(ua, "linux") {
		return "linux"
	}
	return "unknown"
}

func Page(template string, user ProfileUser, cfg ProfileSettings, agent string, clients json.RawMessage) (string, error) {
	email, err := settings.NormalizeContactEmail(cfg.ContactEmail)
	if err != nil {
		email = ""
	}
	var names []string
	for _, node := range cfg.Nodes() {
		names = append(names, node.Label)
	}
	title := strings.Join(names, " · ")
	bootstrap := map[string]any{
		"protocols": names,
		"username":  user.Username, "url": strings.TrimRight(cfg.BaseURL, "/") + "/sub/" + user.Token,
		"platform": Platform(agent), "hwid_required": user.LegacyEnabled != nil && !*user.LegacyEnabled,
		"clients": clients, "contact_email": email,
	}
	value, err := py.ParseValue([]byte(jsonText(bootstrap)))
	if err != nil {
		return "", err
	}
	data := strings.ReplaceAll(string(py.DumpsSorted(value)), "</", "<\\/")
	return strings.NewReplacer(
		"@@PAGE_TITLE@@", html.EscapeString(title+" · "+user.Username),
		"@@BOOTSTRAP_JSON@@", data,
		"@@SUBSCRIPTION_MODULE_URL@@", html.EscapeString("/sub/"+user.Token+"/assets/subscription.mjs"),
	).Replace(template), nil
}

var inlineScript = regexp.MustCompile("(?s)<script>(.*?)</script>")

func PageHeaders(page string) map[string]string {
	hashes := []string{}
	for _, match := range inlineScript.FindAllStringSubmatch(page, -1) {
		digest := sha256.Sum256([]byte(match[1]))
		hashes = append(hashes, "'sha256-"+base64.StdEncoding.EncodeToString(digest[:])+"'")
	}
	return map[string]string{
		"Content-Security-Policy": "default-src 'none'; script-src 'self' " + strings.Join(hashes, " ") + "; " +
			"style-src 'unsafe-inline' https://fonts.googleapis.com; font-src https://fonts.gstatic.com; " +
			"img-src data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'",
		"X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer", "X-Frame-Options": "DENY",
	}
}

func init() {
	Commands["subscription-yaml"] = func(raw json.RawMessage) (any, error) {
		var req struct {
			User       ProfileUser
			Credential *Credential
			Settings   ProfileSettings
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if err := req.Settings.Validate(); err != nil {
			return nil, err
		}
		return Profile(req.User, req.Credential, req.Settings), nil
	}
	Commands["subscription-html"] = func(raw json.RawMessage) (any, error) {
		var req struct {
			Template string
			User     ProfileUser
			Settings ProfileSettings
			Agent    string
			Clients  json.RawMessage
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return Page(req.Template, req.User, req.Settings, req.Agent, req.Clients)
	}
	Commands["subscription-headers"] = func(raw json.RawMessage) (any, error) {
		var req struct{ Page string }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return PageHeaders(req.Page), nil
	}
	Commands["subscription-platform"] = func(raw json.RawMessage) (any, error) {
		var req struct{ Agent string }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return Platform(req.Agent), nil
	}
}
