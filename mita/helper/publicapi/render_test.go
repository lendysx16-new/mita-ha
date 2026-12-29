package publicapi

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestProfile(t *testing.T) {
	type group struct {
		Name, Type, URL     string
		Interval, Tolerance int
		Proxies             []string
	}
	user := ProfileUser{Username: "alice", Password: "old"}
	cred := &Credential{Username: "dev_abc", Password: "secret:with:colon", Label: "Phone"}
	for _, tc := range []struct {
		name  string
		cred  *Credential
		hy2   bool
		nodes []string
	}{
		{"Mieru", nil, false, []string{"Mieru alice"}},
		{"Mieru and Hysteria 2", cred, true, []string{"Mieru alice · Phone", "Hysteria 2 alice · Phone"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := ProfileSettings{PublicHost: "vpn.example.com", PublicPort: 2022, Hy2Enabled: tc.hy2, Hy2Host: "hy.example.com"}
			var profile struct {
				Mode    string
				Rules   []string
				Groups  []group `yaml:"proxy-groups"`
				Proxies []struct {
					Name, Type, Server, Username, Password string
					SkipCertVerify                         *bool `yaml:"skip-cert-verify"`
				}
			}
			if err := yaml.Unmarshal([]byte(Profile(user, tc.cred, cfg)), &profile); err != nil {
				t.Fatal(err)
			}
			if profile.Mode != "global" || !slices.Equal(profile.Rules, []string{"MATCH,PROXY"}) {
				t.Errorf("unexpected routing: %s %v", profile.Mode, profile.Rules)
			}
			if len(profile.Proxies) != len(tc.nodes) {
				t.Fatalf("got %d proxies, want %d", len(profile.Proxies), len(tc.nodes))
			}
			for i, name := range tc.nodes {
				if profile.Proxies[i].Name != name {
					t.Errorf("proxy %d name = %q, want %q", i, profile.Proxies[i].Name, name)
				}
			}
			choices := append([]string{"AUTO"}, tc.nodes...)
			want := []group{
				{Name: "PROXY", Type: "select", Proxies: choices},
				{Name: "AUTO", Type: "url-test", URL: "https://www.gstatic.com/generate_204", Interval: 60, Tolerance: 50, Proxies: tc.nodes},
				{Name: "GLOBAL", Type: "select", Proxies: slices.Concat([]string{"PROXY"}, choices, []string{"DIRECT", "REJECT"})},
			}
			if !reflect.DeepEqual(profile.Groups, want) {
				t.Errorf("proxy groups = %+v, want %+v", profile.Groups, want)
			}
			if tc.hy2 {
				mieru, hy2 := profile.Proxies[0], profile.Proxies[1]
				if mieru.Type != "mieru" || mieru.Username != cred.Username || mieru.Password != cred.Password {
					t.Error("unexpected Mieru device credentials")
				}
				auth := base64.RawURLEncoding.EncodeToString([]byte(`["dev_abc","secret:with:colon"]`))
				if hy2.Type != "hysteria2" || hy2.Server != cfg.Hy2Host || hy2.SkipCertVerify == nil || *hy2.SkipCertVerify || hy2.Password != auth {
					t.Error("unexpected Hysteria 2 settings or credentials")
				}
			}
		})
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
