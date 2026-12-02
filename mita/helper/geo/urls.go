package geo

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"mita/helper/errs"
	"mita/helper/py"
)

const (
	categoryPrefix = "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/sing/geo/"
	listsPerPolicy = 8
)

var (
	categoryPattern = regexp.MustCompile(`^(geosite|geoip):([a-z0-9][a-z0-9_.!@-]{0,99})$`)
	pathPartPattern = regexp.MustCompile(`^[A-Za-z0-9_.!@-]+$`)
	ruleFilePattern = regexp.MustCompile(`^[0-9a-f]{32}\.json$`)
	Kinds           = []string{"geosite", "geoip"}
	datHosts        = map[string]bool{"github.com": true, "raw.githubusercontent.com": true,
		"cdn.jsdelivr.net": true, "fastly.jsdelivr.net": true, "testingcf.jsdelivr.net": true}
)

func CategoryURL(kind, name string) string {
	return categoryPrefix + kind + "/" + name + ".json"
}

func Category(url string) (string, string, bool) {
	for _, kind := range Kinds {
		prefix := categoryPrefix + kind + "/"
		if strings.HasPrefix(url, prefix) && strings.HasSuffix(url, ".json") && len(url) >= len(prefix)+len(".json") {
			return kind, url[len(prefix) : len(url)-len(".json")], true
		}
	}
	return "", "", false
}

func Label(url string) string {
	if kind, name, ok := Category(url); ok {
		return kind + ":" + name
	}
	return url
}

func NormalizeURLs(raw json.RawMessage) ([]string, error) {
	var items []json.RawMessage
	if py.Kind(raw) != '[' || json.Unmarshal(raw, &items) != nil || len(items) > listsPerPolicy {
		return nil, errs.Invalidf("provide up to %d GeoSite / GeoIP categories or GitHub links", listsPerPolicy)
	}
	normalized := []string{}
	for _, item := range items {
		url, ok := py.String(item)
		if !ok || py.Len(url) > 2048 {
			return nil, errs.Invalidf("invalid GitHub Geo URL")
		}
		value, err := normalizeURL(url)
		if err != nil {
			return nil, err
		}
		normalized = appendUnique(normalized, value)
	}
	return normalized, nil
}

func normalizeURL(url string) (string, error) {
	stripped := py.Strip(url)
	lower := strings.ToLower(stripped)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		match := categoryPattern.FindStringSubmatch(lower)
		if match == nil || match[2] == "." || match[2] == ".." {
			return "", errs.Invalidf("%s is not a category: use geosite:<name>, geoip:<name> or a GitHub link", py.Repr(stripped))
		}
		return CategoryURL(match[1], match[2]), nil
	}
	parsed, err := py.SplitURL(stripped)
	if err != nil {
		return "", errs.Invalid{Msg: err.Error()}
	}
	parts := strings.Split(parsed.Path, "/")[1:]
	valid := parsed.Scheme == "https" && parsed.Query == "" && parsed.Fragment == ""
	for _, part := range parts {
		if !pathPartPattern.MatchString(part) || part == "." || part == ".." {
			valid = false
		}
	}
	if !valid {
		return "", errs.Invalidf("use an HTTPS GitHub link to a source JSON file")
	}
	if parsed.Netloc == "github.com" && len(parts) >= 5 && parts[2] == "blob" {
		parts = append(parts[:2], parts[3:]...)
	} else if parsed.Netloc != "raw.githubusercontent.com" {
		return "", errs.Invalidf("use github.com/.../blob/... or raw.githubusercontent.com")
	}
	if len(parts) < 4 || !strings.HasSuffix(strings.ToLower(parts[len(parts)-1]), ".json") {
		return "", errs.Invalidf("Geo links must point to a source .json file")
	}
	return "https://raw.githubusercontent.com/" + strings.Join(parts, "/"), nil
}

func NormalizeSources(raw json.RawMessage) (*py.Object, error) {
	invalid := errs.Invalidf("geo_sources must be an object with geosite and/or geoip URLs")
	value, err := py.ParseObject(raw)
	if err != nil {
		return nil, invalid
	}
	for _, key := range value.Keys() {
		if key != "geosite" && key != "geoip" {
			return nil, invalid
		}
	}
	sources := py.NewObject()
	for _, kind := range Kinds {
		url := ""
		if value.Has(kind) {
			var ok bool
			if url, ok = py.String(value.Get(kind)); !ok {
				return nil, errs.Invalidf("invalid %s.dat URL", kind)
			}
		}
		if py.Len(url) > 2048 {
			return nil, errs.Invalidf("invalid %s.dat URL", kind)
		}
		url = py.Strip(url)
		if url == "" {
			continue
		}
		bad := errs.Invalidf("%s.dat must be an https link to a .dat file on GitHub or jsDelivr", kind)
		parsed, err := py.SplitURL(url)
		if err != nil {
			return nil, errs.Invalid{Msg: err.Error()}
		}
		port, _, err := parsed.Port()
		if err != nil {
			return nil, errs.Invalid{Msg: err.Error()}
		}
		if parsed.Scheme != "https" || !datHosts[parsed.Hostname()] || parsed.Username() != "" || port != 0 ||
			!strings.HasSuffix(strings.ToLower(parsed.Path), ".dat") {
			return nil, bad
		}
		sources.SetValue(kind, url)
	}
	return sources, nil
}

func SourceFor(item string, sources *py.Object) string {
	if kind, _, ok := Category(item); ok {
		if source, ok := py.String(sources.Get(kind)); ok {
			return source
		}
		if sources.Has(kind) {
			return string(sources.Get(kind))
		}
	}
	return "json"
}

func PolicyURLs(egress json.RawMessage) []string {
	urls := []string{}
	object, err := py.ParseObject(egress)
	if err != nil {
		return urls
	}
	var rules []json.RawMessage
	if json.Unmarshal(object.Get("rules"), &rules) != nil {
		return urls
	}
	for _, rule := range rules {
		fields, err := py.ParseObject(rule)
		if err != nil {
			continue
		}
		var list []json.RawMessage
		if py.Kind(fields.Get("geoUrls")) != '[' || json.Unmarshal(fields.Get("geoUrls"), &list) != nil {
			continue
		}
		for _, item := range list {
			if url, ok := py.String(item); ok {
				urls = appendUnique(urls, url)
			}
		}
	}
	return urls
}

func RulesDir(dataDir string) string {
	return filepath.Join(dataDir, "geo-cache", "rules")
}

func SnapshotFile(dataDir string, snapshot json.RawMessage) (string, bool) {
	object, err := py.ParseObject(snapshot)
	if err != nil {
		return "", false
	}
	name, ok := py.String(object.Get("file"))
	if !ok || !ruleFilePattern.MatchString(name) {
		return "", false
	}
	path := filepath.Join(RulesDir(dataDir), name)
	if _, err := os.Stat(path); err != nil {
		return "", false
	}
	return path, true
}

func snapshotSource(snapshot json.RawMessage) string {
	object, err := py.ParseObject(snapshot)
	if err != nil || !object.Has("source") {
		return "json"
	}
	if source, ok := py.String(object.Get("source")); ok {
		return source
	}
	return string(object.Get("source"))
}

func Stale(items []string, snapshots, sources *py.Object, dataDir string) []string {
	stale := []string{}
	for _, item := range items {
		if !snapshots.Has(item) || snapshotSource(snapshots.Get(item)) != SourceFor(item, sources) {
			stale = append(stale, item)
			continue
		}
		if _, ok := SnapshotFile(dataDir, snapshots.Get(item)); !ok {
			stale = append(stale, item)
		}
	}
	return stale
}

func appendUnique(list []string, value string) []string {
	for _, item := range list {
		if item == value {
			return list
		}
	}
	return append(list, value)
}
