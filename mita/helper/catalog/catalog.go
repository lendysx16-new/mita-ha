// Package catalog validates and projects the subscription client catalog.
package catalog

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"mita/helper/errs"
)

type object = map[string]json.RawMessage

func str(raw json.RawMessage) string {
	var value string
	_ = json.Unmarshal(raw, &value)
	return value
}

func flag(raw json.RawMessage) bool {
	return string(raw) == "true"
}

func downloads(client object) ([]object, error) {
	var result []object
	if err := json.Unmarshal(client["downloads"], &result); err != nil {
		return nil, err
	}
	return result, nil
}

func Validate(clients []object) error {
	for _, client := range clients {
		id := str(client["id"])
		entries, err := downloads(client)
		if err != nil {
			return errs.Invalidf("%s: invalid downloads", id)
		}
		for _, entry := range entries {
			_, asset := entry["asset"]
			_, url := entry["url"]
			if asset == url {
				return errs.Invalidf("%s: download needs exactly one of asset/url", id)
			}
			if asset {
				if _, err := regexp.Compile(str(entry["asset"])); err != nil {
					return errs.Invalidf("%s: invalid asset pattern", id)
				}
				if str(client["repo"]) == "" || str(entry["target"]) == "" {
					return errs.Invalidf("%s: GitHub download needs repo and target", id)
				}
			}
		}
	}
	return nil
}

func Public(clients []object) ([]map[string]any, error) {
	if err := Validate(clients); err != nil {
		return nil, err
	}
	result := []map[string]any{}
	for _, client := range clients {
		entries, _ := downloads(client)
		projected := []object{}
		for _, entry := range entries {
			item := object{}
			for _, key := range []string{"os", "label", "note", "target", "url"} {
				if raw, ok := entry[key]; ok {
					item[key] = raw
				}
			}
			projected = append(projected, item)
		}
		var scheme any
		if raw, ok := client["scheme"]; ok {
			scheme = raw
		}
		result = append(result, map[string]any{
			"id": str(client["id"]), "name": str(client["name"]), "scheme": scheme,
			"hwid": flag(client["hwid"]), "xhwid_param": flag(client["xhwid_param"]),
			"downloads": projected,
		})
	}
	return result, nil
}

type Asset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
}

var repoPattern = regexp.MustCompile("^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$")

func Fetch(repo string, client *http.Client, origin string) ([]Asset, error) {
	if !repoPattern.MatchString(repo) || strings.Contains(repo, "..") {
		return nil, errs.Invalidf("invalid GitHub repository")
	}
	req, err := http.NewRequest(http.MethodGet, origin+"/repos/"+repo+"/releases/latest", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "mita-admin")
	resp, err := client.Do(req)
	if err != nil {
		return nil, errs.Delivery{Msg: "GitHub release lookup failed"}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errs.Delivery{Msg: fmt.Sprintf("GitHub release lookup failed: HTTP %d", resp.StatusCode)}
	}
	const limit = 8 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(data) > limit {
		return nil, errs.Delivery{Msg: "GitHub release lookup failed: response too large or unreadable"}
	}
	var payload struct{ Assets []Asset }
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, errs.Delivery{Msg: "GitHub release lookup failed: invalid JSON"}
	}
	result := []Asset{}
	for _, item := range payload.Assets {
		if item.Name != "" && item.URL != "" {
			result = append(result, item)
		}
	}
	return result, nil
}

func Match(pattern string, assets []Asset) (string, error) {
	regex, err := regexp.Compile("^(?:" + pattern + ")$")
	if err != nil {
		return "", errs.Invalidf("invalid asset pattern")
	}
	for _, asset := range assets {
		if regex.MatchString(asset.Name) {
			return asset.URL, nil
		}
	}
	return "", errs.Delivery{Msg: "matching release asset not found"}
}

var Commands = map[string]func(json.RawMessage) (any, error){
	"catalog-public": func(raw json.RawMessage) (any, error) {
		var req struct{ Clients []object }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return Public(req.Clients)
	},
	"catalog-release": func(raw json.RawMessage) (any, error) {
		var req struct{ Repo string }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		client := &http.Client{Timeout: 10 * time.Second}
		return Fetch(req.Repo, client, "https://api.github.com")
	},
	"catalog-match": func(raw json.RawMessage) (any, error) {
		var req struct {
			Pattern string
			Assets  []Asset
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return Match(req.Pattern, req.Assets)
	},
}
