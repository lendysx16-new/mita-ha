package ingress

import (
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"mita/helper/connections"
	"mita/helper/mieru"
)

type endpoint struct {
	network string
	port    int
}

func (addr endpoint) conflict(protocol, reason string) connections.PortConflict {
	return connections.PortConflict{Protocol: protocol, Network: addr.network, Port: addr.port,
		Message: fmt.Sprintf("%s %d %s.", strings.ToUpper(addr.network), addr.port, reason)}
}

func (cfg config) bindings(visit func(endpoint, connections.Node)) {
	for _, node := range cfg.Nodes() {
		if node.Type == "mieru" {
			for _, port := range cfg.Ports {
				visit(endpoint{"tcp", port}, node)
			}
			continue
		}
		if node.TCP {
			visit(endpoint{"tcp", node.Port}, node)
		}
		if node.UDP {
			visit(endpoint{"udp", node.Port}, node)
		}
	}
}

func (cfg *config) checkBindings(probe func(endpoint) error) error {
	used := map[endpoint]string{}
	if cfg.VlessEnabled {
		cfg.CaddyPort = 443
		if value := os.Getenv("MITA_CADDY_HTTPS_PORT"); value != "" {
			cfg.CaddyPort, _ = strconv.Atoi(value)
		}
		if cfg.CaddyPort < 1 || cfg.CaddyPort > 65535 {
			return errors.New("invalid Caddy HTTPS port")
		}
		used[endpoint{"tcp", cfg.CaddyPort}] = "Caddy HTTPS"
	}
	var conflicts connections.PortConflicts
	cfg.bindings(func(addr endpoint, node connections.Node) {
		if owner, ok := used[addr]; ok {
			conflicts = append(conflicts, addr.conflict(node.Type, "is already used by "+owner))
			return
		}
		used[addr] = node.Label
		if probe != nil {
			if err := probe(addr); err != nil {
				conflicts = append(conflicts, addr.unavailable(node.Type, err))
			}
		}
	})
	if len(conflicts) > 0 {
		return conflicts
	}
	return nil
}

func (e *Engine) CheckPorts(options connections.Options, newPublicPort bool) error {
	ports, err := mieru.ListenPorts()
	if err != nil {
		return err
	}
	if newPublicPort && options.PublicPort > 0 && !slices.Contains(ports, options.PublicPort) {
		ports = append(ports, options.PublicPort)
	}
	cfg := config{Options: options, Ports: ports}
	e.mu.Lock()
	defer e.mu.Unlock()
	owned := map[endpoint]bool{}
	if e.current != nil && len(e.current.listeners) > 0 {
		e.current.config.bindings(func(addr endpoint, _ connections.Node) { owned[addr] = true })
	}
	return cfg.checkBindings(func(addr endpoint) error {
		if owned[addr] {
			return nil
		}
		address := net.JoinHostPort(e.listen, strconv.Itoa(addr.port))
		if addr.network == "udp" {
			conn, err := net.ListenPacket("udp", address)
			if err != nil {
				return err
			}
			return conn.Close()
		}
		listener, err := net.Listen("tcp", address)
		if err != nil {
			return err
		}
		return listener.Close()
	})
}

func (addr endpoint) unavailable(protocol string, err error) connections.PortConflict {
	reason := "is unavailable on the server"
	if errors.Is(err, syscall.EADDRINUSE) {
		reason = "is already in use on the server"
	}
	return addr.conflict(protocol, reason)
}

func bindError(protocol string, err error) error {
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "listen" {
		switch addr := op.Addr.(type) {
		case *net.TCPAddr:
			return connections.PortConflicts{endpoint{"tcp", addr.Port}.unavailable(protocol, err)}
		case *net.UDPAddr:
			return connections.PortConflicts{endpoint{"udp", addr.Port}.unavailable(protocol, err)}
		}
	}
	return fmt.Errorf("start %s listener: %w", protocol, err)
}
