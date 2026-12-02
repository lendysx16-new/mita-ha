package outbound

import (
	"encoding/json"
	"strings"
	"testing"

	"mita/helper/py"
)

func TestOutboundMutationBinding(t *testing.T) {
	selector := strings.Repeat("a", 64)
	body := object{
		"name":   py.Marshal("NL"),
		"config": py.Marshal("trojan://secret@a.example:443#selected"),
		"subscription": py.Marshal(map[string]any{
			"url": "https://provider.example/sub", "headers": "X-Client: secret",
			"selector": selector, "server_name": "selected",
		}),
	}
	created, err := PlanMutation(MutationRequest{Action: "add", Body: body, Settings: object{}, Now: "initial"})
	if err != nil {
		t.Fatal(err)
	}
	port := string(created.Entry["port"])
	password := text(created.Entry["password"])
	if port != "1081" || password == "" {
		t.Fatal("local assignment missing")
	}
	update := object{
		"config":       created.Entry["outbound"],
		"subscription": py.Marshal(map[string]any{"stored": true, "refresh": false}),
	}
	updated, err := PlanMutation(MutationRequest{Action: "update", Name: "NL", Body: update, Settings: created.Settings, Now: "later"})
	if err != nil {
		t.Fatal(err)
	}
	binding := asObject(updated.Entry["subscription"])
	if text(binding["checked_at"]) != "initial" || string(binding["refresh"]) != "false" || text(binding["headers"]) != "X-Client: secret" {
		t.Fatal("refresh-only update changed existing source")
	}
	if string(updated.Entry["port"]) != port || text(updated.Entry["password"]) != password {
		t.Fatal("local assignment changed")
	}
	update["config"] = py.Marshal("trojan://other@b.example:443")
	update["subscription"] = py.Marshal(map[string]any{"stored": true, "selector": strings.Repeat("b", 64)})
	selected, err := PlanMutation(MutationRequest{Action: "update", Name: "NL", Body: update, Settings: updated.Settings, Now: "later"})
	if err != nil {
		t.Fatal(err)
	}
	binding = asObject(selected.Entry["subscription"])
	if text(binding["checked_at"]) != "later" || binding["server_name"] != nil || text(binding["url"]) != "https://provider.example/sub" {
		t.Fatal("selection update lost the source or retained the old label")
	}
	update["config"] = selected.Entry["outbound"]
	update["subscription"] = json.RawMessage("null")
	unbound, err := PlanMutation(MutationRequest{Action: "update", Name: "NL", Body: update, Settings: selected.Settings})
	if err != nil || unbound.Entry["subscription"] != nil {
		t.Fatal("explicit unbind failed")
	}
	deleted, err := PlanMutation(MutationRequest{Action: "delete", Name: "NL", Settings: unbound.Settings})
	if err != nil || string(deleted.Settings["outbounds"]) != "[]" {
		t.Fatal("outbound deletion failed")
	}
}

func TestSubscriptionBindingValidation(t *testing.T) {
	selector := strings.Repeat("a", 64)
	for _, input := range []map[string]any{
		{"url": "http://provider.example", "selector": selector},
		{"url": "https://provider.example", "selector": "bad"},
		{"url": "https://provider.example", "selector": selector, "headers": "Host: internal"},
		{"url": "https://provider.example", "selector": selector, "refresh": "false"},
		{"url": "https://provider.example", "selector": selector, "server_name": "invalid\nname"},
	} {
		if _, err := SubscriptionBinding(py.Marshal(input), "now"); err == nil {
			t.Fatal("invalid binding accepted")
		}
	}
}
