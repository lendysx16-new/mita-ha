package adminapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNativeUserMutations(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MITA_MIERU_LISTEN_PORTS", "2022")
	for file, data := range map[string]string{
		"settings.json": "{\"subscription_base_url\":\"https://vpn.example/\"}",
		"users.json":    "[{\"username\":\"alice\",\"password\":\"old\",\"token\":\"old-token\",\"legacy_enabled\":true,\"devices\":[]}]",
	} {
		if err := os.WriteFile(filepath.Join(root, file), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	reloads := 0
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
	}
	call := func(method, path, body string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:12345"
		req.SetBasicAuth(s.Username, s.Password)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		var data map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &data); err != nil {
			t.Fatal(err)
		}
		return rec.Code, data
	}
	if status, data := call(http.MethodPost, "/api/users/alice/rotate-token", "{}"); status != 200 || data["user"].(map[string]any)["subscription_url"] == "https://vpn.example/sub/old-token" || reloads != 0 {
		t.Fatal("token rotation did not update only the subscription")
	}
	if status, _ := call(http.MethodPost, "/api/users", "{\"username\":\"bob\",\"password\":\"secret\"}"); status != 201 || reloads != 1 {
		t.Fatal("creation did not reload Mieru")
	}
	reject = true
	if status, _ := call(http.MethodPost, "/api/users/bob/password", "{\"password\":\"new\"}"); status != 503 || reloads != 3 {
		t.Fatal("reload failure did not roll back")
	}
	users, err := loadUsers(root)
	if err != nil || len(users) != 2 || stringValue(users[1]["password"]) != "secret" {
		t.Fatal("old user password not restored")
	}
	config, err := os.ReadFile(filepath.Join(root, "mita-server.json"))
	if err != nil || strings.Contains(string(config), "\"new\"") || !strings.Contains(string(config), "\"secret\"") {
		t.Fatal("old Mieru configuration not restored")
	}
	if status, _ := call(http.MethodDelete, "/api/users/bob", "{}"); status != 200 || reloads != 4 {
		t.Fatal("user deletion did not reload Mieru")
	}
	if status, _ := call(http.MethodDelete, "/api/users/alice", "{}"); status != 400 {
		t.Fatal("last user deleted")
	}
}
