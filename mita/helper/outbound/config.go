package outbound

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"mita/helper/errs"
)

type ConfigEntry struct {
	Name     string
	Port     int
	Password string
	Outbound object
	Size     int
}

type Policy struct {
	Action      string
	ProxyNames  []string
	DomainNames []string
	IPRanges    []string
	GeoURLs     []string
}

type Forward struct {
	Outbound string
	Host     string
	Port     int
	Listen   int
}

type ConfigRequest struct {
	Entries  []ConfigEntry
	Policies []Policy
	Final    string
	Password string
	GeoPaths map[string]string
	Postgres *Forward
}

type configObject = map[string]any

func loopback(tag string, port int, password string) configObject {
	return configObject{"type": "socks", "tag": tag, "listen": "127.0.0.1", "listen_port": port,
		"users": []configObject{{"username": "mita", "password": password}}}
}

func BuildConfig(req ConfigRequest) (configObject, error) {
	index := map[string]int{}
	router := loopback("router", 1180, req.Password)
	if DomainStatsEnabled() {
		router["users"] = append(router["users"].([]configObject), configObject{"username": "mita-account-master", "password": req.Password})
	}
	inbounds := []configObject{router}
	outbounds := []configObject{}
	endpoints := []configObject{}
	rules := []configObject{}
	ruleSets := []configObject{}
	seen := map[string]bool{}
	for i, entry := range req.Entries {
		index[entry.Name] = i
		if err := Validate(entry.Outbound, entry.Size); err != nil {
			return nil, err
		}
		probe, tag := fmt.Sprintf("probe-%d", i), fmt.Sprintf("out-%d", i)
		inbounds = append(inbounds, loopback(probe, entry.Port, entry.Password))
		out := configObject{}
		for key, value := range entry.Outbound {
			out[key] = value
		}
		out["tag"] = tag
		switch text(entry.Outbound["type"]) {
		case "awg", "masque-client":
			if text(entry.Outbound["type"]) == "awg" {
				if _, exists := out["useIntegratedTun"]; !exists {
					out["useIntegratedTun"] = false
				}
			}
			endpoints = append(endpoints, out)
		default:
			outbounds = append(outbounds, out)
		}
		rules = append(rules, configObject{"inbound": []string{probe}, "outbound": tag})
	}
	outbounds = append(outbounds, configObject{"type": "direct", "tag": "direct"})
	if db := req.Postgres; db != nil {
		i, exists := index[db.Outbound]
		if !exists {
			return nil, errs.Invalidf("the PostgreSQL connection uses an undefined outbound")
		}
		inbounds = append(inbounds, configObject{"type": "direct", "tag": "postgres", "listen": "127.0.0.1",
			"listen_port": db.Listen, "network": "tcp", "override_address": db.Host, "override_port": db.Port})
		rules = append(rules, configObject{"inbound": []string{"postgres"}, "outbound": fmt.Sprintf("out-%d", i)})
	}
	rules = append(rules, configObject{"inbound": []string{"router"}, "action": "sniff"})
	target := func(action, proxy string) (configObject, error) {
		result := configObject{"inbound": []string{"router"}}
		switch action {
		case "REJECT":
			result["action"] = "reject"
		case "DIRECT":
			result["outbound"] = "direct"
		case "PROXY":
			i, exists := index[proxy]
			if !exists {
				return nil, errs.Invalidf("undefined routing outbound")
			}
			result["outbound"] = fmt.Sprintf("out-%d", i)
		default:
			return nil, errs.Invalidf("invalid routing action")
		}
		return result, nil
	}
	for _, policy := range req.Policies {
		proxy := ""
		if len(policy.ProxyNames) > 0 {
			proxy = policy.ProxyNames[0]
		}
		if len(policy.DomainNames) > 0 || len(policy.IPRanges) > 0 {
			rule, err := target(policy.Action, proxy)
			if err != nil {
				return nil, err
			}
			if len(policy.DomainNames) > 0 {
				rule["domain_suffix"] = policy.DomainNames
			}
			if len(policy.IPRanges) > 0 {
				rule["ip_cidr"] = policy.IPRanges
			}
			rules = append(rules, rule)
		}
		tags := []string{}
		for _, url := range policy.GeoURLs {
			path := req.GeoPaths[url]
			if path == "" {
				continue
			}
			tag := "geo-" + strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
			if !seen[tag] {
				seen[tag] = true
				ruleSets = append(ruleSets, configObject{"type": "local", "tag": tag, "format": "source", "path": path})
			}
			tags = append(tags, tag)
		}
		if len(tags) > 0 {
			rule, err := target(policy.Action, proxy)
			if err != nil {
				return nil, err
			}
			rule["rule_set"] = tags
			rules = append(rules, rule)
		}
	}
	action := "PROXY"
	switch req.Final {
	case "direct":
		action = "DIRECT"
	case "block":
		action = "REJECT"
	}
	final, err := target(action, req.Final)
	if err != nil {
		return nil, err
	}
	rules = append(rules, final)
	route := configObject{"rules": rules, "final": "direct"}
	if len(ruleSets) > 0 {
		route["rule_set"] = ruleSets
	}
	result := configObject{"log": configObject{"level": "warn"}, "inbounds": inbounds, "outbounds": outbounds, "route": route}
	if len(endpoints) > 0 {
		result["endpoints"] = endpoints
	}
	return result, nil
}

func init() {
	Commands["outbound-build-config"] = func(raw json.RawMessage) (any, error) {
		var req ConfigRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return BuildConfig(req)
	}
}
