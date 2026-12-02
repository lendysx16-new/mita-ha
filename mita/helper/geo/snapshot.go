package geo

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"mita/helper/errs"
	"mita/helper/py"
)

var domainKeys = map[string]bool{"domain": true, "domain_suffix": true, "domain_keyword": true, "domain_regex": true}

func StoreRuleSet(ruleSet py.Value, dataDir string) (string, string, error) {
	sum := sha256.Sum256(py.DumpsSorted(ruleSet))
	digest := hex.EncodeToString(sum[:])
	name := digest[:32] + ".json"
	path := filepath.Join(RulesDir(dataDir), name)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(RulesDir(dataDir), 0o755); err != nil {
			return "", "", err
		}
		if err := WriteJSON(path, ruleSet); err != nil {
			return "", "", err
		}
	}
	return name, digest, nil
}

func Counts(source py.Value) (int, int) {
	domains, ranges := 0, 0
	root, ok := source.(*py.Dict)
	if !ok {
		return 0, 0
	}
	stack := nestedRules(root)
	for len(stack) > 0 {
		rule := stack[len(stack)-1]
		stack = append(stack[:len(stack)-1], nestedRules(rule)...)
		for _, pair := range rule.Pairs {
			size := 0
			switch v := pair.Value.(type) {
			case []py.Value:
				size = len(v)
			case []string:
				size = len(v)
			case string:
				size = 1
			}
			if domainKeys[pair.Key] {
				domains += size
			} else if pair.Key == "ip_cidr" {
				ranges += size
			}
		}
	}
	return domains, ranges
}

func nestedRules(rule *py.Dict) []*py.Dict {
	value, _ := rule.Get("rules")
	list, _ := value.([]py.Value)
	var result []*py.Dict
	for _, item := range list {
		if dict, ok := item.(*py.Dict); ok {
			result = append(result, dict)
		}
	}
	return result
}

func DownloadSnapshot(item string, sources *py.Object, dataDir string) (*py.Dict, error) {
	source := SourceFor(item, sources)
	var ruleSet py.Value
	var err error
	if source == "json" {
		ruleSet, err = FetchJSON(item)
	} else {
		kind, name, _ := Category(item)
		var path string
		if path, err = FetchDat(kind, source, false, dataDir); err == nil {
			ruleSet, err = ReadDatCategory(path, kind, name)
		}
		if err != nil {
			err = describeKind(kind, name, err)
		}
	}
	if err != nil {
		return nil, err
	}
	file, digest, err := StoreRuleSet(ruleSet, dataDir)
	if err != nil {
		return nil, err
	}
	domains, ranges := Counts(ruleSet)
	snapshot := &py.Dict{}
	snapshot.Set("source", source)
	snapshot.Set("updated_at", UTCNow())
	snapshot.Set("sha256", digest)
	snapshot.Set("file", file)
	snapshot.Set("domains", domains)
	snapshot.Set("ip_ranges", ranges)
	return snapshot, nil
}

func objectOf(raw json.RawMessage) *py.Object {
	object, err := py.ParseObject(raw)
	if err != nil {
		return py.NewObject()
	}
	return object
}

func storedSources(settings *py.Object) *py.Object {
	if py.Truthy(settings.Get("geo_sources")) {
		return settings.Object("geo_sources")
	}
	return py.NewObject()
}

type PrefetchRequest struct {
	Body     json.RawMessage `json:"body"`
	Settings json.RawMessage `json:"settings"`
	DataDir  string          `json:"data_dir"`
}

func Prefetch(req PrefetchRequest) (*py.Object, error) {
	downloaded := py.NewObject()
	body, current := objectOf(req.Body), objectOf(req.Settings)
	if !body.Has("egress") && !body.Has("geo_sources") {
		return downloaded, nil
	}
	sources := storedSources(current)
	if body.Has("geo_sources") {
		var err error
		if sources, err = NormalizeSources(body.Get("geo_sources")); err != nil {
			return nil, err
		}
	}
	var items []string
	if body.Has("egress") {
		rules := []json.RawMessage{}
		if egress, err := py.ParseObject(body.Get("egress")); err == nil && py.Truthy(egress.Get("rules")) {
			_ = json.Unmarshal(egress.Get("rules"), &rules)
		}
		items = []string{}
		for _, raw := range rules {
			rule, err := py.ParseObject(raw)
			if err != nil || !rule.Has("geoUrls") {
				continue
			}
			urls, err := NormalizeURLs(rule.Get("geoUrls"))
			if err != nil {
				return nil, err
			}
			for _, url := range urls {
				items = appendUnique(items, url)
			}
		}
	} else {
		items = PolicyURLs(current.Get("egress"))
	}
	for _, item := range Stale(items, current.Object("geo_snapshots"), sources, req.DataDir) {
		snapshot, err := DownloadSnapshot(item, sources, req.DataDir)
		if err != nil {
			return nil, err
		}
		downloaded.Set(item, py.Marshal(snapshot))
	}
	return downloaded, nil
}

type RefreshRequest struct {
	Settings json.RawMessage `json:"settings"`
	Fresh    json.RawMessage `json:"fresh"`
	DataDir  string          `json:"data_dir"`
}

type RefreshResult struct {
	Fresh *py.Object `json:"fresh"`
	Log   []string   `json:"log"`
}

func Refresh(req RefreshRequest) RefreshResult {
	settings := objectOf(req.Settings)
	urls := PolicyURLs(settings.Get("egress"))
	sources := storedSources(settings)
	result := RefreshResult{Fresh: py.NewObject(), Log: []string{}}
	for _, kind := range sources.Keys() {
		url, ok := py.String(sources.Get(kind))
		if !ok {
			continue
		}
		used := false
		for _, item := range urls {
			if SourceFor(item, sources) == url {
				used = true
			}
		}
		if !used {
			continue
		}
		if _, err := FetchDat(kind, url, true, req.DataDir); err != nil {
			result.Log = append(result.Log, "[web] "+kind+".dat update failed ("+message(err)+"); using the cached copy")
		}
	}
	for _, url := range urls {
		snapshot, err := DownloadSnapshot(url, sources, req.DataDir)
		if err != nil {
			result.Log = append(result.Log, "[web] Geo update failed for "+Label(url)+"; keeping the previous list")
			continue
		}
		result.Fresh.Set(url, py.Marshal(snapshot))
	}
	return result
}

type MergeResult struct {
	Snapshots *py.Object `json:"snapshots"`
	Changed   bool       `json:"changed"`
}

func Merge(req RefreshRequest) MergeResult {
	settings, fresh := objectOf(req.Settings), objectOf(req.Fresh)
	used := PolicyURLs(settings.Get("egress"))
	stored := settings.Object("geo_snapshots")
	snapshots := py.NewObject()
	for _, url := range stored.Keys() {
		if contains(used, url) {
			snapshots.Set(url, stored.Get(url))
		}
	}
	changed := snapshots.Len() != stored.Len()
	sources := storedSources(settings)
	for _, url := range fresh.Keys() {
		snapshot := objectOf(fresh.Get(url))
		source, _ := py.String(snapshot.Get("source"))
		old := objectOf(snapshots.Get(url))
		oldSource := "json"
		if old.Has("source") {
			oldSource = py.ReprJSON(old.Get("source"))
			if text, ok := py.String(old.Get("source")); ok {
				oldSource = text
			}
		}
		if contains(used, url) && source == SourceFor(url, sources) &&
			(string(old.Get("sha256")) != string(snapshot.Get("sha256")) || oldSource != source) {
			snapshots.Set(url, fresh.Get(url))
			changed = true
		}
	}
	return MergeResult{Snapshots: snapshots, Changed: changed}
}

func message(err error) string {
	var invalid errs.Invalid
	if errors.As(err, &invalid) {
		return invalid.Msg
	}
	return err.Error()
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}
