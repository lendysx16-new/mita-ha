package adminapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mita/helper/outbound"
	"mita/helper/py"
	"mita/helper/store"
)

func TestNativeReadRoutes(t *testing.T) {
	root := t.TempDir()
	statusDir := t.TempDir()
	now := time.Now().Unix()
	doc := "trojan://secret@a.example:443#selected"
	preview, err := outbound.ParseDocument(doc)
	if err != nil {
		t.Fatal(err)
	}
	write := func(path string, value any) {
		t.Helper()
		if err := os.WriteFile(path, py.Marshal(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, "users.json"), []object{{
		"username": py.Marshal("alice"),
		"devices":  py.Marshal([]map[string]string{{"id": "0123456789abcdef", "mita_username": "dev_a", "model": "Phone"}}),
	}})
	write(filepath.Join(root, "settings.json"), map[string]any{"outbounds": []map[string]any{{
		"name": "NL", "outbound": preview.Servers[0].Config,
		"subscription": map[string]any{"url": "https://provider.example/sub", "headers": "X-Client: test", "selector": preview.Servers[0].Selector},
	}}})
	write(filepath.Join(root, "hysteria2-traffic.json"), map[string]any{"version": 3, "hours": map[string]any{
		"dev_a": map[int64][2]int64{now / 3600: {200, 300}},
	}})
	write(filepath.Join(statusDir, "backup.json"), map[string]any{"enabled": true, "connected": true, "backup_count": 3})
	s := &Server{
		Username: "admin", Password: "admin-test-password-123456", IPs: []string{"127.0.0.1"}, DataDir: root, DBStatusDir: statusDir,
		MitaCommand: func(_ context.Context, args ...string) ([]byte, error) {
			if len(args) == 4 && args[3] == "dev_a" {
				return py.Marshal([][]int64{{now / 3600 * 3600000, 3600000, 100, 50}}), nil
			}
			if len(args) == 2 {
				return []byte("User  LastActive\n"), nil
			}
			return nil, errors.New("unexpected command")
		},
		FetchSubscription: func(source string, headers map[string]string) (string, error) {
			if source != "https://provider.example/sub" || headers["x-client"] != "test" {
				t.Fatal("saved subscription source changed")
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			lease, err := store.LockDirectory(ctx, root, true)
			if err != nil {
				t.Fatal("subscription download held the state lock")
			}
			lease.Close()
			return doc, nil
		},
	}
	call := func(method, path, body string) (int, map[string]any) {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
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
	if status, data := call(http.MethodGet, "/api/traffic", ""); status != 200 || len(data["users"].([]any)) != 1 {
		t.Fatal("traffic view unavailable")
	}
	if status, data := call(http.MethodGet, "/api/users/alice/devices/0123456789abcdef/traffic", ""); status != 200 || len(data["buckets"].([]any)) != 1 {
		t.Fatal("device history unavailable")
	} else {
		row := data["buckets"].([]any)[0].(map[string]any)
		if row["down"] != float64(300) || row["up"] != float64(350) {
			t.Fatal("protocol counters not merged")
		}
	}
	if status, _ := call(http.MethodGet, "/api/users/missing/traffic", ""); status != 404 {
		t.Fatal("unknown user accepted")
	}
	if status, data := call(http.MethodPost, "/api/outbounds/NL/subscription", "{}"); status != 200 || data["active_index"] != float64(0) {
		t.Fatal("active subscription selection lost")
	}
	if status, data := call(http.MethodPost, "/api/outbounds/NL/subscription/source", "{}"); status != 200 || data["headers"] != "X-Client: test" {
		t.Fatal("saved subscription headers lost")
	}
	if status, data := call(http.MethodGet, "/api/backup-status", ""); status != 200 || data["status"].(map[string]any)["backup_count"] != float64(3) {
		t.Fatal("backup worker status unavailable")
	}
	if status, data := call(http.MethodGet, "/api/log-db-status", ""); status != 200 || data["status"].(map[string]any)["enabled"] != false {
		t.Fatal("missing log status defaults changed")
	}
}
