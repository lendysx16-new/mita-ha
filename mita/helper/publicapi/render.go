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
	PublicHost   string          `json:"public_mieru_host"`
	PublicPort   int             `json:"public_mieru_port"`
	Hy2Enabled   bool            `json:"hysteria2_enabled"`
	Hy2Host      string          `json:"hysteria2_host"`
	Hy2SNI       string          `json:"hysteria2_sni"`
	Hy2Port      *int            `json:"hysteria2_port"`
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
	name := "Mieru " + user.Username + suffix
	var b strings.Builder
	fmt.Fprintf(&b, "mixed-port: 7890\nallow-lan: false\nmode: global\nlog-level: info\nipv6: true\n\nproxies:\n"+
		"  - name: %s\n    type: mieru\n    server: %s\n    port: %d\n    transport: TCP\n    udp: true\n"+
		"    username: %s\n    password: %s\n    multiplexing: MULTIPLEXING_HIGH\n",
		jsonText(name), jsonText(cfg.PublicHost), cfg.PublicPort, jsonText(credential.Username), jsonText(credential.Password))
	members := "      - " + jsonText(name) + "\n"
	if cfg.Hy2Enabled {
		host, sni, port := cfg.Hy2Host, cfg.Hy2SNI, 443
		if host == "" {
			host = cfg.PublicHost
		}
		if sni == "" {
			sni = host
		}
		if cfg.Hy2Port != nil {
			port = *cfg.Hy2Port
		}
		hyName := "Hysteria 2 " + user.Username + suffix
		members += "      - " + jsonText(hyName) + "\n"
		auth := base64.RawURLEncoding.EncodeToString([]byte(jsonText([]string{credential.Username, credential.Password})))
		fmt.Fprintf(&b, "  - name: %s\n    type: hysteria2\n    server: %s\n    port: %d\n"+
			"    password: %s\n    sni: %s\n    skip-cert-verify: false\n    udp: true\n",
			jsonText(hyName), jsonText(host), port, jsonText(auth), jsonText(sni))
	}
	choices := "      - AUTO\n" + members
	b.WriteString("\nproxy-groups:\n  - name: PROXY\n    type: select\n    proxies:\n")
	b.WriteString(choices)
	b.WriteString("  - name: AUTO\n    type: url-test\n    url: https://www.gstatic.com/generate_204\n" +
		"    interval: 60\n    tolerance: 50\n    proxies:\n")
	b.WriteString(members)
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
	bootstrap := map[string]any{
		"username": user.Username, "url": strings.TrimRight(cfg.BaseURL, "/") + "/sub/" + user.Token,
		"platform": Platform(agent), "hwid_required": user.LegacyEnabled != nil && !*user.LegacyEnabled,
		"clients": clients, "contact_email": email,
	}
	value, err := py.ParseValue([]byte(jsonText(bootstrap)))
	if err != nil {
		return "", err
	}
	data := strings.ReplaceAll(string(py.DumpsSorted(value)), "</", "<\\/")
	return strings.NewReplacer(
		"@@PAGE_TITLE@@", html.EscapeString("Mieru · "+user.Username),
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
