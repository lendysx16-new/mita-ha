package socks5

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net"
	"os"
)

func domainRouterCredential(conn net.Conn, credential *Credential) *Credential {
	if os.Getenv("MITA_DOMAIN_STATS") != "true" {
		return credential
	}
	user, ok := conn.(interface{ UserName() string })
	if !ok {
		return credential
	}
	account := user.UserName()
	if len(account) == 0 || len(account) > 128 {
		return credential
	}
	name := "mita-account:" + base64.RawURLEncoding.EncodeToString([]byte(account))
	mac := hmac.New(sha256.New, []byte(credential.Password))
	_, _ = mac.Write([]byte(name))
	return &Credential{User: name, Password: hex.EncodeToString(mac.Sum(nil))}
}
