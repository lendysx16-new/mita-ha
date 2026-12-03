package route

import (
	"net/netip"
	"testing"

	"github.com/sagernet/sing-box/adapter"
	M "github.com/sagernet/sing/common/metadata"
)

func TestMitaDomainAttribution(t *testing.T) {
	old := domainTrafficEnabled
	domainTrafficEnabled = true
	defer func() { domainTrafficEnabled = old }()
	metadata := adapter.InboundContext{Inbound: "router", User: "mita-account:ZGV2X2E", Domain: "Example.COM."}
	if domainAccount(metadata) != "dev_a" || routedDomain(metadata) != "example.com" {
		t.Fatal("routed account or hostname missing")
	}
	metadata.Inbound = "probe-0"
	if domainAccount(metadata) != "" {
		t.Fatal("health probe attributed to user")
	}
	metadata.Inbound, metadata.User = "router", "mita"
	if domainAccount(metadata) != "" {
		t.Fatal("shared credential attributed to a user")
	}
	initial := M.Socksaddr{Addr: netip.MustParseAddr("192.0.2.1"), Port: 443}
	counter := domainPacketCounter{initial: initial, domain: "example.com"}
	if counter.packetDomain(initial) != "example.com" {
		t.Fatal("sniffed UDP hostname missing")
	}
	if counter.packetDomain(M.Socksaddr{Addr: netip.MustParseAddr("192.0.2.2"), Port: 443}) != "" {
		t.Fatal("unrelated packet attributed to initial destination")
	}
	if counter.packetDomain(M.Socksaddr{Fqdn: "other.example", Port: 443}) != "other.example" {
		t.Fatal("packet hostname lost")
	}
}
