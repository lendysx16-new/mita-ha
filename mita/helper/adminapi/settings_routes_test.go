package adminapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mita/helper/connections"
	"mita/helper/geo"
	"mita/helper/store"
)

func TestNativeSettingsUpdate(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MITA_MIERU_LISTEN_PORTS", "2022")
	for name, data := range map[string]string{
		"settings.json": "{\"public_mieru_host\":\"vpn.example\",\"public_mieru_port\":2022,\"subscription_base_url\":\"https://vpn.example\",\"log_level\":\"INFO\",\"router_password\":\"hidden\"}",
		"users.json":    "[{\"username\":\"alice\",\"password\":\"secret\",\"devices\":[]}]",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	reloads, forwarded := 0, 0
	reject := false
	s := &Server{
		Username: "admin", Password: "admin-test-password-123456", IPs: []string{"127.0.0.1"}, DataDir: root,
		ReloadIngress: func() (bool, string, error) {
			reloads++
			if reject {
				reject = false
				return false, "reload rejected", nil
			}
			return true, "ok", nil
		},
		Backend: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			forwarded++
			body, err := readLimitedBody(r, 4*1024*1024)
			if err != nil || stringValue(body["routing_final"]) != "direct" {
				t.Fatal("routing request not preserved")
			}
			reply(w, 200, map[string]bool{"forwarded": true})
		}),
	}
	call := func(body string) (int, map[string]any) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:12345"
		r.SetBasicAuth(s.Username, s.Password)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		var data map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
			t.Fatal(err)
		}
		return w.Code, data
	}
	if code, data := call("{\"contact_email\":\"support@example.com\"}"); code != 200 || data["mita_reloaded"] != false || data["settings"].(map[string]any)["router_password"] != nil {
		t.Fatal("native settings update or redaction failed")
	}
	if reloads != 0 || forwarded != 0 {
		t.Fatal("unnecessary reload or forwarding")
	}
	if code, data := call("{\"log_level\":\"DEBUG\"}"); code != 200 || data["mita_reloaded"] != true || reloads != 1 {
		t.Fatal("log level change did not reload")
	}
	reject = true
	if code, _ := call("{\"log_level\":\"ERROR\"}"); code != 503 || reloads != 3 {
		t.Fatal("reload failure did not roll back")
	}
	raw, err := store.Read(filepath.Join(root, "settings.json"), nil, true)
	var current object
	if err != nil || json.Unmarshal(raw, &current) != nil || stringValue(current["log_level"]) != "DEBUG" {
		t.Fatal("settings were not restored")
	}
	raw, err = os.ReadFile(filepath.Join(root, "mita-server.json"))
	if err != nil || !strings.Contains(string(raw), "\"DEBUG\"") || strings.Contains(string(raw), "\"ERROR\"") {
		t.Fatal("old Mieru config was not restored")
	}
	if code, _ := call(`{"mieru_enabled":false}`); code != 400 || reloads != 3 {
		t.Fatal("empty selection must fail before reload")
	}
	before, err := os.ReadFile(filepath.Join(root, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	s.CheckIngressPorts = func(options connections.Options, newPublicPort bool) error {
		if !options.SudokuEnabled || options.SudokuPort != 8446 || newPublicPort {
			t.Fatal("incorrect port check")
		}
		return connections.PortConflicts{{Protocol: "sudoku", Network: "udp", Port: 8446, Message: "UDP 8446 is already in use on the server."}}
	}
	for _, routing := range []*RoutingController{nil, NewRoutingController(root)} {
		s.Routing = routing
		code, response := call(`{"sudoku_enabled":true,"sudoku_port":8446}`)
		conflicts, _ := response["port_conflicts"].([]any)
		if code != http.StatusConflict || len(conflicts) != 1 || conflicts[0].(map[string]any)["protocol"] != "sudoku" || reloads != 3 {
			t.Fatal("port conflict did not prevent a reload", code)
		}
		after, err := os.ReadFile(filepath.Join(root, "settings.json"))
		if err != nil || string(after) != string(before) {
			t.Fatal("port conflict changed persisted settings", err)
		}
	}
	s.Routing = nil
	s.CheckIngressPorts = nil
	code, result := call(`{"mieru_enabled":false,"sudoku_enabled":true,"hysteria2_sni":"ignored.example"}`)
	public, ok := result["settings"].(map[string]any)
	if code != 200 || !ok || public["mieru_enabled"] != false || public["sudoku_enabled"] != true ||
		public["hysteria2_sni"] != "vpn.example" || public["inbound_secret"] != nil || reloads != 4 {
		t.Fatal("protocol update failed or exposed credentials")
	}
	if code, _ := call("{\"routing_final\":\"direct\"}"); code != 200 || forwarded != 1 {
		t.Fatal("routing coordinator was bypassed")
	}
}

func TestGeoSaveRetriesOneConcurrentChange(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "settings.json")
	write := func(category string) error {
		data := `{"public_mieru_host":"vpn.example","public_mieru_port":2022,"subscription_base_url":"https://vpn.example","egress":{"rules":[{"action":"DIRECT","geoUrls":["` + geo.CategoryURL("geosite", category) + `"]}]}}`
		return store.Write(path, []byte(data))
	}
	if err := write("first"); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		lease, err := store.LockDirectory(ctx, root, true)
		if err != nil {
			t.Error("network request held state lock")
			w.WriteHeader(500)
			return
		}
		defer lease.Close()
		switch requests.Add(1) {
		case 1:
			err = write("second")
		case 2:
			err = write("third")
		default:
			t.Error("unbounded retry")
		}
		if err != nil {
			t.Error(err)
		}
		_, _ = w.Write([]byte(`{"version":2,"rules":[{"domain":["example.org"]}]}`))
	}))
	defer origin.Close()
	t.Setenv("MITA_HELPER_TEST_GEO_ORIGIN", origin.URL)
	s := Server{DataDir: root, Routing: NewRoutingController(root)}
	w := httptest.NewRecorder()
	s.updateRoutingSettings(w, httptest.NewRequest("PUT", "/api/settings", nil), object{"geo_sources": json.RawMessage("{}")})
	if requests.Load() != 2 || !strings.Contains(w.Body.String(), "a Geo list changed") {
		t.Fatalf("requests=%d response=%s", requests.Load(), w.Body.String())
	}
}
