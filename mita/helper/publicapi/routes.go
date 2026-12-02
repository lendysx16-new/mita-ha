// Package publicapi contains public subscription request classification.
package publicapi

import (
	"encoding/json"
	"regexp"
	"strings"
)

var asset = regexp.MustCompile("^/sub/([A-Za-z0-9_-]{16,})/assets/(subscription\\.mjs|vendor/(preact|htm)\\.mjs)$")
var download = regexp.MustCompile("^/sub/([A-Za-z0-9_-]{16,})/download/([a-z0-9-]+)/([a-z0-9-]+)$")
var subscription = regexp.MustCompile("^/sub/([A-Za-z0-9_-]{16,})$")

type Request struct {
	Path      string
	Raw       bool
	Web       bool
	Accept    string
	FetchMode string
	FetchDest string
}

type Route struct {
	Kind   string `json:"kind"`
	Token  string `json:"token,omitempty"`
	Asset  string `json:"asset,omitempty"`
	Client string `json:"client,omitempty"`
	Target string `json:"target,omitempty"`
}

func Classify(req Request) Route {
	if match := asset.FindStringSubmatch(req.Path); match != nil {
		return Route{Kind: "asset", Token: match[1], Asset: match[2]}
	}
	if match := download.FindStringSubmatch(req.Path); match != nil {
		return Route{Kind: "download", Token: match[1], Client: match[2], Target: match[3]}
	}
	if match := subscription.FindStringSubmatch(req.Path); match != nil {
		navigation := strings.EqualFold(req.FetchMode, "navigate") || strings.EqualFold(req.FetchDest, "document")
		kind := "yaml"
		if req.Web || (!req.Raw && navigation && strings.Contains(strings.ToLower(req.Accept), "text/html")) {
			kind = "html"
		}
		return Route{Kind: kind, Token: match[1]}
	}
	if strings.EqualFold(req.FetchDest, "document") {
		return Route{Kind: "not-found-html"}
	}
	return Route{Kind: "not-found"}
}

var Commands = map[string]func(json.RawMessage) (any, error){
	"public-route": func(raw json.RawMessage) (any, error) {
		var req Request
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return Classify(req), nil
	},
}
