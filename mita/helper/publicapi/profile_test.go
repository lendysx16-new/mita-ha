package publicapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNativeProfileRegistration(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MITA_MIERU_LISTEN_PORTS", "2022")
	token := "abcdefghijklmnopqrstuv"
	users := filepath.Join(root, "users.json")
	for name, data := range map[string]string{
		"users.json":    "[{\"username\":\"alice\",\"password\":\"legacy-password\",\"token\":\"" + token + "\",\"legacy_enabled\":false,\"device_limit\":1,\"devices\":[]}]",
		"settings.json": "{\"public_mieru_host\":\"vpn.example\",\"public_mieru_port\":2022,\"subscription_base_url\":\"https://vpn.example\"}",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	reloads := 0
	reject := true
	s := &Server{DataDir: root, Users: users, WebDir: root, Clients: json.RawMessage("[]"),
		Reload: func() (bool, string, error) {
			reloads++
			if reject {
				reject = false
				return false, "reload rejected", nil
			}
			return true, "ok", nil
		},
	}
	call := func(hwid string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/sub/"+token+"?raw=1", nil)
		if hwid != "" {
			req.Header.Set("X-HWID", hwid)
			req.Header.Set("X-Device-Model", "Phone")
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		return rec
	}
	if rec := call(""); rec.Code != 404 || rec.Header().Get("x-hwid-not-supported") != "true" || reloads != 0 {
		t.Fatal("legacy access was not blocked")
	}
	if rec := call("0123456789ABCDEF"); rec.Code != 503 || reloads != 2 {
		t.Fatal("failed registration did not reload previous configuration")
	}
	var saved []struct{ Devices []map[string]string }
	raw, err := os.ReadFile(users)
	if err != nil || json.Unmarshal(raw, &saved) != nil || len(saved) != 1 || len(saved[0].Devices) != 0 {
		t.Fatal("failed registration changed the user state")
	}
	rec := call("0123456789ABCDEF")
	if rec.Code != 200 || reloads != 3 || !strings.Contains(rec.Body.String(), "Phone") || strings.Contains(rec.Body.String(), "legacy-password") {
		t.Fatal("new device did not receive a separate profile")
	}
	raw, err = os.ReadFile(users)
	if err != nil || json.Unmarshal(raw, &saved) != nil || len(saved[0].Devices) != 1 {
		t.Fatal("new device was not stored")
	}
	device := saved[0].Devices[0]
	if !strings.Contains(rec.Body.String(), device["mita_username"]) || !strings.Contains(rec.Body.String(), device["password"]) {
		t.Fatal("profile does not match registered credentials")
	}
	if next := call("0123456789ABCDEF"); next.Code != 200 || next.Body.String() != rec.Body.String() || reloads != 3 {
		t.Fatal("existing device was registered again")
	}
	if next := call("different-device"); next.Code != 404 || next.Header().Get("x-hwid-limit") != "true" || reloads != 3 {
		t.Fatal("device limit not enforced")
	}
}
