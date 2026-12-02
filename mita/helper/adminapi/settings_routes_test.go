package adminapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
		ReloadMieru: func() (bool, string, error) {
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
	if code, _ := call("{\"routing_final\":\"direct\"}"); code != 200 || forwarded != 1 {
		t.Fatal("routing coordinator was bypassed")
	}
}
