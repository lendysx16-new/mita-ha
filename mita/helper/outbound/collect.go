package outbound

import (
	"encoding/json"

	"mita/helper/errs"
	"mita/helper/py"
)

type sourceKey struct {
	URL     string
	Headers string
}

type refreshFetcher func(string, map[string]string) (string, error)

func CollectRefresh(entries []json.RawMessage, now float64, fetch refreshFetcher) (map[string]RefreshResult, error) {
	if len(entries) > 32 {
		return nil, errs.Invalidf("at most 32 outbounds are supported")
	}
	cache := map[sourceKey]object{}
	results := map[string]RefreshResult{}
	for _, raw := range entries {
		entry := asObject(raw)
		binding := asObject(entry["subscription"])
		if binding == nil || !RefreshDue(binding, now) {
			continue
		}
		name := text(entry["name"])
		source := sourceKey{URL: text(binding["url"]), Headers: text(binding["headers"])}
		result, found := cache[source]
		if !found {
			headers, err := ParseSubscriptionHeaders(source.Headers)
			if err == nil {
				var document string
				document, err = fetch(source.URL, headers)
				if err == nil {
					var preview Preview
					preview, err = ParseDocument(document)
					if err == nil {
						result = asObject(py.Marshal(preview))
					}
				}
			}
			cache[source] = result
		}
		next := RefreshResult{Entry: raw}
		if result == nil {
			next.Error = "Could not load the subscription"
		} else {
			server, err := SelectServer(result, binding, asObject(entry["outbound"]))
			if err != nil {
				next.Error = err.Error()
			} else {
				next.Server = server
			}
		}
		results[name] = next
	}
	return results, nil
}

func init() {
	Commands["subscription-refresh-collect"] = func(raw json.RawMessage) (any, error) {
		var req struct {
			Entries []json.RawMessage
			Now     float64
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		transport := subscriptionTransport()
		defer transport.CloseIdleConnections()
		return CollectRefresh(req.Entries, req.Now, func(url string, headers map[string]string) (string, error) {
			return FetchSubscription(url, headers, transport)
		})
	}
}
