package server

import "net"

func hysteriaDomain(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return ""
	}
	return domainTrafficName(host)
}

type domainCountConn struct {
	net.Conn
	account string
	domain  string
}

func domainTrafficConn(conn net.Conn, account, addr string) net.Conn {
	if !domainTrafficEnabled || account == "" || len(account) > 256 {
		return conn
	}
	domain := hysteriaDomain(addr)
	if domain == "" {
		return conn
	}
	return &domainCountConn{Conn: conn, account: account, domain: domain}
}

func (c *domainCountConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	recordDomainTraffic(c.account, c.domain, int64(n), 0)
	return n, err
}

func (c *domainCountConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	recordDomainTraffic(c.account, c.domain, 0, int64(n))
	return n, err
}

func recordUDPDomain(account, addr string, down, up int64) {
	if !domainTrafficEnabled || account == "" || len(account) > 256 {
		return
	}
	if domain := hysteriaDomain(addr); domain != "" {
		recordDomainTraffic(account, domain, down, up)
	}
}
