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

	"mita/helper/connections"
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
			cfg := ProfileSettings{Options: connections.Options{PublicHost: "vpn.example.com", PublicPort: 2022, Hy2Enabled: tc.hy2, Hy2Host: "hy.example.com"}}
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

func TestProfileProtocolCombinations(t *testing.T) {
	user := ProfileUser{Username: "alice", Password: "retired"}
	device := &Credential{Username: "device1", Password: "fixture", Label: "Phone"}
	for mask := 1; mask < 64; mask++ {
		mieru := mask&1 != 0
		cfg := ProfileSettings{Options: connections.Options{
			PublicHost: "vpn.example", MieruEnabled: &mieru, Hy2Enabled: mask&2 != 0, Hy2Host: "192.0.2.3",
			VlessEnabled: mask&4 != 0, NaiveEnabled: mask&8 != 0, AnyTLSEnabled: mask&16 != 0,
			SudokuEnabled: mask&32 != 0, Secret: "test-server-secret",
		}}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("mask %d: %v", mask, err)
		}
		raw := Profile(user, device, cfg)
		vless, _ := cfg.ServerKeys("vless")
		sudoku, _ := cfg.ServerKeys("sudoku")
		for _, secret := range []string{user.Password, cfg.Secret, vless, sudoku} {
			if strings.Contains(raw, secret) {
				t.Fatalf("mask %d exposed a private credential", mask)
			}
		}
		var doc struct {
			Proxies []struct{ Name, Type, Server, SNI, Servername string }
			Groups  []struct{ Proxies []string } `yaml:"proxy-groups"`
		}
		if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
			t.Fatal(err)
		}
		var names []string
		for i, kind := range []string{"mieru", "hysteria2", "vless", "naive", "anytls", "sudoku"} {
			if mask&(1<<i) == 0 {
				continue
			}
			if len(doc.Proxies) <= len(names) || doc.Proxies[len(names)].Type != kind {
				t.Fatalf("mask %d missing %s", mask, kind)
			}
			node := doc.Proxies[len(names)]
			names = append(names, node.Name)
			if kind == "hysteria2" && node.Server != cfg.Hy2Host {
				t.Fatal("Hysteria address lost")
			}
			if kind != "mieru" && kind != "sudoku" && node.SNI+node.Servername != cfg.PublicHost {
				t.Fatalf("mask %d: wrong SNI for %s", mask, kind)
			}
		}
		choices := slices.Concat([]string{"AUTO"}, names)
		if len(names) != len(doc.Proxies) || len(doc.Groups) != 3 ||
			!slices.Equal(doc.Groups[0].Proxies, choices) || !slices.Equal(doc.Groups[1].Proxies, names) ||
			!slices.Equal(doc.Groups[2].Proxies, slices.Concat([]string{"PROXY"}, choices, []string{"DIRECT", "REJECT"})) {
			t.Fatalf("mask %d: invalid group membership", mask)
		}
	}
}
