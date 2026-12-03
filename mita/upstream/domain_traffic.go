package socks5

import "net"

type domainCountConn struct {
	net.Conn
	account string
	domain  string
	reply   bool
	header  [262]byte
	offset  int
	length  int
	failed  bool
}

func domainTrafficConn(conn net.Conn, name string, forwarded bool) net.Conn {
	if !domainTrafficEnabled {
		return conn
	}
	domain := domainTrafficName(name)
	user, ok := conn.(interface{ UserName() string })
	if !ok || domain == "" {
		return conn
	}
	account := user.UserName()
	if account == "" || len(account) > 256 {
		return conn
	}
	return &domainCountConn{Conn: conn, account: account, domain: domain, reply: forwarded}
}

func (c *domainCountConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	recordDomainTraffic(c.account, c.domain, 0, int64(n))
	return n, err
}

func (c *domainCountConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	payload := n
	if c.reply {
		payload = c.consumeReply(p[:n])
	}
	if !c.failed {
		recordDomainTraffic(c.account, c.domain, int64(payload), 0)
	}
	return n, err
}

func (c *domainCountConn) consumeReply(p []byte) int {
	for i, value := range p {
		if c.offset >= len(c.header) {
			c.failed, c.reply = true, false
			return 0
		}
		c.header[c.offset] = value
		c.offset++
		if c.offset == 4 {
			if c.header[0] != 5 || c.header[1] != 0 || c.header[2] != 0 {
				c.failed, c.reply = true, false
				return 0
			}
			switch c.header[3] {
			case 1:
				c.length = 10
			case 4:
				c.length = 22
			case 3:
			default:
				c.failed, c.reply = true, false
				return 0
			}
		}
		if c.offset == 5 && c.header[3] == 3 {
			c.length = 7 + int(c.header[4])
		}
		if c.length > 0 && c.offset == c.length {
			c.reply = false
			return len(p) - i - 1
		}
	}
	return 0
}
