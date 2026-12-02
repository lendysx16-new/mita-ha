package mieru

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestInitializeNative(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MITA_PUBLIC_HOST", "vpn.example")
	t.Setenv("MITA_PUBLIC_PORT", "8443")
	t.Setenv("MITA_MIERU_LISTEN_PORTS", "2022,443")
	t.Setenv("MITA_HY2_PORT", "8443")
	t.Setenv("MITA_SUBSCRIPTION_BASE_URL", "https://vpn.example/")
	t.Setenv("MITA_POSTGRES_DSN", "")
	if _, err := Initialize(root, false); err != nil {
		t.Fatal(err)
	}
	usersPath, settingsPath := filepath.Join(root, "users.json"), filepath.Join(root, "settings.json")
	users, err := os.ReadFile(usersPath)
	if err != nil {
		t.Fatal(err)
	}
	settings, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	var accounts []object
	var cfg object
	if json.Unmarshal(users, &accounts) != nil || len(accounts) != 1 || settingText(accounts[0], "password") == "" ||
		json.Unmarshal(settings, &cfg) != nil || settingText(cfg, "public_mieru_host") != "vpn.example" ||
		string(cfg["public_mieru_port"]) != "8443" || settingText(cfg, "subscription_base_url") != "https://vpn.example" ||
		settingText(cfg, "router_password") == "" || settingText(cfg, "hysteria2_auth_secret") == "" {
		t.Fatal("initial state differs from expected environment defaults")
	}
	if _, err := Initialize(root, false); err != nil {
		t.Fatal(err)
	}
	nextUsers, err := os.ReadFile(usersPath)
	if err != nil || string(nextUsers) != string(users) {
		t.Fatal("initialization changed existing credentials")
	}
	nextSettings, err := os.ReadFile(settingsPath)
	if err != nil || string(nextSettings) != string(settings) {
		t.Fatal("initialization rewrote unchanged settings")
	}
}

func TestInitializeInterruptedRestore(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".restore-in-progress"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Initialize(root, false); err == nil {
		t.Fatal("interrupted restore was ignored")
	}
	if _, err := os.Stat(filepath.Join(root, "users.json")); !os.IsNotExist(err) {
		t.Fatal("initialization modified interrupted restore")
	}
}
