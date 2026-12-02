package outbound

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestPublicAddress(t *testing.T) {
	for _, raw := range []string{"127.0.0.1", "192.168.1.1", "100.64.0.1", "::1", "::ffff:127.0.0.1", "64:ff9b::7f00:1", "2002:7f00:1::1", "2001:db8::1", "169.254.169.254", "198.18.0.1"} {
		if PublicAddress(netip.MustParseAddr(raw)) {
			t.Errorf("non-public address accepted: %s", raw)
		}
	}
	for _, raw := range []string{"1.1.1.1", "8.8.8.8", "2606:4700:4700::1111"} {
		if !PublicAddress(netip.MustParseAddr(raw)) {
			t.Errorf("public address rejected: %s", raw)
		}
	}
	_, err := pinnedAddress(context.Background(), "provider.example", func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("127.0.0.1")}, nil
	})
	if err == nil {
		t.Fatal("mixed public and private DNS answer accepted")
	}
}

func TestSubscriptionRedirectHeaders(t *testing.T) {
	headers, err := ParseSubscriptionHeaders("User-Agent: My client\r\nAuthorization: Bearer secret\r\nX-Device-OS: iOS")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"Host: other", "X-Bad: \x00", "X: one\nx: two", "Transfer-Encoding: chunked"} {
		if _, err := ParseSubscriptionHeaders(bad); err == nil {
			t.Errorf("invalid header accepted: %q", bad)
		}
	}
	calls := 0
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		response := &http.Response{StatusCode: 302, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}
		switch calls {
		case 1, 2:
			if req.Header.Get("Authorization") != "Bearer secret" || req.Header.Get("User-Agent") != "My client" {
				t.Fatal("same-origin headers lost")
			}
			if calls == 1 {
				response.Header.Set("Location", "/next")
			} else {
				response.Header.Set("Location", "https://cdn.example/sub")
			}
		case 3:
			if req.Header.Get("Authorization") != "" || req.Header.Get("X-Device-OS") != "" || req.Header.Get("User-Agent") != "Mita-Outbound" {
				t.Fatal("custom headers crossed origin")
			}
			response.StatusCode = 200
			response.Body = io.NopCloser(strings.NewReader("\ufeffsubscription"))
		default:
			t.Fatal("unexpected request")
		}
		return response, nil
	})
	result, err := FetchSubscription("https://provider.example/start", headers, transport)
	if err != nil || result != "subscription" || calls != 3 {
		t.Fatalf("result %q, err %v, calls %d", result, err, calls)
	}
}

func TestSubscriptionLimits(t *testing.T) {
	for _, target := range []string{"http://provider.example", "https://u:p@provider.example", "https://provider.example:0", "https://provider.example/#fragment"} {
		if _, err := SubscriptionURL(target); err == nil {
			t.Errorf("invalid URL accepted: %s", target)
		}
	}
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(strings.Repeat("x", 2*1024*1024+1)))}, nil
	})
	if _, err := FetchSubscription("https://provider.example", nil, transport); err == nil || !strings.Contains(err.Error(), "2 MiB") {
		t.Fatalf("oversized response accepted: %v", err)
	}
}

func TestBuildConfig(t *testing.T) {
	var req ConfigRequest
	raw := []byte("{\"entries\":[{\"name\":\"NL\",\"port\":1081,\"password\":\"test\",\"outbound\":{\"type\":\"socks\",\"server\":\"example.com\",\"server_port\":1080}},{\"name\":\"AWG\",\"port\":1082,\"password\":\"test\",\"outbound\":{\"type\":\"awg\",\"address\":[\"10.0.0.2/32\"],\"private_key\":\"test\",\"peers\":[{}]}}],\"policies\":[{\"action\":\"PROXY\",\"proxyNames\":[\"NL\"],\"domainNames\":[\"example.com\"],\"geoUrls\":[\"geo\"]},{\"action\":\"REJECT\",\"geoUrls\":[\"geo\"]}],\"geoPaths\":{\"geo\":\"/data/rules/a.json\"},\"final\":\"AWG\",\"password\":\"router\"}")
	if err := json.Unmarshal(raw, &req); err != nil {
		t.Fatal(err)
	}
	config, err := BuildConfig(req)
	if err != nil {
		t.Fatal(err)
	}
	route := config["route"].(configObject)
	rules := route["rules"].([]configObject)
	if rules[len(rules)-1]["outbound"] != "out-1" || len(route["rule_set"].([]configObject)) != 1 {
		t.Fatalf("invalid routing rules: %v", rules)
	}
	if len(config["endpoints"].([]configObject)) != 1 || len(config["outbounds"].([]configObject)) != 2 {
		t.Fatal("incorrect endpoint or outbound assignment")
	}
	req.Final = "missing"
	if _, err := BuildConfig(req); err == nil {
		t.Fatal("undefined final outbound accepted")
	}
}
