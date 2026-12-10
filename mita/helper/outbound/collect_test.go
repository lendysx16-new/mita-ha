package outbound

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestCollectRefresh(t *testing.T) {
	doc := "trojan://secret@a.example:443#selected"
	preview, err := ParseDocument(doc)
	if err != nil {
		t.Fatal(err)
	}
	entry := func(name string, refresh bool) json.RawMessage {
		raw, err := json.Marshal(map[string]any{
			"name": name, "outbound": preview.Servers[0].Config,
			"subscription": map[string]any{
				"url": "https://provider.example/sub", "headers": "X-Client: test",
				"selector": preview.Servers[0].Selector, "refresh": refresh,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	calls := 0
	results, err := CollectRefresh([]json.RawMessage{entry("a", true), entry("b", true), entry("c", false)}, 1800000000,
		func(url string, headers map[string]string) (string, error) {
			calls++
			if url != "https://provider.example/sub" || headers["x-client"] != "test" {
				t.Fatal("subscription source changed")
			}
			return doc, nil
		})
	if err != nil || calls != 1 || len(results) != 2 || results["a"].Server == nil || results["b"].Server == nil {
		t.Fatalf("unexpected refresh result: calls=%d, results=%d, err=%v", calls, len(results), err)
	}
	results, err = CollectRefresh([]json.RawMessage{entry("a", true)}, 1800000000, func(string, map[string]string) (string, error) {
		return "", errors.New("https://user:secret@example.com/token Authorization: Bearer private")
	})
	if err != nil || results["a"].Error != "Could not load the subscription" {
		t.Fatal("unsafe subscription fetch error")
	}
}
