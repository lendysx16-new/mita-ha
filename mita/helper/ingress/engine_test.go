package ingress

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/enfein/mieru/v3/pkg/metrics"
	pb "github.com/enfein/mieru/v3/pkg/metrics/metricspb"
	"github.com/metacubex/mihomo/adapter"
	"github.com/metacubex/mihomo/component/auth"
	"github.com/metacubex/mihomo/component/ca"
	C "github.com/metacubex/mihomo/constant"
	"github.com/metacubex/mihomo/transport/socks5"
	"google.golang.org/protobuf/proto"
	"gopkg.in/yaml.v3"

	"mita/helper/connections"
	"mita/helper/hysteria"
	"mita/helper/mieru"
	"mita/helper/publicapi"
	"mita/helper/py"
	"mita/helper/store"
	"mita/helper/traffic"
)

func testCertificate(t *testing.T, root string) {
	t.Helper()
	srv := httptest.NewUnstartedServer(nil)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	t.Setenv("MITA_CADDY_HTTPS_PORT", strconv.Itoa(srv.Listener.Addr().(*net.TCPAddr).Port))
	pair := srv.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pair.Certificate[0]})
	if err := ca.AddCertificate(string(cert)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ca.ResetCertificate)
	t.Setenv("MITA_CADDY_CERT_DIR", root)
	for file, content := range map[string][]byte{"example.com.crt": cert, "example.com.key": pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})} {
		path := filepath.Join(root, file)
		if err := os.WriteFile(path, content, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func tcpListener(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

// Echo only authenticated traffic to the documentation address. No upstream network is used.
func testRouter(t *testing.T) int {
	t.Helper()
	l := tcpListener(t)
	p, err := net.ListenPacket("udp4", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	go func() {
		buf := make([]byte, 65536)
		for {
			n, remote, err := p.ReadFrom(buf)
			if err != nil {
				return
			}
			dest, _, err := socks5.DecodeUDPPacket(buf[:n])
			if err == nil && dest.String() == "192.0.2.1:443" {
				_, _ = p.WriteTo(buf[:n], remote)
			}
		}
	}()
	verifier := auth.NewAuthenticator([]auth.AuthUser{{User: "mita", Pass: "fixture-password"}})
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(20 * time.Second))
				dst, cmd, user, err := socks5.ServerHandshake(c, verifier)
				if err != nil || user != "mita" {
					return
				}
				if cmd == socks5.CmdUDPAssociate {
					_, _ = io.Copy(io.Discard, c)
					return
				}
				if dst.String() == "192.0.2.1:443" {
					_, _ = io.Copy(c, c)
				}
			}()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port
}

func exercise(t *testing.T, proxy C.Proxy) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	target := C.Metadata{DstIP: netip.MustParseAddr("192.0.2.1"), DstPort: 443, NetWork: C.TCP}
	conn, err := proxy.DialContext(ctx, &target)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(4 * time.Second))
	if _, err := io.WriteString(conn, "hello"); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 1024)
	if _, err := io.ReadFull(conn, b[:5]); err != nil || string(b[:5]) != "hello" {
		t.Fatalf("TCP echo: %v", err)
	}
	target.NetWork = C.UDP
	packet, err := proxy.ListenPacketContext(ctx, &target)
	if err != nil {
		t.Fatal(err)
	}
	defer packet.Close()
	_ = packet.SetDeadline(time.Now().Add(4 * time.Second))
	if _, err := packet.WriteTo([]byte("world"), target.UDPAddr()); err != nil {
		t.Fatal(err)
	}
	n, _, err := packet.ReadFrom(b)
	if err != nil || string(b[:n]) != "world" {
		t.Fatalf("UDP echo: %v", err)
	}
}

func TestMigration(t *testing.T) {
	root := t.TempDir()
	testCertificate(t, root)
	router := testRouter(t)
	l := tcpListener(t)
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	u, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hyPort := u.LocalAddr().(*net.UDPAddr).Port
	u.Close()
	t.Setenv("MITA_MIERU_LISTEN_PORTS", strconv.Itoa(port))
	settings := map[string]any{"public_mieru_host": "example.com", "hysteria2_host": "127.0.0.1", "public_mieru_port": port, "hysteria2_sni": "ignored.example", "hysteria2_enabled": true, "hysteria2_port": hyPort, "router_password": "fixture-password", "routing_final": "block"}
	account := "dev_" + rand.Text()[:12]
	cred := &publicapi.Credential{Username: account, Password: "device:<&>secret", Label: "Phone"}
	user := publicapi.ProfileUser{Username: "alice", Password: "retired"}
	profile := publicapi.Profile(user, cred, publicapi.ProfileSettings{Options: connections.Options{PublicHost: "example.com", PublicPort: port, Hy2Enabled: true, Hy2Port: hyPort, Hy2Host: "127.0.0.1"}})
	users := []map[string]any{{"username": user.Username, "password": user.Password, "legacy_enabled": false, "device_limit": 2, "token": "abcdefghijklmnopqrstuv", "devices": []any{map[string]any{"hwid": "existing-device", "id": "0123456789abcdef", "mita_username": account, "password": cred.Password, "model": "Phone", "last_seen": "2026-01-01", "first_seen": "2026-01-01"}}}}
	hour := time.Now().Unix() / 3600
	for name, data := range map[string]any{
		"users.json": users, "settings.json": settings,
		"hysteria2-traffic.json": map[string]any{"version": 3, "hours": map[string]any{account: map[int64][]int{hour: {11, 22}}}},
	} {
		if err := store.Write(filepath.Join(root, name), py.Marshal(data)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := mieru.Initialize(root, true); err != nil {
		t.Fatal(err)
	}
	start := time.Now().Add(-2 * time.Hour).Truncate(time.Hour).UnixMilli()
	dump, err := proto.Marshal(&pb.AllMetrics{Groups: []*pb.MetricGroup{{
		Name:    proto.String("user - " + account),
		Metrics: []*pb.Metric{{Name: proto.String(metrics.UserMetricDownloadBytes), Type: pb.MetricType_COUNTER_TIME_SERIES.Enum(), Value: proto.Int64(1234), History: []*pb.History{{TimeUnixMilli: proto.Int64(start), Delta: proto.Int64(1234), RollUp: pb.RollUpLabel_ROLL_UP_TO_HOUR.Enum()}}}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "mita-state")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "metrics.pb"), dump, 0600); err != nil {
		t.Fatal(err)
	}
	engine, err := open(root, "127.0.0.1", router)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := engine.Close(); err != nil {
			t.Error(err)
		}
	}()
	if len(engine.current.config.Users) != 1 || !engine.current.config.Router {
		t.Fatal("disabled legacy account or router was lost")
	}
	history := traffic.MieruHistory(account)
	if len(history) != 1 || history[0][0] != start || history[0][2] != 1234 {
		t.Fatal("Mieru history was not imported", history)
	}
	server := &publicapi.Server{DataDir: root, Users: filepath.Join(root, "users.json"), Reload: engine.Reload}
	subscribe := func(hwid string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/sub/abcdefghijklmnopqrstuv?raw=1", nil)
		req.Header.Set("X-HWID", hwid)
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		return rec
	}
	if rec := subscribe("existing-device"); rec.Code != 200 || rec.Body.String() != profile {
		t.Fatal("old subscription changed", rec.Code)
	}
	if rec := subscribe(""); rec.Code != 404 || rec.Header().Get("x-hwid-not-supported") != "true" {
		t.Fatal("legacy access enabled")
	}
	var cfg struct{ Proxies []map[string]any }
	if err := yaml.Unmarshal([]byte(profile), &cfg); err != nil || len(cfg.Proxies) != 2 {
		t.Fatal("invalid subscription", err)
	}
	for _, node := range cfg.Proxies {
		t.Run(node["type"].(string), func(t *testing.T) {
			node["server"] = "127.0.0.1"
			proxy, err := adapter.ParseProxy(node)
			if err != nil {
				t.Fatal(err)
			}
			defer proxy.Close()
			exercise(t, proxy)
		})
	}
	if t.Failed() {
		return
	}
	var down, up int64
	for _, row := range traffic.MieruHistory(account) {
		down += row[2]
		up += row[3]
	}
	if down <= 1234 || up == 0 {
		t.Fatal("missing Mieru history or new traffic", down, up)
	}
	current := engine.current
	if err := engine.CheckPorts(current.config.Options, false); err != nil {
		t.Fatal("current listeners reported as occupied", err)
	}
	swap := current.config.Options
	disabled := false
	swap.MieruEnabled = &disabled
	swap.AnyTLSEnabled, swap.AnyTLSPort = true, port
	if err := engine.CheckPorts(swap, false); err != nil || current != engine.current {
		t.Fatal("could not reuse the Mieru TCP port without disrupting listeners", err)
	}
	_, last := engine.Clients()
	if last[account] != "127.0.0.1" {
		t.Fatal("missing Hysteria client IP", last)
	}
	for i := 0; i < 2; i++ {
		if err := engine.flush(); err != nil {
			t.Fatal(err)
		}
		state, err := hysteria.History(root)
		if err != nil {
			t.Fatal(err)
		}
		rows := traffic.HysteriaHistory(state, account, time.Now().Unix())
		var totalDown, totalUp int64
		for _, row := range rows {
			totalDown += row[2]
			totalUp += row[3]
		}
		if totalDown != 21 || totalUp != 32 {
			t.Fatalf("lost or duplicated Hysteria traffic: %v", rows)
		}
	}
	t.Run("protocol selection", func(t *testing.T) {
		testProtocols(t, root, account, engine, settings, func() string { return subscribe("existing-device").Body.String() })
	})
	first := subscribe("another-device")
	if first.Code != 200 || len(engine.current.config.Users) != 2 || first.Body.String() == profile || first.Body.String() != subscribe("another-device").Body.String() {
		t.Fatal("HWID registration failed", first.Code)
	}
	if rec := subscribe("extra-device"); rec.Code != 404 || rec.Header().Get("x-hwid-limit") != "true" {
		t.Fatal("HWID limit not enforced")
	}
	if subscribe("existing-device").Body.String() != profile {
		t.Fatal("registration changed an existing profile")
	}
	blocked, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer blocked.Close()
	settings["hysteria2_port"] = blocked.LocalAddr().(*net.UDPAddr).Port
	current = engine.current
	next := current.config.Options
	next.Hy2Port = blocked.LocalAddr().(*net.UDPAddr).Port
	if err := engine.CheckPorts(next, false); err == nil || current != engine.current {
		t.Fatal("port check failed to preserve the active listeners", err)
	}
	if err := store.Write(filepath.Join(root, "settings.json"), py.Marshal(settings)); err != nil {
		t.Fatal(err)
	}
	var conflicts connections.PortConflicts
	if ok, _, err := engine.Reload(); ok || !errors.As(err, &conflicts) || len(conflicts) != 1 || conflicts[0].Port != next.Hy2Port || engine.current == nil || engine.current.config.Hy2Port != hyPort {
		t.Fatal("failed bind did not report the occupied port and roll back", err)
	}
	settings["hysteria2_port"] = hyPort
	var before []map[string]json.RawMessage
	var conf map[string]json.RawMessage
	saved, err := os.ReadFile(filepath.Join(root, "users.json"))
	if err != nil || json.Unmarshal(saved, &before) != nil || json.Unmarshal(py.Marshal(settings), &conf) != nil {
		t.Fatal("fixture")
	}
	if err := store.Write(filepath.Join(root, "settings.json"), py.Marshal(settings)); err != nil {
		t.Fatal(err)
	}
	if _, err := mieru.ApplyUserState(root, []map[string]json.RawMessage{}, before, conf, engine.Reload); err != nil {
		t.Fatal(err)
	}
	if len(engine.current.listeners) != 0 {
		t.Fatal("listeners open with no authorized devices")
	}
}

func testProtocols(t *testing.T, root, account string, e *Engine, settings map[string]any, subscribe func() string) {
	saved := py.Marshal(settings)
	restore := func() {
		if err := store.Write(filepath.Join(root, "settings.json"), saved); err != nil {
			t.Error(err)
		}
		if _, _, err := e.Reload(); err != nil {
			t.Error(err)
		}
	}
	defer restore()
	cfg := map[string]any{}
	if err := json.Unmarshal(saved, &cfg); err != nil {
		t.Fatal(err)
	}
	reload := func() {
		if err := store.Write(filepath.Join(root, "settings.json"), py.Marshal(cfg)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := e.Reload(); err != nil {
			t.Fatal(err)
		}
	}
	cfg["mieru_enabled"] = false
	reload()
	if len(e.current.listeners) != 1 || e.HysteriaStatus()["running"] != true {
		t.Fatal("Hysteria alone not running")
	}
	m, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(e.current.config.Ports[0]))
	if err != nil {
		t.Fatal("disabled Mieru did not release its port", err)
	}
	m.Close()
	cfg["mieru_enabled"] = true
	cfg["inbound_secret"] = rand.Text()
	var listeners []io.Closer
	for _, name := range []string{"vless", "naive", "anytls", "sudoku"} {
		var l net.Listener
		if name == "sudoku" {
			var udp net.PacketConn
			l, udp = tcpAndUDP(t)
			listeners = append(listeners, udp)
		} else {
			l = tcpListener(t)
		}
		listeners = append(listeners, l)
		cfg[name+"_enabled"] = true
		cfg[name+"_port"] = l.Addr().(*net.TCPAddr).Port
	}
	for _, l := range listeners {
		l.Close()
	}
	reload()
	profile := subscribe()
	var parsed struct{ Proxies []map[string]any }
	if err := yaml.Unmarshal([]byte(profile), &parsed); err != nil || len(parsed.Proxies) != 6 || len(e.current.listeners) != 6 {
		t.Fatal("six protocols expected", err)
	}
	for _, node := range parsed.Proxies[2:] {
		t.Run(node["type"].(string), func(t *testing.T) {
			node["server"] = "127.0.0.1"
			if node["type"] == "naive" {
				cert, err := os.ReadFile(filepath.Join(root, "example.com.crt"))
				if err != nil {
					t.Fatal(err)
				}
				node["ca"] = string(cert)
			}
			proxy, err := adapter.ParseProxy(node)
			if err != nil {
				t.Fatal(err)
			}
			defer proxy.Close()
			c := e.counters[account]
			up, down := c.up.Load(), c.down.Load()
			exercise(t, proxy)
			deadline := time.Now().Add(time.Second)
			for c.up.Load()-up < 10 || c.down.Load()-down < 10 {
				if time.Now().After(deadline) {
					t.Fatal("TCP or UDP bytes missing for the device")
				}
				time.Sleep(time.Millisecond)
			}
		})
	}
	if t.Failed() {
		return
	}
	t.Run("Caddy renewal", func(t *testing.T) {
		old := e.current
		key := filepath.Join(root, "example.com.key")
		write := func(path, contents string) {
			t.Helper()
			if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
				t.Fatal(err)
			}
		}
		for _, ext := range []string{".key", ".crt"} {
			content, err := os.ReadFile(filepath.Join(root, "example.com"+ext))
			if err != nil {
				t.Fatal(err)
			}
			write(filepath.Join(root, "wrong.example"+ext), string(content))
		}
		if _, _, err := caddyCertificate("wrong.example"); err == nil {
			t.Fatal("accepted the wrong hostname")
		}
		bad, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		der, err := x509.MarshalPKCS8PrivateKey(bad)
		if err != nil {
			t.Fatal(err)
		}
		defer write(key, old.config.TLS.key)
		write(key, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})))
		if err := e.refreshTLS(); err == nil || e.current != old {
			t.Fatal("mismatched Caddy key displaced active listeners")
		}
		write(key, old.config.TLS.key+"\n")
		if err := e.refreshTLS(); err != nil || e.current == old || len(e.current.listeners) != 6 {
			t.Fatal("valid Caddy renewal failed", err)
		}
	})
	if _, _, err := e.Restart(); err != nil {
		t.Fatal(err)
	}
	if profile != subscribe() {
		t.Fatal("credentials changed on restart")
	}
}
