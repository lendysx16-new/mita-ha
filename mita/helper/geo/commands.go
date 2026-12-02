package geo

import (
	"encoding/json"

	"mita/helper/py"
)

type request struct {
	URLs     json.RawMessage `json:"urls"`
	Sources  json.RawMessage `json:"sources"`
	RuleSet  json.RawMessage `json:"rule_set"`
	DataDir  string          `json:"data_dir"`
	Settings json.RawMessage `json:"settings"`
	Fresh    json.RawMessage `json:"fresh"`
}

func command(run func(request) (any, error)) func(json.RawMessage) (any, error) {
	return func(raw json.RawMessage) (any, error) {
		var req request
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return run(req)
	}
}

type stored struct {
	File     string `json:"file"`
	SHA256   string `json:"sha256"`
	Domains  int    `json:"domains"`
	IPRanges int    `json:"ip_ranges"`
}

var Commands = map[string]func(json.RawMessage) (any, error){
	"geo-normalize-urls": command(func(req request) (any, error) { return NormalizeURLs(req.URLs) }),
	"geo-normalize-sources": command(func(req request) (any, error) {
		return NormalizeSources(req.Sources)
	}),
	"geo-store": command(func(req request) (any, error) {
		ruleSet, err := py.ParseValue(req.RuleSet)
		if err != nil {
			return nil, err
		}
		file, digest, err := StoreRuleSet(ruleSet, req.DataDir)
		if err != nil {
			return nil, err
		}
		domains, ranges := Counts(ruleSet)
		return stored{file, digest, domains, ranges}, nil
	}),
	"geo-counts": command(func(req request) (any, error) {
		ruleSet, err := py.ParseValue(req.RuleSet)
		if err != nil {
			return nil, err
		}
		domains, ranges := Counts(ruleSet)
		return map[string]int{"domains": domains, "ip_ranges": ranges}, nil
	}),
	"settings-prefetch": func(raw json.RawMessage) (any, error) {
		var req PrefetchRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return Prefetch(req)
	},
	"geo-refresh": func(raw json.RawMessage) (any, error) {
		var req RefreshRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return Refresh(req), nil
	},
	"geo-merge": func(raw json.RawMessage) (any, error) {
		var req RefreshRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return Merge(req), nil
	},
}
