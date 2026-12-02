package egress

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"

	"mita/helper/errs"
	"mita/helper/geo"
	"mita/helper/py"
)

const (
	RuleDestinationLimit = 4096
	ruleNameMax          = 64
	socks5Protocol       = "SOCKS5_PROXY_PROTOCOL"
)

var (
	labelPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	FinalTargets = []string{"direct", "block"}
)

type Auth struct {
	User     string `json:"user"`
	Password string `json:"password"`
}

type Proxy struct {
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	Host     string `json:"host"`
	Port     int64  `json:"port"`
	Auth     *Auth  `json:"socks5Authentication,omitempty"`
}

type Rule struct {
	Name        string   `json:"name,omitempty"`
	DomainNames []string `json:"domainNames"`
	IPRanges    []string `json:"ipRanges"`
	Action      string   `json:"action"`
	ProxyNames  []string `json:"proxyNames"`
	GeoURLs     []string `json:"geoUrls,omitempty"`
}

type Egress struct {
	Proxies []Proxy `json:"proxies"`
	Rules   []Rule  `json:"rules"`
}

func NormalizeDomain(raw json.RawMessage, wildcard bool) (string, error) {
	value, ok := py.String(raw)
	if !ok {
		return "", errs.Invalidf("domain or proxy host must be a string")
	}
	return normalizeDomain(value, wildcard)
}

func normalizeDomain(value string, wildcard bool) (string, error) {
	if wildcard && value == "*" {
		return value, nil
	}
	value = strings.TrimSuffix(strings.ToLower(value), ".")
	invalid := errs.Invalidf("invalid domain or proxy host (use ASCII or punycode)")
	if py.Len(value) > 253 {
		return "", invalid
	}
	for _, label := range strings.Split(value, ".") {
		if !labelPattern.MatchString(label) {
			return "", invalid
		}
	}
	return value, nil
}

func stripWildcard(raw json.RawMessage) json.RawMessage {
	value, ok := py.String(raw)
	if !ok {
		return raw
	}
	value = py.Strip(value)
	if strings.HasPrefix(value, "*.") {
		value = value[2:]
	} else if strings.HasPrefix(value, ".") && len(value) > 1 {
		value = value[1:]
	}
	return py.Marshal(value)
}

func objectFields(raw json.RawMessage, allowed []string, label string) (*py.Object, error) {
	object, err := py.ParseObject(raw)
	if err == nil {
		for _, key := range object.Keys() {
			if !contains(allowed, key) {
				err = errs.Invalidf("unknown field")
				break
			}
		}
	}
	if err != nil {
		return nil, errs.Invalidf("%s: invalid object or unknown field", label)
	}
	return object, nil
}

func items(object *py.Object, key string, limit int) ([]json.RawMessage, error) {
	if !object.Has(key) {
		return nil, nil
	}
	var values []json.RawMessage
	if py.Kind(object.Get(key)) != '[' || json.Unmarshal(object.Get(key), &values) != nil || len(values) > limit {
		return nil, errs.Invalidf("%s must be an array with at most %d entries", key, limit)
	}
	return values, nil
}

func ValidOutboundName(raw json.RawMessage) (string, bool) {
	name, ok := py.String(raw)
	if !ok || py.Len(name) < 1 || py.Len(name) > 64 || name != py.Strip(name) {
		return "", false
	}
	for _, r := range name {
		if !py.IsPrintable(r) && r != '‌' && r != '‍' {
			return "", false
		}
	}
	return name, true
}

func validCredential(value string) bool {
	if value == "" || len(value) > 255 || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if r < 32 || r == 127 || r == utf8.RuneError {
			return false
		}
	}
	return true
}

func Normalize(raw json.RawMessage, destinationLimit int, extraProxyNames []string) (Egress, error) {
	result := Egress{Proxies: []Proxy{}, Rules: []Rule{}}
	value, err := objectFields(raw, []string{"proxies", "rules"}, "Outbound")
	if err != nil {
		return result, err
	}
	proxies, err := items(value, "proxies", 32)
	if err != nil {
		return result, err
	}
	names := []string{}
	for _, item := range proxies {
		proxy, err := objectFields(item, []string{"name", "protocol", "host", "port", "socks5Authentication"}, "Proxy")
		if err != nil {
			return result, err
		}
		name, ok := ValidOutboundName(proxy.Get("name"))
		if !ok || contains(names, name) {
			return result, errs.Invalidf("proxy names must be valid and unique")
		}
		names = append(names, name)
		if proxy.Has("protocol") {
			if protocol, ok := py.String(proxy.Get("protocol")); !ok || protocol != socks5Protocol {
				return result, errs.Invalidf("Mita outbound supports only SOCKS5")
			}
		}
		port, ok := py.Int(proxy.Get("port"))
		if !ok || port < 1 || port > 65535 {
			return result, errs.Invalidf("proxy port must be an integer between 1 and 65535")
		}
		host, ok := py.String(proxy.Get("host"))
		if !ok {
			return result, errs.Invalidf("proxy host must be a string")
		}
		if address, err := py.IPAddress(host); err == nil {
			host = address
		} else if host, err = normalizeDomain(host, false); err != nil {
			return result, err
		}
		entry := Proxy{Name: name, Protocol: socks5Protocol, Host: host, Port: port}
		if proxy.Has("socks5Authentication") {
			auth, err := objectFields(proxy.Get("socks5Authentication"), []string{"user", "password"}, "SOCKS5 authentication")
			if err != nil {
				return result, err
			}
			user, userOK := py.String(auth.Get("user"))
			password, passwordOK := py.String(auth.Get("password"))
			if !userOK || !passwordOK || !validCredential(user) || !validCredential(password) {
				return result, errs.Invalidf("SOCKS5 credentials must be 1 to 255 UTF-8 bytes without control characters")
			}
			entry.Auth = &Auth{User: user, Password: password}
		}
		result.Proxies = append(result.Proxies, entry)
	}

	rules, err := items(value, "rules", 128)
	if err != nil {
		return result, err
	}
	for _, item := range rules {
		rule, err := objectFields(item, []string{"name", "domainNames", "ipRanges", "geoUrls", "action", "proxyNames"}, "Rule")
		if err != nil {
			return result, err
		}
		ruleName := ""
		if rule.Has("name") {
			var ok bool
			if ruleName, ok = py.String(rule.Get("name")); !ok {
				ruleName = "\x00"
			}
		}
		badName := errs.Invalidf("list names must be at most %d characters without control characters", ruleNameMax)
		if py.Len(py.Strip(ruleName)) > ruleNameMax {
			return result, badName
		}
		for _, r := range ruleName {
			if r < 32 || r == 127 {
				return result, badName
			}
		}
		ruleName = py.Strip(ruleName)

		domainItems, err := items(rule, "domainNames", destinationLimit)
		if err != nil {
			return result, err
		}
		domains := []string{}
		for _, domain := range domainItems {
			normalized, err := NormalizeDomain(stripWildcard(domain), true)
			if err != nil {
				return result, err
			}
			domains = appendUnique(domains, normalized)
		}
		rangeItems, err := items(rule, "ipRanges", destinationLimit)
		if err != nil {
			return result, err
		}
		ranges := []string{}
		for _, item := range rangeItems {
			value, ok := py.String(item)
			if !ok || (value != "*" && !strings.Contains(value, "/")) {
				return result, errs.Invalidf("IP ranges must be CIDR strings or *")
			}
			if value != "*" {
				if value, err = py.IPNetwork(value); err != nil {
					return result, errs.Invalid{Msg: err.Error()}
				}
			}
			ranges = append(ranges, value)
		}
		var geoURLs []string
		if rule.Has("geoUrls") {
			if geoURLs, err = geo.NormalizeURLs(rule.Get("geoUrls")); err != nil {
				return result, err
			}
		}
		if len(domains) == 0 && len(ranges) == 0 && len(geoURLs) == 0 {
			return result, errs.Invalidf("each rule needs a domain, an IP range or a GitHub list")
		}
		action, _ := py.String(rule.Get("action"))
		if action != "PROXY" && action != "DIRECT" && action != "REJECT" {
			return result, errs.Invalidf("rule action must be PROXY, DIRECT, or REJECT")
		}
		references, err := items(rule, "proxyNames", 32)
		if err != nil {
			return result, err
		}
		proxyNames := []string{}
		if action == "PROXY" {
			if len(references) == 0 {
				return result, errs.Invalidf("PROXY rule must reference defined proxies")
			}
			for _, ref := range references {
				name, ok := py.String(ref)
				if !ok || (!contains(names, name) && !contains(extraProxyNames, name)) {
					label := ""
					if ruleName != "" {
						label = " " + py.Repr(ruleName)
					}
					return result, errs.Invalidf("rule%s uses outbound %s, which is not defined", label, py.ReprJSON(ref))
				}
				proxyNames = append(proxyNames, name)
			}
		} else if len(references) > 0 {
			return result, errs.Invalidf("only PROXY rules may reference proxies")
		}
		result.Rules = append(result.Rules, Rule{Name: ruleName, DomainNames: domains, IPRanges: ranges,
			Action: action, ProxyNames: proxyNames, GeoURLs: geoURLs})
	}
	return result, nil
}

func Policies(egress json.RawMessage, outboundNames []string) ([]Rule, error) {
	object, err := py.ParseObject(egress)
	if err != nil {
		object = py.NewObject()
	}
	if py.Truthy(object.Get("proxies")) {
		return nil, errs.Invalidf("SOCKS5 proxies are added in the Outbounds tab now (socks5:// link)")
	}
	input := py.NewObject()
	if object.Has("rules") {
		input.Set("rules", object.Get("rules"))
	}
	normalized, err := Normalize(py.Marshal(input), RuleDestinationLimit, outboundNames)
	if err != nil {
		return nil, err
	}
	for _, rule := range normalized.Rules {
		label := ""
		if rule.Name != "" {
			label = " " + py.Repr(rule.Name)
		}
		if contains(rule.DomainNames, "*") || contains(rule.IPRanges, "*") {
			return nil, errs.Invalidf("policy%s: use 'Everything else' instead of *", label)
		}
		if rule.Action == "PROXY" && len(rule.ProxyNames) != 1 {
			return nil, errs.Invalidf("policy%s must use exactly one outbound", label)
		}
	}
	return normalized.Rules, nil
}

func NormalizeFinal(raw json.RawMessage, outboundNames []string) (string, error) {
	invalid := errs.Invalidf("'Everything else' must be direct, block or a saved outbound")
	if py.Kind(raw) == 0 || py.Kind(raw) == 'n' {
		return "direct", nil
	}
	value, ok := py.String(raw)
	if !ok {
		return "", invalid
	}
	if value == "" {
		return "direct", nil
	}
	if !contains(FinalTargets, value) && !contains(outboundNames, value) {
		return "", invalid
	}
	return value, nil
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

func appendUnique(list []string, value string) []string {
	if contains(list, value) {
		return list
	}
	return append(list, value)
}
