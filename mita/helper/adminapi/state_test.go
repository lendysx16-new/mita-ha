package adminapi

import (
	"encoding/json"
	"testing"
)

func TestPublicSettings(t *testing.T) {
	t.Setenv("MITA_MIERU_LISTEN_PORTS", "2022,443,2022")
	var settings object
	if err := json.Unmarshal([]byte("{\"inbound_secret\":\"hidden\",\"router_password\":\"hidden\",\"hysteria2_auth_secret\":\"hidden\",\"hysteria2_stats_secret\":\"hidden\",\"outbounds\":[{\"name\":\"NL\",\"port\":1081,\"password\":\"internal\",\"outbound\":{\"type\":\"trojan\"},\"subscription\":{\"url\":\"https://provider.example\",\"headers\":\"Authorization: secret\",\"selector\":\"private\",\"server_name\":\"NL\",\"refresh\":false}}],\"geo_snapshots\":{\"source\":{\"domains\":[\"example.com\",\"example.org\"],\"ip_ranges\":3}}}"), &settings); err != nil {
		t.Fatal(err)
	}
	public, err := PublicSettings(settings)
	if err != nil {
		t.Fatal(err)
	}
	if string(public["mieru_listen_ports"]) != "[2022,443]" {
		t.Fatalf("unexpected Mieru ports: %s", public["mieru_listen_ports"])
	}
	for _, key := range []string{"inbound_secret", "router_password", "hysteria2_auth_secret", "hysteria2_stats_secret"} {
		if _, ok := public[key]; ok {
			t.Fatal("internal credential exposed")
		}
	}
	var entries []object
	if json.Unmarshal(public["outbounds"], &entries) != nil || len(entries) != 1 || entries[0]["password"] != nil {
		t.Fatal("outbound projection changed")
	}
	var binding object
	if json.Unmarshal(entries[0]["subscription"], &binding) != nil || binding["url"] != nil || binding["headers"] != nil || binding["selector"] != nil || string(binding["refresh"]) != "false" {
		t.Fatal("subscription metadata projection changed")
	}
	var geo map[string]object
	if json.Unmarshal(public["geo_snapshots"], &geo) != nil || string(geo["source"]["domains"]) != "2" || string(geo["source"]["ip_ranges"]) != "3" {
		t.Fatal("Geo count projection changed")
	}
	if string(public["routing_final"]) != "\"direct\"" || string(public["postgres_outbound"]) != "\"\"" {
		t.Fatal("routing defaults changed")
	}
}
