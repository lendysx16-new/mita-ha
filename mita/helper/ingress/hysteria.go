package ingress

import (
	"context"
	"errors"
	"net"
	"os"
	"strconv"

	"github.com/metacubex/mihomo/adapter/inbound"
	C "github.com/metacubex/mihomo/constant"
	"github.com/metacubex/mihomo/listener/sing"
	"github.com/metacubex/mihomo/log"
	"github.com/metacubex/mihomo/transport/tuic/common"
	"github.com/metacubex/quic-go"
	"github.com/metacubex/sing-quic/hysteria2"
	"github.com/metacubex/tls"

	"mita/helper/hysteria"
)

type hyListener struct {
	engine  *Engine
	port    int
	users   map[string]account
	conn    net.PacketConn
	service *hysteria2.Service[string]
}

func (e *Engine) refreshTLS() error {
	cert, key := os.Getenv("MITA_HY2_TLS_CERT"), os.Getenv("MITA_HY2_TLS_KEY")
	if cert == "" {
		cert = "/certs/fullchain.pem"
	}
	if key == "" {
		key = "/certs/privkey.pem"
	}
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		return err
	}
	e.certificate.Store(&pair)
	return nil
}

func (l *hyListener) Name() string { return "hysteria2" }

// Start QUIC synchronously so a rollback cannot race Mihomo's asynchronous Service.Start.
func (l *hyListener) Listen(t C.Tunnel) error {
	handler, err := sing.NewListenerHandler(sing.ListenerConfig{
		Tunnel: t, Type: C.HYSTERIA2, Additions: []inbound.Addition{inbound.WithInName(l.Name())},
	})
	if err != nil {
		return err
	}
	l.service, err = hysteria2.NewService[string](hysteria2.ServiceOptions{
		Context: context.Background(), Logger: log.SingLogger, UDPTimeout: sing.UDPTimeout, Handler: handler, UdpMTU: 1197,
		TLSConfig:        &tls.Config{MinVersion: tls.VersionTLS13, NextProtos: []string{"h3"}, GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return l.engine.certificate.Load(), nil }},
		SetBBRCongestion: func(conn *quic.Conn) { common.SetCongestionController(conn, "bbr", 0, "") },
	})
	if err != nil {
		return err
	}
	var names, passwords []string
	for _, user := range l.users {
		names = append(names, user.Name)
		passwords = append(passwords, hysteria.Password(user.Name, user.Password))
	}
	l.service.UpdateUsers(names, passwords)
	l.conn, err = net.ListenPacket("udp", net.JoinHostPort(l.engine.listen, strconv.Itoa(l.port)))
	if err != nil {
		return err
	}
	if err := l.service.Start(l.conn); err != nil {
		_ = l.conn.Close()
		return err
	}
	return nil
}

func (l *hyListener) Close() error {
	return errors.Join(l.service.Close(), l.conn.Close())
}
