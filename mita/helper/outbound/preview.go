package outbound

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"mita/helper/errs"
	"mita/helper/py"
)

const maxSubscriptionServers = 512
const maxGroupLinks = 8192

func ignoredType(kind string) bool {
	switch kind {
	case "selector", "urltest", "fallback", "direct", "block", "dns":
		return true
	}
	return false
}

func displayName(name string, limit int) string {
	name = strings.Map(func(r rune) rune {
		if py.IsPrintable(r) || r == '\u200c' || r == '\u200d' {
			return r
		}
		return ' '
	}, name)
	value := []rune(strings.Join(strings.FieldsFunc(name, py.IsSpace), " "))
	if len(value) > limit {
		value = value[:limit]
	}
	return py.Strip(string(value))
}

func ParseOutbound(raw json.RawMessage) (object, string, error) {
	name := ""
	if py.IsString(raw) {
		value := py.Strip(text(raw))
		if py.Len(value) > 64*1024 {
			return nil, "", errs.Invalidf("the outbound configuration is too large")
		}
		if strings.HasPrefix(value, "{") {
			raw = json.RawMessage(value)
			if !json.Valid(raw) {
				return nil, "", errs.Invalidf("the outbound JSON is not valid")
			}
		} else if IsAWGConfig(value) {
			out, suggested, err := ParseAWGConfig(value)
			if err != nil {
				return nil, "", err
			}
			raw, name = py.Marshal(out), suggested
		} else {
			out, suggested, err := ParseShareLink(value)
			if err != nil {
				return nil, "", err
			}
			raw, name = py.Marshal(out), suggested
		}
	}
	out := asObject(raw)
	if out == nil {
		return nil, "", errs.Invalidf("provide a share link or one sing-box outbound JSON object")
	}
	delete(out, "tag")
	if kind := text(out["type"]); kind == "awg" || kind == "amneziawg" {
		out["type"] = py.Marshal("awg")
		if _, ok := out["useIntegratedTun"]; !ok {
			out["useIntegratedTun"] = py.Marshal(false)
		}
	}
	value, err := py.ParseValue(py.Marshal(out))
	if err != nil {
		return nil, "", errs.Invalidf("the outbound JSON is not valid")
	}
	if err := Validate(out, len(py.DumpsSorted(value))); err != nil {
		return nil, "", err
	}
	if text(out["type"]) == "awg" {
		if err := validateAWG(out); err != nil {
			return nil, "", err
		}
	}
	return out, name, nil
}

func xrayEntries(profiles []json.RawMessage) ([]json.RawMessage, error) {
	entries := []json.RawMessage{}
	for _, raw := range profiles {
		profile := asObject(raw)
		if py.Kind(profile["outbounds"]) != '[' {
			entries = append(entries, raw)
			continue
		}
		name := text(pick(profile["remarks"], profile["remark"]))
		proxies := []json.RawMessage{}
		for _, raw := range asList(profile["outbounds"]) {
			switch text(asObject(raw)["protocol"]) {
			case "freedom", "blackhole", "dns":
			default:
				proxies = append(proxies, raw)
			}
		}
		for _, raw := range proxies {
			proxy := asObject(raw)
			tag := text(proxy["tag"])
			label := firstNonempty(name, tag)
			if name != "" && tag != "" && len(proxies) > 1 {
				label = name + " · " + tag
			}
			out, err := XrayOutbounds(proxy)
			if err != nil || len(out) == 0 {
				entries = append(entries, json.RawMessage("null"))
			} else {
				for i, entry := range out {
					entry["tag"] = label
					if len(out) > 1 {
						server, _ := entry["server"].(json.RawMessage)
						entry["tag"] = fmt.Sprintf("%s · %d", firstNonempty(label, text(server)), i+1)
					}
					entries = append(entries, py.Marshal(entry))
					if len(entries) > maxSubscriptionServers {
						return nil, errs.Invalidf("subscription exceeds the limit of 512 servers or groups")
					}
				}
			}
			if len(entries) > maxSubscriptionServers {
				return nil, errs.Invalidf("subscription exceeds the limit of 512 servers or groups")
			}
		}
	}
	return entries, nil
}

type ServerPreview struct {
	Name     string `json:"name"`
	Selector string `json:"selector"`
	Groups   []int  `json:"groups"`
	Config   object `json:"config"`
}

type Preview struct {
	Servers []ServerPreview `json:"servers"`
	Groups  []string        `json:"groups"`
	Skipped int             `json:"skipped"`
}

func ParseSubscription(source string, decoded json.RawMessage) (Preview, error) {
	result := Preview{Servers: []ServerPreview{}, Groups: []string{}}
	source = py.Strip(source)
	value := decoded
	if len(value) == 0 || string(value) == "null" {
		if json.Valid([]byte(source)) {
			value = json.RawMessage(source)
		}
	}
	profile := asObject(value)
	_, clash := profile["proxies"]
	profiles := []json.RawMessage{value}
	if py.Kind(value) == '[' {
		profiles = asList(value)
	}
	isXray := false
	if !clash {
		for _, raw := range profiles {
			for _, proxy := range asList(asObject(raw)["outbounds"]) {
				if _, exists := asObject(proxy)["protocol"]; exists {
					isXray = true
				}
			}
		}
	}
	entries, groups := []json.RawMessage{}, []json.RawMessage{}
	switch {
	case isXray:
		if len(profiles) > maxSubscriptionServers {
			return result, errs.Invalidf("subscription exceeds the limit of 512 profiles")
		}
		var err error
		entries, err = xrayEntries(profiles)
		if err != nil {
			return result, err
		}
	case clash:
		if py.Kind(profile["proxies"]) != '[' {
			return result, errs.Invalidf("subscription must contain a server list")
		}
		entries = asList(profile["proxies"])
		if raw, ok := profile["proxy-groups"]; ok {
			if py.Kind(raw) != '[' {
				return result, errs.Invalidf("subscription must contain a server list")
			}
			groups = asList(raw)
		}
	case profile != nil:
		if raw, ok := profile["outbounds"]; ok && py.Kind(raw) != '[' {
			return result, errs.Invalidf("subscription must contain a server list")
		}
		entries = asList(profile["outbounds"])
		for _, raw := range entries {
			switch text(asObject(raw)["type"]) {
			case "selector", "urltest", "fallback":
				groups = append(groups, raw)
			}
		}
		entries = append(entries, asList(profile["endpoints"])...)
	case py.Kind(value) == '[':
		entries = asList(value)
	default:
		if !strings.Contains(source, "://") {
			var err error
			source, err = decodeLinkBase64(source)
			if err != nil {
				return result, errs.Invalidf("unsupported subscription format")
			}
		}
		for _, line := range strings.Split(strings.ReplaceAll(source, "\r\n", "\n"), "\n") {
			entries = append(entries, py.Marshal(line))
		}
	}
	if len(entries) > maxSubscriptionServers || len(groups) > maxSubscriptionServers {
		return result, errs.Invalidf("subscription exceeds the limit of 512 servers or groups")
	}
	members := map[string]map[string]bool{}
	groupNames := []string{}
	for _, raw := range groups {
		group := asObject(raw)
		labelKey, childKey := "tag", "outbounds"
		if clash {
			labelKey, childKey = "name", "proxies"
		}
		label := text(group[labelKey])
		if label == "" || py.Kind(group[childKey]) != '[' {
			continue
		}
		if _, exists := members[label]; !exists {
			groupNames = append(groupNames, label)
		}
		children := map[string]bool{}
		for i, child := range asList(group[childKey]) {
			if i >= maxSubscriptionServers {
				break
			}
			if py.IsString(child) {
				children[text(child)] = true
			}
		}
		members[label] = children
	}
	links := 0
	for _, children := range members {
		links += len(children)
	}
	if links > maxGroupLinks {
		return result, errs.Invalidf("subscription contains too many group links")
	}
	groupServers := []map[string]bool{}
	for _, group := range groupNames {
		expanded := map[string]bool{}
		pending := []string{group}
		for len(pending) > 0 {
			name := pending[len(pending)-1]
			pending = pending[:len(pending)-1]
			if expanded[name] {
				continue
			}
			expanded[name] = true
			for child := range members[name] {
				pending = append(pending, child)
			}
		}
		groupServers = append(groupServers, expanded)
		label := displayName(group, 160)
		if label == "" {
			runes := []rune(group)
			label = string(runes[:min(len(runes), 160)])
		}
		result.Groups = append(result.Groups, label)
	}
	for _, raw := range entries {
		entry := asObject(raw)
		if ignoredType(text(entry["type"])) {
			continue
		}
		if py.IsString(raw) {
			line := py.Strip(text(raw))
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
		}
		var out object
		var name string
		var err error
		if clash {
			name = text(entry["name"])
			var converted configObject
			converted, err = ClashOutbound(entry)
			if err == nil {
				out, _, err = ParseOutbound(py.Marshal(converted))
			}
		} else {
			out, name, err = ParseOutbound(raw)
			if entry != nil {
				name = text(entry["tag"])
			}
		}
		if err != nil || validateLocalFiles(py.Marshal(out)) != nil {
			result.Skipped++
			continue
		}
		fallback := firstNonempty(text(out["server"]), text(out["type"]))
		if py.Strip(name) == "" {
			name = fallback
		}
		hash := sha256.Sum256(py.DumpsSorted([]py.Value{name, text(out["type"])}))
		server := ServerPreview{Name: firstNonempty(displayName(name, 160), fallback), Selector: hex.EncodeToString(hash[:]), Groups: []int{}, Config: out}
		for i, children := range groupServers {
			if children[name] {
				server.Groups = append(server.Groups, i)
			}
		}
		result.Servers = append(result.Servers, server)
	}
	if len(result.Servers) == 0 {
		return result, errs.Invalidf("subscription contains no supported concrete servers")
	}
	return result, nil
}

func init() {
	Commands["outbound-parse"] = func(raw json.RawMessage) (any, error) {
		var req struct{ Value json.RawMessage }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		out, name, err := ParseOutbound(req.Value)
		return configObject{"outbound": out, "name": name}, err
	}
	Commands["subscription-parse"] = func(raw json.RawMessage) (any, error) {
		var req struct {
			Text    string
			Decoded json.RawMessage
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return ParseSubscription(req.Text, req.Decoded)
	}
}
