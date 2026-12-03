package route

import (
	"encoding/base64"
	"net"
	"strings"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing/common/buf"
	"github.com/sagernet/sing/common/bufio"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

func domainAccount(metadata adapter.InboundContext) string {
	if !domainTrafficEnabled || metadata.Inbound != "router" || !strings.HasPrefix(metadata.User, "mita-account:") {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(metadata.User, "mita-account:"))
	if err != nil || len(raw) == 0 || len(raw) > 128 {
		return ""
	}
	return string(raw)
}

func routedDomain(metadata adapter.InboundContext) string {
	if domain := domainTrafficName(metadata.Domain); domain != "" {
		return domain
	}
	return domainTrafficName(metadata.Destination.Fqdn)
}

func domainTCPConn(conn net.Conn, metadata adapter.InboundContext) net.Conn {
	account, domain := domainAccount(metadata), routedDomain(metadata)
	if account == "" || domain == "" {
		return conn
	}
	return bufio.NewCounterConn(conn, []N.CountFunc{func(n int64) {
		recordDomainTraffic(account, domain, 0, n)
	}}, []N.CountFunc{func(n int64) {
		recordDomainTraffic(account, domain, n, 0)
	}})
}

type domainPacketCounter struct {
	N.PacketConn
	account string
	initial M.Socksaddr
	domain  string
}

func (c *domainPacketCounter) packetDomain(addr M.Socksaddr) string {
	if name := domainTrafficName(addr.Fqdn); name != "" {
		return name
	}
	if addr == c.initial {
		return c.domain
	}
	return ""
}

func (c *domainPacketCounter) ReadPacket(buffer *buf.Buffer) (M.Socksaddr, error) {
	addr, err := c.PacketConn.ReadPacket(buffer)
	if err == nil {
		if domain := c.packetDomain(addr); domain != "" {
			recordDomainTraffic(c.account, domain, 0, int64(buffer.Len()))
		}
	}
	return addr, err
}

func (c *domainPacketCounter) WritePacket(buffer *buf.Buffer, addr M.Socksaddr) error {
	n := int64(buffer.Len())
	err := c.PacketConn.WritePacket(buffer, addr)
	if err == nil {
		if domain := c.packetDomain(addr); domain != "" {
			recordDomainTraffic(c.account, domain, n, 0)
		}
	}
	return err
}

func domainPacketConn(conn N.PacketConn, metadata adapter.InboundContext) N.PacketConn {
	account := domainAccount(metadata)
	if account == "" {
		return conn
	}
	return &domainPacketCounter{PacketConn: conn, account: account, initial: metadata.Destination, domain: routedDomain(metadata)}
}
