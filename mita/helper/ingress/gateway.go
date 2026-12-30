package ingress

import (
	"context"
	"crypto/rand"
	"net"
	"net/netip"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	N "github.com/metacubex/mihomo/common/net"
	C "github.com/metacubex/mihomo/constant"
	"github.com/metacubex/mihomo/tunnel"
	"github.com/metacubex/mihomo/tunnel/statistic"
)

type client struct {
	protocol C.Type
	name, ip string
}

type gateway struct {
	C.Tunnel
	cfg      config
	counters map[string]*counter
	mu       sync.Mutex
	closed   atomic.Bool
	epoch    string
	streams  map[net.Conn]client
	packets  map[client]time.Time
	lastIP   map[string]string
}

func newGateway(cfg config) *gateway {
	return &gateway{Tunnel: tunnel.Tunnel, cfg: cfg, epoch: rand.Text(), counters: make(map[string]*counter),
		streams: make(map[net.Conn]client), packets: make(map[client]time.Time), lastIP: make(map[string]string)}
}

func (g *gateway) inherit(old *gateway) {
	if !g.cfg.Hy2Enabled {
		return
	}
	old.mu.Lock()
	defer old.mu.Unlock()
	for name, ip := range old.lastIP {
		if u, ok := g.cfg.Users[name]; ok && u.Password == old.cfg.Users[name].Password {
			g.lastIP[name] = ip
		}
	}
}

func (g *gateway) stop() {
	g.mu.Lock()
	g.closed.Store(true)
	var streams []net.Conn
	for c := range g.streams {
		streams = append(streams, c)
	}
	g.mu.Unlock()
	for _, c := range streams {
		_ = c.Close()
	}
	statistic.DefaultManager.Range(func(c statistic.Tracker) bool {
		m := c.Info().Metadata
		if m.NetWork == C.UDP && m.InUser != "" {
			_ = c.Close()
		}
		return true
	})
}

func (g *gateway) clients() (map[string][]string, map[string]string, int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	ips, last := map[string][]string{}, map[string]string{}
	seen := map[client]bool{}
	online := map[string]bool{}
	add := func(c client) {
		if c.protocol == C.HYSTERIA2 {
			online[c.name] = true
		}
		if c.protocol == C.MIERU && c.ip != "" && !seen[c] {
			ips[c.name] = append(ips[c.name], c.ip)
			seen[c] = true
		}
	}
	for _, c := range g.streams {
		add(c)
	}
	for c, seenAt := range g.packets {
		if time.Since(seenAt) > time.Minute {
			delete(g.packets, c)
			continue
		}
		add(c)
	}
	for _, list := range ips {
		sort.Strings(list)
	}
	for name, ip := range g.lastIP {
		last[name] = ip
	}
	return ips, last, len(online)
}

var shared = netip.MustParsePrefix("100.64.0.0/10")

func allowed(ip netip.Addr, private bool) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsLoopback() || ip.IsUnspecified() || (ip.Is4() && ip.As4()[0] == 0) {
		return false
	}
	return private || !(ip.IsPrivate() || ip.IsLinkLocalUnicast() || shared.Contains(ip))
}

func (g *gateway) authorize(m *C.Metadata) bool {
	user, ok := g.cfg.Users[m.InUser]
	if !ok {
		return false
	}
	if m.Host != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", m.Host)
		if err != nil || len(ips) == 0 {
			return false
		}
		dest := ips[0]
		for _, ip := range ips {
			if !allowed(ip, user.AllowPrivateIP) {
				return false
			}
			if g.cfg.PreferIPv4 && ip.Is4() {
				dest = ip
			}
		}
		// Preserve domain-based awgm-box rules. Pin direct and UDP dials to the vetted IP.
		if !g.cfg.Router || m.NetWork == C.UDP {
			m.Host = ""
			m.DstIP = dest.Unmap()
		}
	} else if !allowed(m.DstIP, user.AllowPrivateIP) {
		return false
	}
	m.SpecialProxy = "DIRECT"
	if g.cfg.Router {
		m.SpecialProxy = "router"
	}
	return true
}

func (g *gateway) register(m *C.Metadata, stream net.Conn) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed.Load() {
		return false
	}
	c := client{protocol: m.Type, name: m.InUser}
	if m.SrcIP.IsValid() {
		c.ip = m.SrcIP.Unmap().String()
	}
	if c.protocol == C.HYSTERIA2 && c.ip != "" {
		g.lastIP[c.name] = c.ip
	}
	if stream == nil {
		g.packets[c] = time.Now()
	} else {
		g.streams[stream] = c
	}
	return true
}

func (g *gateway) HandleTCPConn(conn net.Conn, m *C.Metadata) {
	if m.Type == C.INNER && m.SpecialProxy == "DIRECT" && g.cfg.VlessEnabled && m.DstIP == netip.MustParseAddr("127.0.0.1") && int(m.DstPort) == g.cfg.CaddyPort && !g.closed.Load() {
		g.Tunnel.HandleTCPConn(conn, m)
		return
	}
	if !g.authorize(m) || !g.register(m, conn) {
		_ = conn.Close()
		return
	}
	defer func() { g.mu.Lock(); delete(g.streams, conn); g.mu.Unlock() }()
	inbound := conn
	if m.Type != C.MIERU {
		inbound = &countedStream{conn, g.counters[m.InUser]}
	}
	g.Tunnel.HandleTCPConn(inbound, m)
}

func (g *gateway) HandleUDPPacket(p C.UDPPacket, m *C.Metadata) {
	if !g.authorize(m) || !g.register(m, nil) {
		p.Drop()
		return
	}
	packet := &sessionPacket{UDPPacket: p, gateway: g}
	if m.Type != C.MIERU {
		packet.count = g.counters[m.InUser]
		packet.count.up.Add(int64(len(p.Data())))
	}
	// Mihomo keys UDP sessions by LocalAddr. Keep accounts and listener generations separate.
	addr := p.LocalAddr()
	packet.addr = N.NewCustomAddr(addr.Network(), g.epoch+":"+m.Type.String()+":"+m.InUser+":"+addr.String(), addr)
	g.Tunnel.HandleUDPPacket(packet, m)
}

// Mieru's session layer already updates its native per-user metrics.
type countedStream struct {
	net.Conn
	count *counter
}

func (c *countedStream) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.count.up.Add(int64(n))
	return n, err
}
func (c *countedStream) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	c.count.down.Add(int64(n))
	return n, err
}

type sessionPacket struct {
	C.UDPPacket
	addr    net.Addr
	gateway *gateway
	count   *counter
}

func (p *sessionPacket) LocalAddr() net.Addr { return p.addr }

func (p *sessionPacket) WriteBack(b []byte, addr net.Addr) (int, error) {
	if p.gateway.closed.Load() {
		return 0, net.ErrClosed
	}
	n, err := p.UDPPacket.WriteBack(b, addr)
	if p.count != nil {
		p.count.down.Add(int64(n))
	}
	return n, err
}
