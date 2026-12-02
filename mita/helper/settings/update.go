package settings

import (
	"encoding/json"
	"strconv"

	"mita/helper/egress"
	"mita/helper/errs"
	"mita/helper/geo"
	"mita/helper/py"
)

type UpdateRequest struct {
	Body          json.RawMessage `json:"body"`
	Settings      json.RawMessage `json:"settings"`
	Downloaded    json.RawMessage `json:"downloaded"`
	OutboundNames []string        `json:"outbound_names"`
	DataDir       string          `json:"data_dir"`
}

type UpdateResult struct {
	Settings       *py.Object `json:"settings"`
	RoutingChanged bool       `json:"routing_changed"`
}

func object(raw json.RawMessage) *py.Object {
	parsed, err := py.ParseObject(raw)
	if err != nil {
		return py.NewObject()
	}
	return parsed
}

func getOr(o *py.Object, key string, fallback json.RawMessage) json.RawMessage {
	if o.Has(key) {
		return o.Get(key)
	}
	return fallback
}

func Update(req UpdateRequest) (UpdateResult, error) {
	body, err := py.ParseObject(req.Body)
	if err != nil {
		return UpdateResult{}, errs.Invalidf("JSON body must be an object")
	}
	settings, err := py.ParseObject(req.Settings)
	if err != nil {
		return UpdateResult{}, errs.Invalidf("settings.json has an invalid structure; restore it from a backup")
	}
	downloaded := object(req.Downloaded)

	host := ""
	if text, ok := py.String(getOr(body, "public_mieru_host", getOr(settings, "public_mieru_host", py.Marshal("")))); ok {
		host = py.Strip(text)
	}
	if !validHost(host) {
		return UpdateResult{}, errs.Invalidf("invalid public_mieru_host")
	}
	fallbackPort, err := storedInt(getOr(settings, "public_mieru_port", py.Marshal(8443)))
	if err != nil {
		return UpdateResult{}, err
	}
	port, err := ParseInt(body, "public_mieru_port", fallbackPort, 1, 65535)
	if err != nil {
		return UpdateResult{}, err
	}
	base, err := NormalizeBaseURL(getOr(body, "subscription_base_url", getOr(settings, "subscription_base_url", py.Marshal(""))))
	if err != nil {
		return UpdateResult{}, err
	}
	if body.Has("log_level") {
		level := py.Strip(upper(pyStr(body.Get("log_level"))))
		if !contains(logLevels, level) {
			return UpdateResult{}, errs.Invalidf("invalid log_level")
		}
		settings.SetValue("log_level", level)
	}
	if body.Has("postgres_dsn") {
		dsn := ""
		if py.Kind(body.Get("postgres_dsn")) != 'n' {
			var ok bool
			if dsn, ok = py.String(body.Get("postgres_dsn")); !ok {
				return UpdateResult{}, errs.Invalidf("postgres_dsn must be a string")
			}
		}
		dsn = py.Strip(dsn)
		if py.Len(dsn) > 4096 {
			return UpdateResult{}, errs.Invalidf("postgres_dsn is too long")
		}
		settings.SetValue("postgres_dsn", dsn)
	}
	if body.Has("contact_email") {
		email, err := NormalizeContactEmail(body.Get("contact_email"))
		if err != nil {
			return UpdateResult{}, err
		}
		settings.SetValue("contact_email", email)
	}
	if body.Has("hysteria2_enabled") {
		kind := py.Kind(body.Get("hysteria2_enabled"))
		if kind != 't' && kind != 'f' {
			return UpdateResult{}, errs.Invalidf("hysteria2_enabled must be a boolean")
		}
		settings.Set("hysteria2_enabled", body.Get("hysteria2_enabled"))
	}
	if body.Has("hysteria2_host") || body.Has("hysteria2_sni") {
		for _, key := range []string{"hysteria2_host", "hysteria2_sni"} {
			value, ok := py.String(getOr(body, key, getOr(settings, key, py.Marshal(""))))
			if !ok || py.Len(value) > 253 || py.HasSpace(value) || containsSlash(value) {
				return UpdateResult{}, errs.Invalidf("invalid %s", key)
			}
			settings.SetValue(key, py.Strip(value))
		}
	}
	if body.Has("hysteria2_port") {
		port, err := ParseInt(body, "hysteria2_port", 443, 1, 65535)
		if err != nil {
			return UpdateResult{}, err
		}
		settings.SetValue("hysteria2_port", port)
	}
	if body.Has("postgres_outbound") {
		via := ""
		if py.Truthy(body.Get("postgres_outbound")) {
			var ok bool
			if via, ok = py.String(body.Get("postgres_outbound")); !ok {
				return UpdateResult{}, errs.Invalidf("postgres_outbound must be an outbound name or empty")
			}
		}
		settings.SetValue("postgres_outbound", via)
	}

	if body.Has("geo_sources") {
		sources, err := geo.NormalizeSources(body.Get("geo_sources"))
		if err != nil {
			return UpdateResult{}, err
		}
		settings.SetValue("geo_sources", sources)
		snapshots := merged(settings.Object("geo_snapshots"), downloaded)
		if len(geo.Stale(geo.PolicyURLs(settings.Get("egress")), snapshots, sources, req.DataDir)) > 0 {
			return UpdateResult{}, errs.Invalidf("a Geo list changed while saving; save again")
		}
		settings.SetValue("geo_snapshots", snapshots)
	}
	if body.Has("egress") {
		normalized, err := egress.Normalize(body.Get("egress"), egress.RuleDestinationLimit, req.OutboundNames)
		if err != nil {
			return UpdateResult{}, err
		}
		settings.SetValue("egress", normalized)
		used := geo.PolicyURLs(settings.Get("egress"))
		snapshots := merged(settings.Object("geo_snapshots"), downloaded)
		sources := py.NewObject()
		if py.Truthy(settings.Get("geo_sources")) {
			sources = settings.Object("geo_sources")
		}
		if len(geo.Stale(used, snapshots, sources, req.DataDir)) > 0 {
			return UpdateResult{}, errs.Invalidf("a Geo list changed while saving; save again")
		}
		kept := py.NewObject()
		for _, url := range snapshots.Keys() {
			if contains(used, url) {
				kept.Set(url, snapshots.Get(url))
			}
		}
		settings.SetValue("geo_snapshots", kept)
	}
	if body.Has("routing_final") {
		final, err := egress.NormalizeFinal(body.Get("routing_final"), req.OutboundNames)
		if err != nil {
			return UpdateResult{}, err
		}
		settings.SetValue("routing_final", final)
	}
	changed := body.Has("egress") || body.Has("geo_sources") || body.Has("routing_final") || body.Has("postgres_outbound") ||
		(body.Has("postgres_dsn") && py.Truthy(settings.Get("postgres_outbound")))

	settings.SetValue("public_mieru_host", host)
	settings.SetValue("public_mieru_port", port)
	settings.SetValue("subscription_base_url", base)
	return UpdateResult{Settings: settings, RoutingChanged: changed}, nil
}

func merged(base, extra *py.Object) *py.Object {
	result := base.Copy()
	for _, key := range extra.Keys() {
		result.Set(key, extra.Get(key))
	}
	return result
}

func storedInt(raw json.RawMessage) (int64, error) {
	if value, ok := py.Int(raw); ok {
		return value, nil
	}
	if text, ok := py.String(raw); ok {
		if value, err := strconv.ParseInt(py.Strip(text), 10, 64); err == nil {
			return value, nil
		}
		return 0, errs.Invalidf("invalid literal for int() with base 10: %s", py.Repr(text))
	}
	return 0, errs.Invalidf("invalid public_mieru_port")
}

func upper(s string) string {
	runes := []rune(s)
	for i, r := range runes {
		if r >= 'a' && r <= 'z' {
			runes[i] = r - 32
		}
	}
	return string(runes)
}

func containsSlash(s string) bool {
	for _, r := range s {
		if r == '/' {
			return true
		}
	}
	return false
}
