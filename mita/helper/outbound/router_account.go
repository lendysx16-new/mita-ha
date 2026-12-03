package outbound

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"os"
)

func DomainStatsEnabled() bool {
	return os.Getenv("MITA_DOMAIN_STATS") == "true"
}

func RouterAccount(account, secret string) (string, string) {
	name := "mita-account:" + base64.RawURLEncoding.EncodeToString([]byte(account))
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(name))
	return name, hex.EncodeToString(mac.Sum(nil))
}
