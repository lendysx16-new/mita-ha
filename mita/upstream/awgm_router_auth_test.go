package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func TestMitaRouterAuth(t *testing.T) {
	users := []User{{Username: "mita", Password: "shared"}, {Username: "mita-account-master", Password: "shared"}}
	au := NewAuthenticator(users)
	name := "mita-account:ZGV2X2E"
	mac := hmac.New(sha256.New, []byte("shared"))
	_, _ = mac.Write([]byte(name))
	password := hex.EncodeToString(mac.Sum(nil))
	if !au.Verify(name, password) || !au.Verify("mita", "shared") {
		t.Fatal("valid router credentials rejected")
	}
	if au.Verify("mita-account:ZGV2X2I", password) || au.Verify(name, "shared") || au.Verify("mita-account-master", "shared") {
		t.Fatal("invalid router credential accepted")
	}
	probe := NewAuthenticator(users[:1])
	if probe.Verify(name, password) {
		t.Fatal("dynamic account accepted outside managed router")
	}
}
