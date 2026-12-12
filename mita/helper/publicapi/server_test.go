package publicapi

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"mita/helper/catalog"
)

func TestNativePublicServer(t *testing.T) {
	root := t.TempDir()
	users := filepath.Join(root, "users.json")
	token := "abcdefghijklmnop"
	if err := os.WriteFile(users, []byte(`[{"username":"alice","token":"abcdefghijklmnop"}]`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "assets"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "assets", "subscription.mjs"), []byte("export {};"), 0600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	releases := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"assets":[{"name":"x.deb","browser_download_url":"https://example.com/x.deb"}]}`))
	}))
	defer releases.Close()
	resolver, err := catalog.NewResolver([]byte(`{"clients":[{"id":"x","repo":"a/b","downloads":[{"target":"linux","asset":"^x\\.deb$"}]}]}`), releases.Client(), releases.URL)
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{
		DataDir: root, Users: users, WebDir: root, Resolver: resolver,
		Dynamic: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-HWID") != "phone123456" || r.URL.RawQuery != "raw=1" {
				t.Errorf("dynamic subscription metadata lost")
			}
			w.WriteHeader(http.StatusAccepted)
		}),
	}
	get := func(path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("X-HWID", "phone123456")
		w := httptest.NewRecorder()
		server.ServeHTTP(w, r)
		return w
	}
	base := "/sub/" + token
	if w := get(base + "/assets/subscription.mjs"); w.Code != 200 || w.Body.String() != "export {};" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("asset: %d %s", w.Code, w.Body)
	}
	if w := get(base + "/assets/../../admin.html"); w.Code != 404 {
		t.Fatal("non-allowlisted asset served")
	}
	if w := get("/sub/xxxxxxxxxxxxxxxx/download/x/linux"); w.Code != 404 || calls.Load() != 0 {
		t.Fatal("invalid token triggered download")
	}
	for i := 0; i < 2; i++ {
		if w := get(base + "/download/x/linux"); w.Code != 302 || w.Header().Get("Location") != "https://example.com/x.deb" {
			t.Fatalf("download: %d %s", w.Code, w.Body)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("download cache not shared")
	}
	if w := get(base + "?raw=1"); w.Code != 202 {
		t.Fatal("dynamic subscription not forwarded")
	}
	if err := os.WriteFile(users, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if w := get(base + "/assets/subscription.mjs"); w.Code != 503 {
		t.Fatal("corrupt state did not fail closed")
	}
}

func TestPublicRateLimitIgnoresForwardedAddress(t *testing.T) {
	s := Server{}
	for i := 0; i <= 600; i++ {
		r := httptest.NewRequest("GET", "/missing", nil)
		r.Header.Set("X-Forwarded-For", strings.Repeat("x", i))
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if (w.Code == 429) != (i == 600) {
			t.Fatal(i, w.Code)
		}
	}
}

func TestCaddyLimitsSeparateClients(t *testing.T) {
	s := Server{}
	request := func(ip string) int {
		r := httptest.NewRequest("GET", "/missing", nil)
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("X-Forwarded-For", "192.0.2.1, "+ip)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w.Code
	}
	for i := 0; i < 600; i++ {
		if request("192.0.2.2") == 429 {
			t.Fatal(i)
		}
	}
	if request("::ffff:192.0.2.2") != 429 || request("2001:db8::1") == 429 {
		t.Fatal("incorrect proxy client isolation")
	}
}
