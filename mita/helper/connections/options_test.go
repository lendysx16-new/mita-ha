package connections

import "testing"

func TestDeviceCredentials(t *testing.T) {
	cfg := Options{Secret: "test-fixture"}
	values := make(map[string]bool)
	for _, identity := range [][2]string{{"alice", "old"}, {"alice", "new"}, {"device", "old"}} {
		name, password := identity[0], identity[1]
		for _, token := range []string{
			cfg.UUID(name, password),
			cfg.Password("naive", name, password),
			cfg.Password("anytls", name, password),
			cfg.Password("sudoku", name, password),
		} {
			if token == "" || values[token] {
				t.Fatal("credential shared between protocols, devices or passwords")
			}
			values[token] = true
		}
	}
	a, pubA := cfg.ServerKeys("vless")
	b, pubB := cfg.ServerKeys("sudoku")
	if a == b || pubA == pubB || a == pubA || b == pubB {
		t.Fatal("server keys must be distinct")
	}
}
