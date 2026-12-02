package outbound

import (
	"encoding/json"
	"testing"
	"time"

	"mita/helper/py"
)

func decodeObject(t *testing.T, data string) object {
	t.Helper()
	var result object
	if err := json.Unmarshal([]byte(data), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestClashImport(t *testing.T) {
	proxy := decodeObject(t, "{\"type\":\"vless\",\"server\":\"edge.example\",\"port\":\"443\",\"uuid\":\"example\",\"reality-opts\":{\"public-key\":\"key\",\"support-x25519mlkem768\":false},\"network\":\"xhttp\",\"xhttp-opts\":{\"path\":\"/x\",\"no-grpc-header\":true}}")
	out, err := ClashOutbound(proxy)
	if err != nil {
		t.Fatal(err)
	}
	raw := py.Marshal(out)
	result := asObject(raw)
	if string(result["server_port"]) != "443" {
		t.Fatal("port not normalized")
	}
	if string(asObject(asObject(result["tls"])["reality"])["support_x25519mlkem768"]) != "false" {
		t.Fatal("REALITY flag not preserved")
	}
	if string(asObject(result["transport"])["no_grpc_header"]) != "true" {
		t.Fatal("XHTTP option not preserved")
	}
	if err := Validate(result, len(raw)); err != nil {
		t.Fatal(err)
	}
}

func TestXrayImport(t *testing.T) {
	proxy := decodeObject(t, "{\"protocol\":\"vless\",\"settings\":{\"vnext\":[{\"address\":\"edge.example\",\"port\":443,\"users\":[{\"id\":\"example\",\"encryption\":\"none\"}]}]},\"streamSettings\":{\"network\":\"xhttp\",\"security\":\"reality\",\"realitySettings\":{\"publicKey\":\"key\"},\"xhttpSettings\":{\"path\":\"/x\",\"extra\":{\"noGRPCHeader\":true}}}}")
	out, err := XrayOutbounds(proxy)
	if err != nil || len(out) != 1 {
		t.Fatalf("unexpected import: %v", err)
	}
	result := asObject(py.Marshal(out[0]))
	if string(asObject(result["transport"])["no_grpc_header"]) != "true" || len(result["encryption"]) != 0 {
		t.Fatal("XHTTP or encryption options changed")
	}
	proxy["proxySettings"] = py.Marshal(map[string]string{"tag": "other"})
	if _, err := XrayOutbounds(proxy); err == nil {
		t.Fatal("chained Xray outbound accepted")
	}
	if err := validateLocalFiles(json.RawMessage("{\"tls\":{\"certificate_path\":\"/data/users.json\"}}")); err == nil {
		t.Fatal("local file reference accepted")
	}
}

func TestRefreshPlanAndRollback(t *testing.T) {
	previous := decodeObject(t, "{\"outbounds\":[{\"name\":\"NL\",\"port\":1081,\"password\":\"old\",\"outbound\":{\"server\":\"old.example\"},\"subscription\":{\"selector\":\"test\",\"server_name\":\"old\"}}]}")
	entry := asList(previous["outbounds"])[0]
	server := decodeObject(t, "{\"selector\":\"test\",\"name\":\"new\",\"config\":{\"server\":\"new.example\"}}")
	results := map[string]RefreshResult{"NL": {Entry: entry, Server: server}}
	plan := PlanRefresh(previous, results, "2026-12-01T10:00:00Z")
	updated := asObject(asList(plan.Settings["outbounds"])[0])
	if !plan.Changed || text(updated["password"]) != "old" || text(asObject(updated["outbound"])["server"]) != "new.example" {
		t.Fatal("refresh did not preserve local assignment")
	}
	rolled := RollbackRefresh(plan.Settings, previous)
	restored := asObject(asList(rolled["outbounds"])[0])
	if text(asObject(restored["outbound"])["server"]) != "old.example" || text(asObject(restored["subscription"])["error"]) == "" {
		t.Fatal("rollback failed")
	}
	stale := decodeObject(t, "{\"name\":\"NL\"}")
	if PlanRefresh(previous, map[string]RefreshResult{"NL": {Entry: py.Marshal(stale), Server: server}}, "").Changed {
		t.Fatal("stale refresh overwrote current state")
	}
}

func TestRefreshDue(t *testing.T) {
	binding := decodeObject(t, "{\"server_name\":\"NL\",\"checked_at\":\"2026-12-01T10:00:00Z\"}")
	now := float64(time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC).Unix())
	if RefreshDue(binding, now) {
		t.Fatal("refreshed too early")
	}
	binding["error"] = py.Marshal("failed")
	if !RefreshDue(binding, now) {
		t.Fatal("failed refresh not retried")
	}
	binding["refresh"] = py.Marshal(false)
	if RefreshDue(binding, now) {
		t.Fatal("disabled refresh scheduled")
	}
}
