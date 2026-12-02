package settings

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mita/helper/errs"
	"mita/helper/py"
)

func wantError(t *testing.T, err error, message string) {
	t.Helper()
	var invalid errs.Invalid
	if !errors.As(err, &invalid) || invalid.Msg != message {
		t.Fatalf("want %q, got %v", message, err)
	}
}

func TestBaseURL(t *testing.T) {
	ok := map[string]string{
		`"https://sub.example.com/"`: "https://sub.example.com", `" http://x:8080/path/ "`: "http://x:8080/path",
		`"HTTPS://Example.COM"`: "HTTPS://Example.COM", `"https://[::1]:8443"`: "https://[::1]:8443", `"https://x:"`: "https://x:",
	}
	for input, want := range ok {
		if got, err := NormalizeBaseURL(json.RawMessage(input)); err != nil || got != want {
			t.Fatalf("%s: %q %v", input, got, err)
		}
	}
	bad := "subscription_base_url must be an http(s) URL without credentials, query or fragment"
	for _, input := range []string{`"ftp://x"`, `"https://"`, `"https://u:p@x"`, `"https://@x"`, `"https://x?q=1"`,
		`"https://x#f"`, `"https://x/a b"`, `null`, `""`, `5`, `["a"]`, `"//x"`} {
		_, err := NormalizeBaseURL(json.RawMessage(input))
		wantError(t, err, bad)
	}
	_, err := NormalizeBaseURL(json.RawMessage(`"https://x:99999"`))
	wantError(t, err, "invalid subscription_base_url port")
	_, err = NormalizeBaseURL(json.RawMessage(`"https://[::1"`))
	wantError(t, err, "Invalid IPv6 URL")
}

func TestContactEmail(t *testing.T) {
	for input, want := range map[string]string{`" a@b.co "`: "a@b.co", `""`: "", `"a+b%c@d.example.org"`: "a+b%c@d.example.org"} {
		if got, err := NormalizeContactEmail(json.RawMessage(input)); err != nil || got != want {
			t.Fatalf("%s: %q %v", input, got, err)
		}
	}
	for _, input := range []string{`null`, `5`, `"a@b"`, `"a..b@c.co"`, `".a@b.co"`, `"a@-b.co"`, `"a@b.c1"`, `"a@b.c"`,
		`"a@b..co"`, `"ä@b.co"`, `"_a@b.co"`} {
		_, err := NormalizeContactEmail(json.RawMessage(input))
		wantError(t, err, "invalid contact_email")
	}
}

func update(t *testing.T, body, settings string, dataDir string) (*py.Object, bool, error) {
	t.Helper()
	result, err := Update(UpdateRequest{Body: json.RawMessage(body), Settings: json.RawMessage(settings),
		Downloaded: json.RawMessage(`{}`), OutboundNames: []string{"nl"}, DataDir: dataDir})
	return result.Settings, result.RoutingChanged, err
}

const stored = `{"public_mieru_host": "mita.example", "public_mieru_port": "8443", "subscription_base_url": "https://sub.example",
	"zeta": {"keep": [1.50, "x"]}, "log_level": "INFO"}`

func TestUpdateKeepsOrderAndUnknownValues(t *testing.T) {
	settings, changed, err := update(t, `{"log_level": " debug ", "postgres_dsn": null, "contact_email": " a@b.co ",
		"hysteria2_enabled": true, "hysteria2_sni": "sni.example", "hysteria2_port": "8444", "public_mieru_port": 9443}`, stored, t.TempDir())
	if err != nil || changed {
		t.Fatalf("%v %v", err, changed)
	}
	want := `{"public_mieru_host":"mita.example","public_mieru_port":9443,"subscription_base_url":"https://sub.example",` +
		`"zeta":{"keep":[1.50,"x"]},"log_level":"DEBUG","postgres_dsn":"","contact_email":"a@b.co","hysteria2_enabled":true,` +
		`"hysteria2_host":"","hysteria2_sni":"sni.example","hysteria2_port":8444}`
	encoded, _ := json.Marshal(settings)
	if string(encoded) != want {
		t.Fatalf("got  %s\nwant %s", encoded, want)
	}
}

func TestUpdateErrors(t *testing.T) {
	cases := map[string]string{
		`{"public_mieru_host": "a/b"}`:          "invalid public_mieru_host",
		`{"public_mieru_host": 5}`:              "invalid public_mieru_host",
		`{"public_mieru_port": "x"}`:            "public_mieru_port must be an integer",
		`{"public_mieru_port": true}`:           "public_mieru_port must be an integer",
		`{"public_mieru_port": 0}`:              "public_mieru_port must be between 1 and 65535",
		`{"log_level": "loud"}`:                 "invalid log_level",
		`{"log_level": null}`:                   "invalid log_level",
		`{"postgres_dsn": 5}`:                   "postgres_dsn must be a string",
		`{"contact_email": "x"}`:                "invalid contact_email",
		`{"hysteria2_enabled": "yes"}`:          "hysteria2_enabled must be a boolean",
		`{"hysteria2_host": "a b"}`:             "invalid hysteria2_host",
		`{"postgres_outbound": 5}`:              "postgres_outbound must be an outbound name or empty",
		`{"routing_final": "missing"}`:          "'Everything else' must be direct, block or a saved outbound",
		`{"geo_sources": {"other": ""}}`:        "geo_sources must be an object with geosite and/or geoip URLs",
		`{"egress": {"rules": [{"bogus": 1}]}}`: "Rule: invalid object or unknown field",
	}
	for body, message := range cases {
		_, _, err := update(t, body, stored, t.TempDir())
		wantError(t, err, message)
	}
}

func TestUpdateRoutingAndGeoSnapshots(t *testing.T) {
	dir := t.TempDir()
	rules := filepath.Join(dir, "geo-cache", "rules")
	if err := os.MkdirAll(rules, 0o755); err != nil {
		t.Fatal(err)
	}
	file := "0123456789abcdef0123456789abcdef.json"
	if err := os.WriteFile(filepath.Join(rules, file), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	url := "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/sing/geo/geosite/youtube.json"
	body := `{"egress": {"rules": [{"geoUrls": ["geosite:youtube"], "action": "PROXY", "proxyNames": ["nl"]}]}, "routing_final": "nl"}`
	result, err := Update(UpdateRequest{Body: json.RawMessage(body), Settings: json.RawMessage(stored),
		Downloaded:    json.RawMessage(`{"` + url + `": {"source": "json", "file": "` + file + `"}, "https://old": {}}`),
		OutboundNames: []string{"nl"}, DataDir: dir})
	if err != nil || !result.RoutingChanged {
		t.Fatalf("%v %v", err, result.RoutingChanged)
	}
	snapshots := result.Settings.Object("geo_snapshots")
	if snapshots.Len() != 1 || !snapshots.Has(url) {
		t.Fatalf("only used snapshots are kept: %v", snapshots.Keys())
	}
	if final, _ := py.String(result.Settings.Get("routing_final")); final != "nl" {
		t.Fatalf("routing_final %q", final)
	}
	_, err = Update(UpdateRequest{Body: json.RawMessage(body), Settings: json.RawMessage(stored),
		Downloaded: json.RawMessage(`{}`), OutboundNames: []string{"nl"}, DataDir: dir})
	wantError(t, err, "a Geo list changed while saving; save again")

	_, changed, err := update(t, `{"postgres_dsn": "postgresql://x"}`, `{"public_mieru_host": "h", "subscription_base_url": "https://s", "postgres_outbound": "nl"}`, dir)
	if err != nil || !changed {
		t.Fatalf("a DSN change routed through an outbound restarts routing: %v %v", err, changed)
	}
}

func TestBaseURLRejectsNetlocsPythonRejects(t *testing.T) {
	_, err := NormalizeBaseURL(json.RawMessage(`"https://example.com：443"`))
	wantError(t, err, "netloc 'example.com：443' contains invalid characters under NFKC normalization")
}
