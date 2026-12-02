package egress

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"mita/helper/errs"
)

var names = []string{"nl", "🇳🇱 Нидерланды"}

func normalize(t *testing.T, value string) (Egress, error) {
	t.Helper()
	return Normalize(json.RawMessage(value), RuleDestinationLimit, names)
}

func wantError(t *testing.T, err error, message string) {
	t.Helper()
	var invalid errs.Invalid
	if !errors.As(err, &invalid) || invalid.Msg != message {
		t.Fatalf("want %q, got %v", message, err)
	}
}

func TestNormalizeRules(t *testing.T) {
	got, err := normalize(t, `{"rules": [
		{"name": " Lists ", "domainNames": ["Example.com", "*.ru", ".ru", "ru", " *.Org. "], "ipRanges": ["10.0.0.1/8",
		 "2001:db8::1/32", "10.0.0.0/255.0.0.0", "1.2.3.0/0.0.0.255"], "geoUrls": ["geosite:YouTube"], "action": "PROXY",
		 "proxyNames": ["nl"]},
		{"domainNames": ["a.com"], "action": "DIRECT"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	want := Egress{Proxies: []Proxy{}, Rules: []Rule{
		{Name: "Lists", DomainNames: []string{"example.com", "ru", "org"},
			IPRanges: []string{"10.0.0.0/8", "2001:db8::/32", "10.0.0.0/8", "1.2.3.0/24"}, Action: "PROXY",
			ProxyNames: []string{"nl"}, GeoURLs: []string{"https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/sing/geo/geosite/youtube.json"}},
		{DomainNames: []string{"a.com"}, IPRanges: []string{}, Action: "DIRECT", ProxyNames: []string{}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	encoded, _ := json.Marshal(got.Rules[1])
	if string(encoded) != `{"domainNames":["a.com"],"ipRanges":[],"action":"DIRECT","proxyNames":[]}` {
		t.Fatalf("key order must match Python: %s", encoded)
	}
}

func TestNormalizeErrorsMatchPython(t *testing.T) {
	cases := map[string]string{
		`{"rules": [{"ipRanges": ["10.0.0.0/33"], "action": "REJECT"}]}`:                                       "'10.0.0.0/33' does not appear to be an IPv4 or IPv6 network",
		`{"rules": [{"ipRanges": ["10.0.0.0"], "action": "REJECT"}]}`:                                          "IP ranges must be CIDR strings or *",
		`{"rules": [{"name": " My list ", "domainNames": ["a.com"], "action": "PROXY", "proxyNames": ["x"]}]}`: "rule 'My list' uses outbound 'x', which is not defined",
		`{"rules": [{"name": "it's", "domainNames": ["a.com"], "action": "PROXY", "proxyNames": [5]}]}`:        `rule "it's" uses outbound 5, which is not defined`,
		`{"rules": [{"domainNames": ["a.com"], "action": "PROXY", "proxyNames": []}]}`:                         "PROXY rule must reference defined proxies",
		`{"rules": [{"domainNames": ["a.com"], "action": "DIRECT", "proxyNames": ["nl"]}]}`:                    "only PROXY rules may reference proxies",
		`{"rules": [{"domainNames": ["a.com"], "action": "proxy"}]}`:                                           "rule action must be PROXY, DIRECT, or REJECT",
		`{"rules": [{"domainNames": [], "action": "DIRECT"}]}`:                                                 "each rule needs a domain, an IP range or a GitHub list",
		`{"rules": [{"domainNames": ["ex ample.com"], "action": "DIRECT"}]}`:                                   "invalid domain or proxy host (use ASCII or punycode)",
		`{"rules": [{"domainNames": [5], "action": "DIRECT"}]}`:                                                "domain or proxy host must be a string",
		`{"rules": [{"name": "a\tb", "domainNames": ["a.com"], "action": "DIRECT"}]}`:                          "list names must be at most 64 characters without control characters",
		`{"rules": [{"bogus": 1}]}`: "Rule: invalid object or unknown field",
		`{"rules": null}`:           "rules must be an array with at most 128 entries",
		`{"x": 1}`:                  "Outbound: invalid object or unknown field",
		`[]`:                        "Outbound: invalid object or unknown field",
		`{"proxies": [{"name": "p", "host": "1.2.3.4", "port": 1080.0}]}`:                                             "proxy port must be an integer between 1 and 65535",
		`{"proxies": [{"name": "p", "host": "h", "port": 1, "protocol": "HTTP"}]}`:                                    "Mita outbound supports only SOCKS5",
		`{"proxies": [{"name": " p", "host": "h", "port": 1}]}`:                                                       "proxy names must be valid and unique",
		`{"proxies": [{"name": "p", "host": "h", "port": 1, "socks5Authentication": {"user": "", "password": "x"}}]}`: "SOCKS5 credentials must be 1 to 255 UTF-8 bytes without control characters",
	}
	for input, message := range cases {
		_, err := normalize(t, input)
		wantError(t, err, message)
	}
	_, err := normalize(t, `{"rules": [{"name": "`+strings.Repeat("x", 65)+`", "domainNames": ["a.com"], "action": "DIRECT"}]}`)
	wantError(t, err, "list names must be at most 64 characters without control characters")
}

func TestProxies(t *testing.T) {
	got, err := normalize(t, `{"proxies": [{"name": "p", "host": "Example.COM.", "port": 1080,
		"socks5Authentication": {"password": "pw", "user": "u"}}, {"name": "q", "host": "2001:DB8::1", "port": 2}]}`)
	if err != nil {
		t.Fatal(err)
	}
	want := []Proxy{{Name: "p", Protocol: socks5Protocol, Host: "example.com", Port: 1080, Auth: &Auth{"u", "pw"}},
		{Name: "q", Protocol: socks5Protocol, Host: "2001:db8::1", Port: 2}}
	if !reflect.DeepEqual(got.Proxies, want) {
		t.Fatalf("got %+v", got.Proxies)
	}
}

func TestPolicies(t *testing.T) {
	_, err := Policies(json.RawMessage(`{"proxies": [{"name": "p"}]}`), names)
	wantError(t, err, "SOCKS5 proxies are added in the Outbounds tab now (socks5:// link)")
	_, err = Policies(json.RawMessage(`{"rules": [{"name": "All", "domainNames": ["*"], "action": "DIRECT"}]}`), names)
	wantError(t, err, "policy 'All': use 'Everything else' instead of *")
	_, err = Policies(json.RawMessage(`{"rules": [{"domainNames": ["a.com"], "action": "PROXY", "proxyNames": ["nl", "nl"]}]}`), names)
	wantError(t, err, "policy must use exactly one outbound")
	rules, err := Policies(json.RawMessage(`{"proxies": [], "rules": [{"domainNames": ["a.com"], "action": "REJECT"}]}`), names)
	if err != nil || len(rules) != 1 {
		t.Fatalf("%v %v", rules, err)
	}
	if rules, err := Policies(json.RawMessage(`{}`), names); err != nil || len(rules) != 0 {
		t.Fatalf("%v %v", rules, err)
	}
}

func TestNormalizeFinal(t *testing.T) {
	for input, want := range map[string]string{`null`: "direct", `""`: "direct", `"block"`: "block", `"nl"`: "nl"} {
		if got, err := NormalizeFinal(json.RawMessage(input), names); err != nil || got != want {
			t.Fatalf("%s: %q %v", input, got, err)
		}
	}
	for _, input := range []string{`"missing"`, `5`} {
		_, err := NormalizeFinal(json.RawMessage(input), names)
		wantError(t, err, "'Everything else' must be direct, block or a saved outbound")
	}
}
