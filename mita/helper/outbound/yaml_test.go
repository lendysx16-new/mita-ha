package outbound

import (
	"strings"
	"testing"
)

func TestNativeYAML(t *testing.T) {
	source := "proxies:\n  - {name: NL, type: trojan, server: nl.example, port: 443, password: secret}\nproxy-groups:\n  - {name: Europe, type: select, proxies: [NL]}\n"
	preview, err := ParseDocument(source)
	if err != nil || len(preview.Servers) != 1 || len(preview.Groups) != 1 || len(preview.Servers[0].Groups) != 1 {
		t.Fatalf("unexpected YAML preview: %+v %v", preview, err)
	}
	for _, source := range []string{
		"proxies: &a [*a]",
		"proxies: [!unsafe x]",
		"proxies: []\n---\nproxies: []",
		"proxies: " + strings.Repeat("[", 70) + "0" + strings.Repeat("]", 70),
	} {
		if _, err := DecodeYAML(source); err == nil {
			t.Fatal("invalid or unbounded YAML accepted")
		}
	}
	decoded, err := DecodeYAML("updated: 2024-01-01\n1: one\nproxies: [{name: A, name: B, password: x, password: y}]\n")
	if err != nil {
		t.Fatal(err)
	}
	if string(decoded) != "{\"1\":\"one\",\"proxies\":[{\"name\":\"B\",\"password\":\"y\"}],\"updated\":\"2024-01-01\"}\n" {
		t.Fatalf("PyYAML-compatible decoding changed: %s", decoded)
	}
}
