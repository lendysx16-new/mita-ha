package catalog

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCatalog(t *testing.T) {
	var clients []object
	err := json.Unmarshal([]byte(`[{"id":"x","name":"X","repo":"a/b","hwid":true,"downloads":[{"os":"linux","label":"Linux","target":"linux","asset":"^x\\.deb$"}]}]`), &clients)
	if err != nil {
		t.Fatal(err)
	}
	public, err := Public(clients)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(public)
	if err != nil || strings.Contains(string(data), "\"asset\"") || strings.Contains(string(data), "\"repo\"") {
		t.Fatalf("private catalog data leaked: %s %v", data, err)
	}
	var invalid []object
	_ = json.Unmarshal([]byte(`[{"id":"x","downloads":[{"url":"https://example.com","asset":"x"}]}]`), &invalid)
	if Validate(invalid) == nil {
		t.Fatal("ambiguous download accepted")
	}
}

func TestRelease(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/a/b/releases/latest" || r.Header.Get("User-Agent") != "mita-admin" {
			t.Errorf("unexpected request: %s", r.URL)
		}
		_, _ = w.Write([]byte(`{"assets":[{"name":"x.deb.sha256","browser_download_url":"https://example.com/hash"},{"name":"x.deb","browser_download_url":"https://example.com/deb"}]}`))
	}))
	defer server.Close()
	assets, err := Fetch("a/b", server.Client(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Match(`^x\.deb$`, assets)
	if err != nil || got != "https://example.com/deb" {
		t.Fatalf("match: %s %v", got, err)
	}
	if _, err := Match("x", assets); err == nil {
		t.Fatal("partial match accepted")
	}
	if _, err := Fetch("../b", server.Client(), server.URL); err == nil {
		t.Fatal("invalid repository accepted")
	}
}
