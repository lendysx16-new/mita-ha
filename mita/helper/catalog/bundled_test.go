package catalog

import (
	"net/http"
	"os"
	"testing"
)

func TestBundledCatalogLoads(t *testing.T) {
	data, err := os.ReadFile("../../clients.json")
	if os.IsNotExist(err) {
		t.Skip("mita/clients.json is outside the build context")
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewResolver(data, http.DefaultClient, "https://api.github.com"); err != nil {
		t.Fatalf("mita/clients.json is rejected by the Go catalog: %v", err)
	}
}
