package ingress

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/enfein/mieru/v3/pkg/metrics"
	"github.com/metacubex/mihomo/adapter"
	"github.com/metacubex/mihomo/adapter/outbound"
	C "github.com/metacubex/mihomo/constant"
	"github.com/metacubex/mihomo/listener/inbound"
	"github.com/metacubex/mihomo/log"
	"github.com/metacubex/mihomo/tunnel"
	"github.com/metacubex/tls"

	"mita/helper/hysteria"
	"mita/helper/mieru"
	"mita/helper/ports"
	"mita/helper/py"
	"mita/helper/store"
	"mita/helper/traffic"
)

type account struct {
	Name, Password string
	AllowPrivateIP bool
}

type config struct {
	Ports      []string
	Users      map[string]account
	Router     bool
	PreferIPv4 bool
	HyPort     int
}

type Engine struct {
	root, listen   string
	mu             sync.Mutex
	current        *running
	routerPassword string
	routerPort     int
	generation     string
	counters       map[string]*counter
	level          atomic.Int32
	certificate    atomic.Pointer[tls.Certificate]
}

type listener interface {
	Name() string
	Listen(C.Tunnel) error
	Close() error
}

type running struct {
	config    config
	gateway   *gateway
	listeners []listener
}

type counter struct{ up, down atomic.Int64 }

var silenceConsole = sync.OnceFunc(func() { log.SetLevel(log.SILENT) })

func Open(root, listen string) (*Engine, error) { return open(root, listen, ports.Router) }

func open(root, listen string, routerPort int) (*Engine, error) {
	if err := loadHistory(root); err != nil {
		return nil, err
	}
	e := &Engine{root: root, routerPort: routerPort, listen: listen, generation: rand.Text(), counters: make(map[string]*counter)}
	silenceConsole()
	if _, _, err := e.Reload(); err != nil {
		return nil, err
	}
	return e, nil
}

func loadHistory(root string) error {
	dir := filepath.Join(root, "mita-state")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	path := filepath.Join(dir, "metrics.pb")
	metrics.SetMetricsDumpFilePath(path)
	if err := metrics.LoadMetricsFromDump(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read previous Mieru counters: %w", err)
	}
	if _, err := hysteria.History(root); err != nil {
		return err
	}
	return nil
}

func (e *Engine) load() (config, string, error) {
	var legacy struct {
		Users        []account
		PortBindings []struct{ Port int }
		Egress       json.RawMessage
		DNS          struct{ DualStack string }
		LoggingLevel string
	}
	var settings struct {
		Enabled  bool   `json:"hysteria2_enabled"`
		Port     int    `json:"hysteria2_port"`
		Password string `json:"router_password"`
	}
	var cfg config
	for name, target := range map[string]any{"mita-server.json": &legacy, "settings.json": &settings} {
		raw, err := store.Read(filepath.Join(e.root, name), nil, true)
		if err != nil {
			return cfg, "", err
		}
		if err := json.Unmarshal(raw, target); err != nil {
			return cfg, "", err
		}
	}
	if len(legacy.PortBindings) == 0 || legacy.Users == nil || settings.Password == "" {
		return cfg, "", errors.New("missing inbound settings")
	}
	cfg.Users = make(map[string]account)
	for _, user := range legacy.Users {
		if _, ok := cfg.Users[user.Name]; ok || user.Name == "" || user.Password == "" {
			return cfg, "", errors.New("invalid or duplicate inbound account")
		}
		cfg.Users[user.Name] = user
	}
	for _, b := range legacy.PortBindings {
		cfg.Ports = append(cfg.Ports, strconv.Itoa(b.Port))
	}
	cfg.Router = py.Truthy(legacy.Egress)
	cfg.PreferIPv4 = legacy.DNS.DualStack == "PREFER_IPv4"
	if settings.Enabled {
		cfg.HyPort = settings.Port
		if cfg.HyPort == 0 {
			cfg.HyPort = 443
		}
		if len(cfg.Users) > 0 {
			if err := e.refreshTLS(); err != nil {
				return cfg, "", fmt.Errorf("Hysteria 2 certificate: %w", err)
			}
		}
	}
	level := log.INFO
	if legacy.LoggingLevel == "WARN" {
		level = log.WARNING
	} else {
		_ = level.UnmarshalText([]byte(legacy.LoggingLevel))
	}
	e.level.Store(int32(level))
	return cfg, settings.Password, nil
}

func (e *Engine) prepare(cfg config) (*running, error) {
	g := newGateway(cfg)
	r := &running{config: cfg, gateway: g}
	if len(cfg.Users) == 0 {
		return r, nil
	}
	users := map[string]string{}
	for name, u := range cfg.Users {
		users[name] = u.Password

		if e.counters[name] == nil {
			e.counters[name] = &counter{}
		}
		g.counters[name] = e.counters[name]
	}
	m, err := inbound.NewMieru(&inbound.MieruOption{
		BaseOption: inbound.BaseOption{NameStr: "mieru", Listen: e.listen, Port: strings.Join(cfg.Ports, ",")},
		Transport:  "TCP", Users: users,
	})
	if err != nil {
		return nil, fmt.Errorf("Mieru configuration: %w", err)
	}
	r.listeners = append(r.listeners, m)
	if cfg.HyPort != 0 {
		r.listeners = append(r.listeners, &hyListener{engine: e, port: cfg.HyPort, users: cfg.Users})
	}
	return r, nil
}

func (r *running) start() error {
	for i, l := range r.listeners {
		if err := l.Listen(r.gateway); err != nil {
			r.listeners = r.listeners[:i]
			r.stop()
			return fmt.Errorf("start %s listener: %w", l.Name(), err)
		}
	}
	return nil
}

func (r *running) stop() {
	r.gateway.stop()
	for _, l := range r.listeners {
		_ = l.Close()
	}
}

// Reload runs under the same directory lock as the user/settings transaction.
func (e *Engine) Reload() (bool, string, error) {
	return e.reload(false)
}

func (e *Engine) Restart() (bool, string, error) {
	return e.reload(true)
}

func (e *Engine) reload(force bool) (bool, string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	cfg, password, err := e.load()
	if err != nil {
		return false, "", err
	}
	if e.routerPassword == "" {
		socks, err := outbound.NewSocks5(outbound.Socks5Option{Name: "router", Server: "127.0.0.1", Port: e.routerPort, UserName: "mita", Password: password, UDP: true})
		if err != nil {
			return false, "", err
		}
		tunnel.UpdateProxies(map[string]C.Proxy{"router": adapter.NewProxy(socks), "DIRECT": adapter.NewProxy(outbound.NewDirect())}, nil)
		tunnel.OnRunning()
		e.routerPassword = password
	} else if password != e.routerPassword {
		return false, "", errors.New("router credentials changed, restart required")
	}
	if !force && e.current != nil && reflect.DeepEqual(e.current.config, cfg) {
		return true, "Mihomo unchanged", nil
	}
	next, err := e.prepare(cfg)
	if err != nil {
		return false, "", err
	}
	previous := e.current
	if previous != nil {
		next.gateway.inherit(previous.gateway)
		previous.stop()
		e.current = nil
	}
	if err = next.start(); err == nil {
		if err = mieru.RecordApplied(e.root); err == nil {
			e.current = next
			return true, "Mihomo listeners updated", nil
		}
		next.stop()
	}
	if previous != nil {
		restored, restoreErr := e.prepare(previous.config)
		if restoreErr == nil {
			restoreErr = restored.start()
		}
		if restoreErr != nil {
			return false, "", fmt.Errorf("%w; restore listeners: %v", err, restoreErr)
		}
		e.current = restored
	}
	return false, "", err
}

func (e *Engine) HysteriaStatus() map[string]any {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.current == nil || len(e.current.listeners) < 2 {
		return map[string]any{"enabled": true, "running": false, "online": 0, "error": "Hysteria 2 listener inactive"}
	}
	_, _, online := e.current.gateway.clients()
	return map[string]any{"enabled": true, "running": true, "online": online, "error": ""}
}

func (e *Engine) Clients() (map[string][]string, map[string]string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.current == nil {
		return nil, nil
	}
	m, h, _ := e.current.gateway.clients()
	return m, h
}

func (e *Engine) flush() error {
	if err := metrics.DumpMetricsNow(); err != nil {
		return err
	}
	state, err := hysteria.History(e.root)
	if err != nil {
		return err
	}
	counters := map[string]json.RawMessage{}
	for name, c := range e.counters {
		if up, down := c.up.Load(), c.down.Load(); up != 0 || down != 0 {
			counters[name] = py.Marshal(map[string]int64{"tx": up, "rx": down})
		}
	}
	if len(counters) == 0 {
		return nil
	}
	updated, err := traffic.Checkpoint(state, counters, e.generation, time.Now().Unix())
	if err != nil {
		return err
	}
	return store.Write(filepath.Join(e.root, "hysteria2-traffic.json"), py.Marshal(updated))
}

func (e *Engine) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.current != nil {
		e.current.stop()
		e.current = nil
	}
	return e.flush()
}

func (e *Engine) Run(ctx context.Context) error {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	out, err := os.OpenFile(filepath.Join(e.root, "mita.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer out.Close()
	events := log.Subscribe()
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		for event := range events {
			if int32(event.LogLevel) >= e.level.Load() {
				fmt.Fprintf(out, "%s %s\n", strings.ToUpper(event.Type()), event.Payload)
			}
		}
	}()
	defer func() { log.UnSubscribe(events); <-drained }()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			lease, err := store.LockDirectory(ctx, e.root, true)
			if err != nil {
				return err
			}
			e.mu.Lock()
			if e.current != nil && e.current.config.HyPort != 0 && len(e.current.config.Users) > 0 {
				if tlsErr := e.refreshTLS(); tlsErr != nil {
					fmt.Fprintf(os.Stderr, "[mihomo] keeping current Hysteria 2 certificate: %v\n", tlsErr)
				}
			}
			err = e.flush()
			e.mu.Unlock()
			lease.Close()
			if err != nil {
				fmt.Fprintf(os.Stderr, "[mihomo] save traffic: %v\n", err)
			}
		}
	}
}
