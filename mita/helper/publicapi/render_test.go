package publicapi

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func TestProfile(t *testing.T) {
	user := ProfileUser{Username: "alice", Password: "old"}
	cred := &Credential{Username: "dev_abc", Password: "secret:with:colon", Label: "Phone"}
	cfg := ProfileSettings{PublicHost: "vpn.example.com", PublicPort: 2022, Hy2Enabled: true, Hy2Host: "hy.example.com"}
	profile := Profile(user, cred, cfg)
	auth := base64.RawURLEncoding.EncodeToString([]byte(`["dev_abc","secret:with:colon"]`))
	for _, expected := range []string{
		"mode: global\n",
		"\nrules:\n  - MATCH,PROXY\n",
		`name: "Mieru alice · Phone"`,
		`name: "Hysteria 2 alice · Phone"`,
		`server: "hy.example.com"`,
		`skip-cert-verify: false`,
		`password: "` + auth + `"`,
	} {
		if !strings.Contains(profile, expected) {
			t.Errorf("missing profile value %s", expected)
		}
	}
	cfg.Hy2Enabled = false
	if strings.Contains(Profile(user, nil, cfg), "hysteria2") {
		t.Fatal("disabled Hysteria profile emitted")
	}
}

func TestSubscriptionPage(t *testing.T) {
	legacy := false
	template := "<title>@@PAGE_TITLE@@</title><script>window.__SUBSCRIPTION__=@@BOOTSTRAP_JSON@@;</script><script type=\"module\" src=\"@@SUBSCRIPTION_MODULE_URL@@\"></script>"
	page, err := Page(template, ProfileUser{Username: "alice", Token: "token", LegacyEnabled: &legacy},
		ProfileSettings{BaseURL: "https://vpn.example.com/", ContactEmail: json.RawMessage(`"support@example.com"`)},
		"Macintosh Mobile/15E148 FxiOS/1", json.RawMessage(`[{"name":"</script><script>alert(1)</script>"}]`))
	if err != nil {
		t.Fatal(err)
	}
	scripts := inlineScript.FindAllStringSubmatch(page, -1)
	if len(scripts) != 1 || strings.Contains(page, "</script><script>alert") {
		t.Fatal("bootstrap allowed script injection")
	}
	data := strings.TrimSuffix(strings.TrimPrefix(scripts[0][1], "window.__SUBSCRIPTION__="), ";")
	var bootstrap map[string]any
	if err := json.Unmarshal([]byte(data), &bootstrap); err != nil || bootstrap["platform"] != "ios" ||
		bootstrap["hwid_required"] != true || bootstrap["contact_email"] != "support@example.com" {
		t.Fatalf("bootstrap changed: %s %v", data, err)
	}
	digest := sha256.Sum256([]byte(scripts[0][1]))
	if !strings.Contains(PageHeaders(page)["Content-Security-Policy"], "'sha256-"+base64.StdEncoding.EncodeToString(digest[:])+"'") {
		t.Fatal("CSP hash does not match script")
	}
}
