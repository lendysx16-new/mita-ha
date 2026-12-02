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

func TestNativeNotifications(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MITA_TELEGRAM_ENABLED", "false")
	t.Setenv("MITA_TELEGRAM_BOT_TOKEN", "")
	t.Setenv("MITA_TELEGRAM_CHAT_IDS", "")
	t.Setenv("MITA_TELEGRAM_CHAT_ID", "")
	if err := os.WriteFile(filepath.Join(root, "settings.json"), []byte("{\"outbounds\":[{\"name\":\"NL\",\"port\":1081,\"password\":\"internal\"}]}"), 0600); err != nil {
		t.Fatal(err)
	}
	s := &Server{Username: "admin", Password: "admin-test-password-123456", IPs: []string{"127.0.0.1"}, DataDir: root}
	call := func(method, path, body string, auth bool) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Content-Type", "application/json")
		if auth {
			req.SetBasicAuth(s.Username, s.Password)
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		var data map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &data); err != nil {
			t.Fatal(err)
		}
		return rec.Code, data
	}
	if status, _ := call(http.MethodGet, "/api/notifications", "", false); status != 401 {
		t.Fatal("notification API bypassed authorization")
	}
	if status, data := call(http.MethodPut, "/api/notifications", "{\"enabled\":true,\"bot_token\":\"123:token\",\"chat_ids\":[\"-1001\",\"-1001\"],\"outbound\":\"NL\"}", true); status != 200 || data["has_bot_token"] != true || data["bot_token"] != nil || len(data["chat_ids"].([]any)) != 1 {
		t.Fatalf("unexpected Telegram update: status=%d", status)
	}
	for _, body := range []string{"{\"enabled\":\"false\"}", "{\"outbound\":\"missing\"}", "{\"chat_ids\":\"-1001\"}"} {
		if status, _ := call(http.MethodPut, "/api/notifications", body, true); status != 400 {
			t.Fatal("invalid notification settings accepted")
		}
	}
	if status, data := call(http.MethodPut, "/api/notifications/smtp", "{\"username\":\"mita\",\"password\":\"secret\",\"port\":\"465\",\"security\":\"tls\"}", true); status != 200 || data["has_password"] != true || data["password"] != nil || data["port"] != float64(465) {
		t.Fatalf("unexpected SMTP update: status=%d", status)
	}
	if status, data := call(http.MethodPut, "/api/notifications/smtp", "{\"username\":\"\"}", true); status != 200 || data["has_password"] != false {
		t.Fatal("cleared username retained password")
	}
	if status, data := call(http.MethodGet, "/api/notifications", "", true); status != 200 || data["enabled"] != true || data["outbound"] != "NL" {
		t.Fatal("SMTP update overwrote Telegram settings")
	}
}
