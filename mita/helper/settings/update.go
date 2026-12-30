package settings

import (
	"crypto/rand"
	"encoding/json"
	"strconv"

	"mita/helper/connections"
	"mita/helper/egress"
	"mita/helper/errs"
	"mita/helper/geo"
	"mita/helper/py"
)

var ErrGeoChanged = errs.Invalidf("a Geo list changed while saving; save again")

type UpdateRequest struct {
	Body          json.RawMessage `json:"body"`
	Settings      json.RawMessage `json:"settings"`
	Downloaded    json.RawMessage `json:"downloaded"`
	OutboundNames []string        `json:"outbound_names"`
	DataDir       string          `json:"data_dir"`
}

type UpdateResult struct {
	Connections    connections.Options `json:"-"`
	Settings       *py.Object          `json:"settings"`
	RoutingChanged bool                `json:"routing_changed"`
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
	for _, name := range connections.Names {
		enabled := name + "_enabled"
		if body.Has(enabled) {
			if kind := py.Kind(body.Get(enabled)); kind != 't' && kind != 'f' {
				return UpdateResult{}, errs.Invalidf("%s must be a boolean", enabled)
			}
			settings.Set(enabled, body.Get(enabled))
		}
		key := name + "_port"
		if name != "mieru" && body.Has(key) {
			value, err := ParseInt(body, key, 0, 1, 65535)
			if err != nil {
				return UpdateResult{}, err
			}
			settings.SetValue(key, value)
		}
	}
	settings.Delete("hysteria2_sni")
	if body.Has("hysteria2_host") {
		value, ok := py.String(body.Get("hysteria2_host"))
		if !ok || (value != "" && !validHost(value)) {
			return UpdateResult{}, errs.Invalidf("invalid hysteria2_host")
		}
		settings.SetValue("hysteria2_host", value)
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
			return UpdateResult{}, ErrGeoChanged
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
			return UpdateResult{}, ErrGeoChanged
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
	var options connections.Options
	if err := json.Unmarshal(py.Marshal(settings), &options); err != nil {
		return UpdateResult{}, errs.Invalidf("invalid connection settings")
	}
	if options.NeedsSecret() && options.Secret == "" {
		options.Secret = rand.Text()
		settings.SetValue("inbound_secret", options.Secret)
	}
	if err := options.Validate(); err != nil {
		return UpdateResult{}, err
	}
	return UpdateResult{Settings: settings, RoutingChanged: changed, Connections: options}, nil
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
