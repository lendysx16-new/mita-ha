package adminapi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mita/helper/outbound"
	"mita/helper/py"
)

func TestRoutingControllerConfig(t *testing.T) {
	root := t.TempDir()
	router := NewRoutingController(root)
	router.Available = true
	var cfg object
	if err := json.Unmarshal([]byte("{\"router_password\":\"test\",\"outbounds\":[{\"name\":\"NL\",\"port\":1081,\"password\":\"internal\",\"outbound\":{\"type\":\"trojan\",\"server\":\"nl.example\",\"server_port\":443,\"password\":\"remote\"}}],\"routing_final\":\"NL\"}"), &cfg); err != nil {
		t.Fatal(err)
	}
	raw, err := router.Config(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var generated struct {
		Inbounds []object
		Route    struct {
			Rules []object
		}
	}
	if json.Unmarshal(raw, &generated) != nil || len(generated.Inbounds) != 2 || stringValue(generated.Inbounds[0]["tag"]) != "router" {
		t.Fatal("local listeners were not generated")
	}
	cfg["routing_final"] = py.Marshal("missing")
	if _, err := router.Config(cfg); err == nil {
		t.Fatal("undefined final outbound accepted")
	}
	cfg = object{}
	if raw, err := router.Config(cfg); err != nil || len(raw) != 0 {
		t.Fatal("inactive routing still started a proxy")
	}
	if err := os.WriteFile(filepath.Join(root, "mita-applied-outbounds.json"), []byte("{\"router\":true,\"egress\":\"old\"}"), 0600); err != nil {
		t.Fatal(err)
	}
	if raw, err := router.Config(cfg); err != nil || len(raw) == 0 {
		t.Fatal("router was removed before Mieru restart")
	}
}

func TestAlertMessage(t *testing.T) {
	label := "NL → Provider (nl.example:443)"
	message := alertMessage(outbound.Alert{Name: "NL", Down: true, Reason: "primary: failed; fallback: timeout"}, label, true)
	if !strings.Contains(message, "Google") || !strings.Contains(message, "Cloudflare") || !strings.Contains(message, "nl\\.example") {
		t.Fatal("Telegram formatting or fallback reason lost")
	}
}

func TestRestoreMissingGeo(t *testing.T) {
	root := t.TempDir()
	c := NewRoutingController(root)
	c.Available = true
	name := "0123456789abcdef0123456789abcdef.json"
	url := "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/sing/geo/geosite/youtube.json"
	cfg := object{"egress": json.RawMessage(`{"rules":[{"geoUrls":["` + url + `"],"action":"REJECT"}]}`), "geo_snapshots": json.RawMessage(`{"` + url + `":{"file":"` + name + `","source":"json","sha256":"same"}}`)}
	if _, err := c.Config(cfg); err == nil || !strings.Contains(err.Error(), "required Geo") {
		t.Fatal("missing rule silently dropped", err)
	}
	dir := filepath.Join(root, "geo-cache", "rules")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	raw, err := c.Config(cfg)
	if err != nil || !strings.Contains(string(raw), name) {
		t.Fatal("restored rule missing", err)
	}
}
