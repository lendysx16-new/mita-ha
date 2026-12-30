package ingress

import (
	"errors"
	"net"
	"strconv"
	"testing"

	"mita/helper/connections"
)

func tcpAndUDP(t *testing.T) (net.Listener, net.PacketConn) {
	t.Helper()
	for attempt := 0; ; attempt++ {
		tcp := tcpListener(t)
		udp, err := net.ListenPacket("udp4", tcp.Addr().String())
		if err == nil {
			t.Cleanup(func() { udp.Close() })
			return tcp, udp
		}
		tcp.Close()
		if attempt >= 5 {
			t.Fatal(err)
		}
	}
}

func TestCheckPorts(t *testing.T) {
	tcp, udp := tcpAndUDP(t)
	port := tcp.Addr().(*net.TCPAddr).Port
	e := &Engine{listen: "127.0.0.1"}
	disabled := false
	options := connections.Options{MieruEnabled: &disabled, SudokuEnabled: true, SudokuPort: port}
	check := func(want ...string) {
		t.Helper()
		err := e.CheckPorts(options, false)
		var conflicts connections.PortConflicts
		if (err != nil && !errors.As(err, &conflicts)) || len(conflicts) != len(want) {
			t.Fatalf("want %v, got %v", want, err)
		}
		for i, network := range want {
			c := conflicts[i]
			if c.Protocol != "sudoku" || c.Port != port || c.Network != network {
				t.Fatalf("unexpected conflict %+v", c)
			}
		}
	}
	check("tcp", "udp")
	empty := &running{config: config{Options: options}}
	e.current = empty
	check("tcp", "udp")
	e.current = nil
	tcp.Close()
	check("udp")
	udp.Close()
	check()
	t.Setenv("MITA_MIERU_LISTEN_PORTS", strconv.Itoa(port))
	options.MieruEnabled = nil
	options.PublicPort = port%65535 + 1
	check("tcp")
	options.MieruEnabled = &disabled
	check()
	t.Setenv("MITA_CADDY_HTTPS_PORT", strconv.Itoa(port))
	options.SudokuEnabled = false
	options.VlessEnabled = true
	options.VlessPort = port
	var reserved connections.PortConflicts
	if err := e.CheckPorts(options, false); !errors.As(err, &reserved) || len(reserved) != 1 || reserved[0].Protocol != "vless" || reserved[0].Port != port {
		t.Fatal("Caddy HTTPS port must be reserved for REALITY", err)
	}
}

func TestMieruPortCheck(t *testing.T) {
	listener := tcpListener(t)
	port := listener.Addr().(*net.TCPAddr).Port
	actual := tcpListener(t)
	t.Setenv("MITA_MIERU_LISTEN_PORTS", strconv.Itoa(actual.Addr().(*net.TCPAddr).Port))
	actual.Close()
	e := &Engine{listen: "127.0.0.1"}
	options := connections.Options{PublicPort: port}
	if err := e.CheckPorts(options, false); err != nil {
		t.Fatal("existing forwarded public port should be preserved", err)
	}
	var conflicts connections.PortConflicts
	if err := e.CheckPorts(options, true); !errors.As(err, &conflicts) || len(conflicts) != 1 || conflicts[0].Protocol != "mieru" || conflicts[0].Port != port {
		t.Fatal("changed public port not checked", err)
	}
}
