package netguard

import (
	"context"
	"net/netip"
	"testing"
)

func TestPublicAddress(t *testing.T) {
	for _, raw := range []string{"127.0.0.1", "192.168.1.1", "100.64.0.1", "::1", "::ffff:127.0.0.1", "64:ff9b::7f00:1", "2002:7f00:1::1", "2001:db8::1", "169.254.169.254", "198.18.0.1"} {
		if PublicAddress(netip.MustParseAddr(raw)) {
			t.Errorf("non-public address accepted: %s", raw)
		}
	}
	for _, raw := range []string{"1.1.1.1", "8.8.8.8", "2606:4700:4700::1111"} {
		if !PublicAddress(netip.MustParseAddr(raw)) {
			t.Errorf("public address rejected: %s", raw)
		}
	}
	_, err := pinnedAddress(context.Background(), "provider.example", func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("127.0.0.1")}, nil
	})
	if err == nil {
		t.Fatal("mixed public and private DNS answer accepted")
	}
}
