package ingress

import (
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/metacubex/mihomo/listener/inbound"
	"github.com/metacubex/mihomo/transport/sudoku/tsudoku/session"
	"github.com/metacubex/tls"

	"mita/helper/connections"
)

func (e *Engine) prepare(cfg config) (*running, error) {
	g := newGateway(cfg)
	r := &running{config: cfg, gateway: g}
	if len(cfg.Users) == 0 {
		return r, nil
	}
	for name := range cfg.Users {
		if e.counters[name] == nil {
			e.counters[name] = &counter{}
		}
		g.counters[name] = e.counters[name]
	}
	for _, node := range cfg.Nodes() {
		base := inbound.BaseOption{NameStr: node.Type, Listen: e.listen, Port: strconv.Itoa(node.Port)}
		l, err := cfg.listener(base, node)
		if err != nil {
			return nil, fmt.Errorf("%s configuration: %w", node.Label, err)
		}
		r.listeners = append(r.listeners, l)
		if hy, ok := l.(*hyListener); ok {
			r.hy = hy
		}
	}
	return r, nil
}

func (cfg config) listener(base inbound.BaseOption, node connections.Node) (listener, error) {
	switch node.Type {
	case "mieru":
		ports := make([]string, len(cfg.Ports))
		for i, port := range cfg.Ports {
			ports[i] = strconv.Itoa(port)
		}
		base.Port = strings.Join(ports, ",")
		users := map[string]string{}
		for name, u := range cfg.Users {
			users[name] = u.Password
		}
		return inbound.NewMieru(&inbound.MieruOption{BaseOption: base, Transport: "TCP", Users: users})
	case "hysteria2":
		pair, err := tls.X509KeyPair([]byte(cfg.TLS.cert), []byte(cfg.TLS.key))
		if err != nil {
			return nil, err
		}
		hy := &hyListener{listen: base.Listen, port: node.Port, users: cfg.Users}
		hy.certificate.Store(&pair)
		return hy, nil
	case "anytls":
		users := map[string]string{}
		for name, u := range cfg.Users {
			users[name] = cfg.Password(node.Type, name, u.Password)
		}
		return inbound.NewAnyTLS(&inbound.AnyTLSOption{BaseOption: base, Users: users, Certificate: cfg.TLS.cert, PrivateKey: cfg.TLS.key})
	case "naive":
		var users inbound.AuthUsers
		for name, u := range cfg.Users {
			users = append(users, inbound.AuthUser{Username: name, Password: cfg.Password(node.Type, name, u.Password)})
		}
		return inbound.NewNaive(&inbound.NaiveOption{BaseOption: base, Users: users, Certificate: cfg.TLS.cert, PrivateKey: cfg.TLS.key, Network: []string{"tcp"}})
	case "vless":
		var users []inbound.VlessUser
		for name, u := range cfg.Users {
			users = append(users, inbound.VlessUser{Username: name, UUID: cfg.UUID(name, u.Password)})
		}
		private, _ := cfg.ServerKeys(node.Type)
		return inbound.NewVless(&inbound.VlessOption{
			BaseOption: base, Users: users,
			XHTTPConfig: inbound.XHTTPConfig{Path: connections.XHTTPPath, Host: cfg.PublicHost, Mode: "stream-one"},
			RealityConfig: inbound.RealityConfig{
				Dest: net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.CaddyPort)), Proxy: "DIRECT",
				PrivateKey: private, ShortID: []string{cfg.ShortID()}, ServerNames: []string{cfg.PublicHost},
			},
		})
	case "sudoku":
		var users []inbound.SudokuUser
		for name, u := range cfg.Users {
			key, err := session.Credential(cfg.Password(node.Type, name, u.Password))
			if err != nil {
				return nil, err
			}
			users = append(users, inbound.SudokuUser{Alias: name, Key: key})
		}
		private, _ := cfg.ServerKeys(node.Type)
		return inbound.NewSudoku(&inbound.SudokuOption{BaseOption: base, Key: private, Users: users, UDPMode: "on"})
	}
	return nil, fmt.Errorf("unknown protocol %q", node.Type)
}
