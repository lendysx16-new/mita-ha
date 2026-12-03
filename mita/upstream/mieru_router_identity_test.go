package socks5

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"testing"
)

type domainTestConn struct {
	net.Conn
	name string
}

func (c domainTestConn) UserName() string {
	return c.name
}

func TestDomainRouterCredential(t *testing.T) {
	original := &Credential{User: "mita", Password: "shared"}
	t.Setenv("MITA_DOMAIN_STATS", "false")
	if domainRouterCredential(domainTestConn{name: "dev_a"}, original) != original {
		t.Fatal("disabled accounting changed credentials")
	}
	t.Setenv("MITA_DOMAIN_STATS", "true")
	got := domainRouterCredential(domainTestConn{name: "dev_a"}, original)
	want := "mita-account:ZGV2X2E"
	mac := hmac.New(sha256.New, []byte("shared"))
	_, _ = mac.Write([]byte(want))
	if got.User != want || got.Password != hex.EncodeToString(mac.Sum(nil)) || original.User != "mita" {
		t.Fatal("incorrect account credential")
	}
	if domainRouterCredential(domainTestConn{}, original) != original {
		t.Fatal("unknown account attributed")
	}
}
