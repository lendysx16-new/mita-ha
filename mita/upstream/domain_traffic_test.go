package socks5

import "testing"

func TestDomainTrafficName(t *testing.T) {
	for input, want := range map[string]string{
		"WWW.Example.COM.": "www.example.com",
		"api.example.com":  "api.example.com",
		"192.0.2.1":       "",
		"2001:db8::1":     "",
		"example.com/a":   "",
		"bad..example":    "",
		"localhost":       "",
		"-bad.example":    "",
	} {
		if got := domainTrafficName(input); got != want {
			t.Errorf("domainTrafficName(%q) = %q; want %q", input, got, want)
		}
	}
}

func TestDomainTrafficReply(t *testing.T) {
	for _, header := range [][]byte{
		{5, 0, 0, 1, 127, 0, 0, 1, 0, 1},
		{5, 0, 0, 4, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 1},
		{5, 0, 0, 3, 3, 'a', 'b', 'c', 0, 1},
	} {
		for split := 0; split < len(header); split++ {
			conn := domainCountConn{reply: true}
			if got := conn.consumeReply(header[:split]); got != 0 {
				t.Fatal("partial handshake counted")
			}
			rest := append(append([]byte{}, header[split:]...), []byte("hello")...)
			if got := conn.consumeReply(rest); got != 5 || conn.reply || conn.failed {
				t.Fatal("handshake or payload accounting failed")
			}
		}
	}
	conn := domainCountConn{reply: true}
	if conn.consumeReply([]byte{5, 4, 0, 1, 0, 0, 0, 0, 0, 0}) != 0 || !conn.failed {
		t.Fatal("failed response counted")
	}
}
