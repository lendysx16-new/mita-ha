package adminapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"time"

	"mita/helper/errs"
	"mita/helper/outbound"
	"mita/helper/py"
	"mita/helper/store"
)

func (s *Server) subscription(w http.ResponseWriter, r *http.Request, match Match) {
	if syscall.Access("/usr/local/bin/awgm-box", 1) != nil && s.FetchSubscription == nil {
		fail(w, 404, "outbounds are only available in the Linux image")
		return
	}
	limit := int64(32768)
	if match.Name == "outbound_subscription_source" {
		limit = 1024
	}
	body, err := readLimitedBody(r, limit)
	if err != nil {
		nativeError(w, err, 503)
		return
	}
	var binding, current object
	if name, ok := match.Params["name"]; ok {
		name, err = url.PathUnescape(name)
		if err != nil {
			fail(w, 400, "invalid outbound name")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		lease, err := store.LockDirectory(ctx, s.DataDir, false)
		cancel()
		if err != nil {
			fail(w, 503, "state is busy")
			return
		}
		settings, err := loadObject(filepath.Join(s.DataDir, "settings.json"))
		lease.Close()
		if err != nil {
			nativeError(w, err, 503)
			return
		}
		var entries []object
		if raw := settings["outbounds"]; raw != nil && json.Unmarshal(raw, &entries) != nil {
			fail(w, 503, "invalid outbound settings")
			return
		}
		for _, entry := range entries {
			if stringValue(entry["name"]) == name {
				_ = json.Unmarshal(entry["subscription"], &binding)
				_ = json.Unmarshal(entry["outbound"], &current)
				break
			}
		}
		if len(binding) == 0 {
			fail(w, 404, "saved subscription not found")
			return
		}
		if match.Name == "outbound_subscription_source" {
			reply(w, 200, object{"url": getOr(binding, "url", ""), "headers": getOr(binding, "headers", "")})
			return
		}
		body = binding
	}
	source, ok := py.String(body["url"])
	if !ok {
		nativeError(w, errs.Invalidf("enter an HTTPS subscription URL"), 503)
		return
	}
	source = strings.TrimSpace(source)
	if _, err := outbound.SubscriptionURL(source); err != nil {
		nativeError(w, err, 503)
		return
	}
	headerText, ok := py.String(getOr(body, "headers", ""))
	if !ok {
		fail(w, 400, "subscription headers must be text up to 4096 characters")
		return
	}
	headers, err := outbound.ParseSubscriptionHeaders(headerText)
	if err != nil {
		nativeError(w, err, 503)
		return
	}
	fetch := s.FetchSubscription
	if fetch == nil {
		fetch = func(source string, headers map[string]string) (string, error) {
			raw, err := outbound.Commands["subscription-fetch"](py.Marshal(map[string]any{"url": source, "headers": headers}))
			if err != nil {
				return "", err
			}
			value, ok := raw.(string)
			if !ok {
				return "", errs.Invalidf("could not load the subscription")
			}
			return value, nil
		}
	}
	document, err := fetch(source, headers)
	if err != nil {
		nativeError(w, err, 503)
		return
	}
	preview, err := outbound.ParseDocument(document)
	if err != nil {
		nativeError(w, err, 503)
		return
	}
	if binding == nil {
		reply(w, 200, preview)
		return
	}
	var result object
	if json.Unmarshal(py.Marshal(preview), &result) != nil {
		fail(w, 503, "invalid subscription preview")
		return
	}
	result["active_index"] = json.RawMessage("null")
	selected, err := outbound.SelectServer(result, binding, current)
	if err == nil {
		var config any
		_ = json.Unmarshal(selected["config"], &config)
		for i, candidate := range preview.Servers {
			var value any
			_ = json.Unmarshal(py.Marshal(candidate.Config), &value)
			if candidate.Selector == stringValue(binding["selector"]) && reflect.DeepEqual(value, config) {
				result["active_index"] = py.Marshal(i)
				break
			}
		}
	}
	reply(w, 200, result)
}
