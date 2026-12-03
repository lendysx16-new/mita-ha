package outbound

import "testing"

func TestDomainRouterAuthConfig(t *testing.T) {
	for _, enabled := range []string{"false", "true"} {
		t.Setenv("MITA_DOMAIN_STATS", enabled)
		cfg, err := BuildConfig(ConfigRequest{Final: "direct", Password: "shared"})
		if err != nil {
			t.Fatal(err)
		}
		inbounds := cfg["inbounds"].([]configObject)
		users := inbounds[0]["users"].([]configObject)
		if users[0]["username"] != "mita" || len(users) != 1+map[string]int{"true": 1}[enabled] {
			t.Fatal("unexpected router users")
		}
		if enabled == "true" && users[1]["username"] != "mita-account-master" {
			t.Fatal("router identity support missing")
		}
	}
	a, pass := RouterAccount("dev_a", "shared")
	b, other := RouterAccount("dev_b", "shared")
	if a != "mita-account:ZGV2X2E" || a == b || pass == other || len(pass) != 64 {
		t.Fatal("credentials not isolated by account")
	}
}
