package hysteria

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"mita/helper/store"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func testState(t *testing.T, path, value string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(value), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestAuthAndSync(t *testing.T) {
	root := t.TempDir()
	settings := filepath.Join(root, "settings.json")
	users := filepath.Join(root, "users.json")
	config := filepath.Join(root, "config.json")
	generation := filepath.Join(root, "generation")
	testState(t, settings, "{\"hysteria2_enabled\":true,\"hysteria2_auth_secret\":\"auth-secret\",\"hysteria2_stats_secret\":\"stats-secret\",\"routing_final\":\"block\",\"router_password\":\"router-secret\"}")
	testState(t, users, "[{\"username\":\"alice\",\"password\":\"old\",\"allow_private_ip\":true,\"devices\":[{\"mita_username\":\"dev_a\",\"password\":\"device-password\"}]}]")
	testState(t, generation, "server-1")
	var kicks []string
	var kicksMu sync.Mutex
	stats := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		lease, err := store.LockDirectory(ctx, root, true)
		if err != nil {
			t.Error("Hysteria request held directory lock")
		} else {
			lease.Close()
		}
		if r.Header.Get("Authorization") != "stats-secret" {
			t.Error("stats secret not passed")
		}
		switch r.URL.Path {
		case "/traffic":
			_, _ = w.Write([]byte("{\"alice\":{\"tx\":100,\"rx\":200}}"))
		case "/kick":
			kicksMu.Lock()
			defer kicksMu.Unlock()
			if err := json.NewDecoder(r.Body).Decode(&kicks); err != nil {
				t.Error(err)
			}
			_, _ = w.Write([]byte("{}"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer stats.Close()
	s := Service{Root: root, ConfigPath: config, Generation: generation, StatsURL: stats.URL, Client: stats.Client()}
	ctx := context.Background()
	if err := s.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(config)
	if err != nil || !bytes.Contains(raw, []byte("router-secret")) || !bytes.Contains(raw, []byte("auth.id in")) {
		t.Fatal("router or ACL configuration missing")
	}
	info, err := os.Stat(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(config)
	if err != nil || !after.ModTime().Equal(info.ModTime()) {
		t.Fatal("unchanged config was rewritten")
	}
	auth := func(path, user, password string) (int, string) {
		t.Helper()
		encoded, err := json.Marshal([]string{user, password})
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(map[string]string{"auth": base64.RawURLEncoding.EncodeToString(encoded), "addr": "[2001:db8::1]:54321"})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	if status, body := auth("/auth/auth-secret", "dev_a", "device-password"); status != 200 || !strings.Contains(body, "\"ok\":true") {
		t.Fatal("valid device rejected")
	}
	if got := s.ClientIPs(map[string]string{"dev_a": "device-password"}, true)["dev_a"]; got != "2001:db8::1" {
		t.Fatal("successful authentication IP missing")
	}
	if status, _ := auth("/auth/wrong", "alice", "old"); status != 404 {
		t.Fatal("bad auth URL accepted")
	}
	testState(t, users, "[{\"username\":\"alice\",\"password\":\"new\",\"devices\":[]}]")
	if err := s.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	kicksMu.Lock()
	gotKicks := append([]string(nil), kicks...)
	kicksMu.Unlock()
	if len(gotKicks) != 2 || gotKicks[0] != "alice" || gotKicks[1] != "dev_a" {
		t.Fatalf("changed credentials not kicked: %v", gotKicks)
	}
	if status, body := auth("/auth/auth-secret", "dev_a", "device-password"); status != 200 || !strings.Contains(body, "\"ok\":false") {
		t.Fatal("deleted device accepted")
	}
	if len(s.ClientIPs(map[string]string{"dev_a": "device-password"}, true)) != 0 {
		t.Fatal("removed device retained an authentication IP")
	}
	if err := s.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	trafficPath := filepath.Join(root, "hysteria2-traffic.json")
	sample, err := os.ReadFile(trafficPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	repeated, err := os.ReadFile(trafficPath)
	if err != nil || !bytes.Equal(sample, repeated) {
		t.Fatal("unchanged counters counted again")
	}
}
