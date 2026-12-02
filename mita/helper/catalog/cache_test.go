package catalog

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestResolverCache(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"assets":[{"name":"x.deb","browser_download_url":"https://example.com/x.deb"}]}`))
	}))
	defer server.Close()
	data := []byte(`{"clients":[{"id":"x","repo":"a/b","downloads":[{"target":"linux","asset":"^x\\.deb$"}]}]}`)
	resolver, err := NewResolver(data, server.Client(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(100, 0)
	resolver.now = func() time.Time { return now }
	for i := 0; i < 2; i++ {
		url, err := resolver.Resolve("x", "linux")
		if err != nil || url != "https://example.com/x.deb" {
			t.Fatalf("resolve: %s %v", url, err)
		}
	}
	if requests.Load() != 1 {
		t.Fatal("cache did not reuse release assets")
	}
	if _, err := resolver.Resolve("x", "unknown"); err == nil || requests.Load() != 1 {
		t.Fatal("unknown target triggered a release lookup")
	}
	now = now.Add(15 * time.Minute)
	if _, err := resolver.Resolve("x", "linux"); err != nil || requests.Load() != 2 {
		t.Fatal("expired cache was not refreshed")
	}
}
