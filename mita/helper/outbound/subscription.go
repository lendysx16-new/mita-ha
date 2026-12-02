package outbound

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"mita/helper/errs"
)

var forbiddenNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("224.0.0.0/3"),
	netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("3fff::/20"),
}

var globalV6 = netip.MustParsePrefix("2000::/3")

func PublicAddress(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.Zone() != "" || (ip.Is6() && !globalV6.Contains(ip)) {
		return false
	}
	for _, prefix := range forbiddenNetworks {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

var subscriptionHeaderName = regexp.MustCompile("^[!#$%&'*+.^_\x60|~0-9A-Za-z-]+$")

var reservedSubscriptionHeaders = map[string]bool{
	"host": true, "connection": true, "proxy-connection": true, "keep-alive": true,
	"proxy-authenticate": true, "proxy-authorization": true, "transfer-encoding": true,
	"te": true, "trailer": true, "upgrade": true, "content-length": true,
	"accept-encoding": true, "expect": true,
}

func validHeaderValue(value string) bool {
	for _, r := range value {
		if r < 32 || (r >= 127 && r < 160) || r > 255 {
			return false
		}
	}
	return true
}

func ParseSubscriptionHeaders(text string) (map[string]string, error) {
	if utf8.RuneCountInString(text) > 4096 {
		return nil, errs.Invalidf("subscription headers must be text up to 4096 characters")
	}
	headers := map[string]string{}
	for i, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if strings.Trim(line, " \t") == "" {
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok || !subscriptionHeaderName.MatchString(name) {
			return nil, errs.Invalidf("invalid subscription header name on line %d", i+1)
		}
		name = strings.ToLower(name)
		if reservedSubscriptionHeaders[name] {
			return nil, errs.Invalidf("subscription header on line %d is managed by Mita", i+1)
		}
		if _, ok := headers[name]; ok {
			return nil, errs.Invalidf("duplicate subscription header on line %d", i+1)
		}
		value = strings.Trim(value, " \t")
		if !validHeaderValue(value) {
			return nil, errs.Invalidf("invalid subscription header value on line %d", i+1)
		}
		headers[name] = value
	}
	if len(headers) > 32 {
		return nil, errs.Invalidf("provide at most 32 subscription headers")
	}
	return headers, nil
}

func SubscriptionURL(value string) (*url.URL, error) {
	if utf8.RuneCountInString(value) > 4096 {
		return nil, errs.Invalidf("enter an HTTPS subscription URL")
	}
	if strings.IndexFunc(value, func(r rune) bool { return r <= 32 || r == 127 }) >= 0 {
		return nil, errs.Invalidf("enter an HTTPS subscription URL without spaces")
	}
	u, err := url.Parse(value)
	if err != nil {
		return nil, errs.Invalidf("invalid subscription URL")
	}
	if u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || strings.Contains(u.Hostname(), "%") {
		return nil, errs.Invalidf("enter an HTTPS subscription URL without embedded credentials or fragment")
	}
	if u.Port() != "" {
		port, err := strconv.Atoi(u.Port())
		if err != nil || port < 1 || port > 65535 {
			return nil, errs.Invalidf("enter an HTTPS subscription URL without embedded credentials or fragment")
		}
	}
	return u, nil
}

func origin(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = "443"
	} else if n, err := strconv.Atoi(port); err == nil {
		port = strconv.Itoa(n)
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

type addressResolver func(context.Context, string) ([]netip.Addr, error)

func pinnedAddress(ctx context.Context, host string, resolve addressResolver) (netip.Addr, error) {
	ips, err := resolve(ctx, host)
	if err != nil {
		return netip.Addr{}, err
	}
	if len(ips) == 0 {
		return netip.Addr{}, errs.Invalidf("subscription host has no public address")
	}
	for _, ip := range ips {
		if !PublicAddress(ip) {
			return netip.Addr{}, errs.Invalidf("subscription URL must resolve only to public addresses")
		}
	}
	return ips[0].Unmap(), nil
}

func subscriptionTransport() *http.Transport {
	return &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			ip, err := pinnedAddress(ctx, host, func(ctx context.Context, host string) ([]netip.Addr, error) {
				return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			})
			if err != nil {
				return nil, err
			}
			dialer := net.Dialer{Timeout: 5 * time.Second}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		},
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:    5 * time.Second,
		ResponseHeaderTimeout:  5 * time.Second,
		DisableCompression:     true,
		DisableKeepAlives:      true,
		MaxResponseHeaderBytes: 64 * 1024,
	}
}

func FetchSubscription(value string, headers map[string]string, transport http.RoundTripper) (string, error) {
	if len(headers) > 32 {
		return "", errs.Invalidf("provide at most 32 subscription headers")
	}
	for name, value := range headers {
		if !subscriptionHeaderName.MatchString(name) || reservedSubscriptionHeaders[strings.ToLower(name)] || !validHeaderValue(value) {
			return "", errs.Invalidf("invalid subscription header")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	previous := ""
	for i := 0; i < 4; i++ {
		u, err := SubscriptionURL(value)
		if err != nil {
			return "", err
		}
		if previous != "" && previous != origin(u) {
			headers = nil
		}
		previous = origin(u)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return "", errs.Invalidf("invalid subscription URL")
		}
		req.Header.Set("Accept-Encoding", "identity")
		req.Header.Set("User-Agent", "Mita-Outbound")
		for name, value := range headers {
			var latin1 []byte
			for _, r := range value {
				latin1 = append(latin1, byte(r))
			}
			req.Header.Set(name, string(latin1))
		}
		resp, err := client.Do(req)
		if err != nil {
			var invalid errs.Invalid
			if errors.As(err, &invalid) {
				return "", invalid
			}
			if ctx.Err() != nil {
				return "", errs.Invalidf("subscription request timed out")
			}
			return "", errs.Invalidf("could not read the HTTPS subscription")
		}
		switch resp.StatusCode {
		case 301, 302, 303, 307, 308:
			location := resp.Header.Get("Location")
			resp.Body.Close()
			if location == "" || len(location) > 4096 {
				return "", errs.Invalidf("invalid subscription redirect")
			}
			next, err := u.Parse(location)
			if err != nil {
				return "", errs.Invalidf("invalid subscription redirect")
			}
			value = next.String()
			continue
		case 200:
		default:
			resp.Body.Close()
			return "", errs.Invalidf("subscription endpoint returned HTTP %d", resp.StatusCode)
		}
		const limit = 2 * 1024 * 1024
		payload, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		resp.Body.Close()
		if ctx.Err() != nil {
			return "", errs.Invalidf("subscription request timed out")
		}
		if len(payload) > limit {
			return "", errs.Invalidf("subscription response exceeds 2 MiB")
		}
		if err != nil || !utf8.Valid(payload) {
			return "", errs.Invalidf("could not read the HTTPS subscription")
		}
		return string(bytes.TrimPrefix(payload, []byte{0xef, 0xbb, 0xbf})), nil
	}
	return "", errs.Invalidf("too many subscription redirects")
}

func init() {
	Commands["subscription-fetch"] = func(raw json.RawMessage) (any, error) {
		var req struct {
			URL     string
			Headers map[string]string
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return FetchSubscription(req.URL, req.Headers, subscriptionTransport())
	}
	Commands["subscription-parse-headers"] = func(raw json.RawMessage) (any, error) {
		var req struct{ Text json.RawMessage }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if len(req.Text) == 0 || req.Text[0] != '"' {
			return nil, errs.Invalidf("subscription headers must be text up to 4096 characters")
		}
		return ParseSubscriptionHeaders(text(req.Text))
	}
}
