package adminapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"mita/helper/database"
	"mita/helper/egress"
	"mita/helper/errs"
	"mita/helper/geo"
	"mita/helper/mieru"
	"mita/helper/outbound"
	"mita/helper/ports"
	"mita/helper/py"
	"mita/helper/store"
)

type RoutingController struct {
	Root      string
	Available bool
	bridge    *outbound.Bridge
	mu        sync.Mutex
	preview   sync.Mutex
	desired   json.RawMessage
	next      time.Time
	delay     time.Duration
	health    map[string]outbound.ProbeResult
	alerts    alertPublisher
}

func NewRoutingController(root string) *RoutingController {
	binary := "/usr/local/bin/awgm-box"
	return &RoutingController{
		Root: root, Available: syscall.Access(binary, 1) == nil,
		bridge: outbound.NewBridge(binary), delay: time.Second,
		health: map[string]outbound.ProbeResult{},
	}
}

func routingEntries(settings object) ([]outbound.ConfigEntry, []string, error) {
	entries := []outbound.ConfigEntry{}
	if py.Truthy(settings["outbounds"]) {
		if json.Unmarshal(settings["outbounds"], &entries) != nil || len(entries) > 32 {
			return nil, nil, errs.Invalidf("invalid outbound settings")
		}
	}
	names := make([]string, len(entries))
	for i := range entries {
		names[i] = entries[i].Name
		value, err := py.ParseValue(py.Marshal(entries[i].Outbound))
		if err != nil {
			return nil, nil, err
		}
		entries[i].Size = len(py.DumpsSorted(value))
	}
	return entries, names, nil
}

func routerPassword(cfg object, entries []outbound.ConfigEntry) string {
	if password := stringValue(cfg["router_password"]); password != "" {
		return password
	}
	passwords := []string{}
	for _, entry := range entries {
		passwords = append(passwords, entry.Password)
	}
	sort.Strings(passwords)
	values := make([]py.Value, len(passwords))
	for i, password := range passwords {
		values[i] = password
	}
	digest := sha256.Sum256(append([]byte("mita-router:"), py.DumpsSorted(values)...))
	return hex.EncodeToString(digest[:])[:32]
}

var ruleFile = regexp.MustCompile("^[0-9a-f]{32}\\.json$")

func (c *RoutingController) Config(cfg object) (json.RawMessage, error) {
	entries, names, err := routingEntries(cfg)
	if err != nil {
		return nil, err
	}
	policies, err := egress.Policies(cfg["egress"], names)
	if err != nil {
		return nil, err
	}
	final, err := egress.NormalizeFinal(cfg["routing_final"], names)
	if err != nil {
		return nil, err
	}
	var forward *outbound.Forward
	if via, dsn := stringValue(cfg["postgres_outbound"]), strings.TrimSpace(stringValue(cfg["postgres_dsn"])); via != "" && dsn != "" {
		target, err := database.ForwardTarget(dsn)
		if err != nil {
			return nil, err
		}
		host, hostOK := target[0].(string)
		port, portOK := target[1].(int)
		if !hostOK || !portOK {
			return nil, errors.New("invalid database forwarding target")
		}
		forward = &outbound.Forward{Outbound: via, Host: host, Port: port, Listen: ports.Forward}
	}
	var applied object
	raw, _ := store.Read(filepath.Join(c.Root, "mita-applied-outbounds.json"), json.RawMessage("{}"), false)
	_ = json.Unmarshal(raw, &applied)
	if !c.Available || (!routingConfigured(cfg) && string(applied["router"]) != "true") {
		if forward != nil {
			return nil, errs.Invalidf("the PostgreSQL connection uses an undefined outbound")
		}
		return nil, nil
	}
	paths := map[string]string{}
	var snapshots map[string]object
	_ = json.Unmarshal(cfg["geo_snapshots"], &snapshots)
	req := outbound.ConfigRequest{Entries: entries, Final: final, Password: routerPassword(cfg, entries), GeoPaths: paths, Postgres: forward}
	for _, policy := range policies {
		req.Policies = append(req.Policies, outbound.Policy{
			Action: policy.Action, ProxyNames: policy.ProxyNames, DomainNames: policy.DomainNames,
			IPRanges: policy.IPRanges, GeoURLs: policy.GeoURLs,
		})
		for _, url := range policy.GeoURLs {
			name := stringValue(snapshots[url]["file"])
			if ruleFile.MatchString(name) {
				path := filepath.Join(c.Root, "geo-cache", "rules", name)
				if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
					paths[url] = path
					continue
				}
			}
			return nil, errs.Invalidf("required Geo list unavailable; waiting for refresh")
		}
	}
	result, err := outbound.BuildConfig(req)
	if err != nil {
		return nil, err
	}
	return json.Marshal(result)
}

func (c *RoutingController) setDesired(config json.RawMessage) {
	c.desired = append(json.RawMessage(nil), config...)
	c.next, c.delay = time.Time{}, time.Second
}

func (c *RoutingController) Apply(updated, previous object) error {
	if _, ok := updated["router_password"]; !ok {
		data := make([]byte, 24)
		if _, err := rand.Read(data); err != nil {
			return err
		}
		updated["router_password"] = py.Marshal(base64.RawURLEncoding.EncodeToString(data))
	}
	config, err := c.Config(updated)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	old := c.desired
	if len(old) == 0 {
		old, _ = c.Config(previous)
	}
	err = c.bridge.Replace(config, old, func() error {
		return store.Write(filepath.Join(c.Root, "settings.json"), py.Marshal(updated))
	})
	if err != nil {
		c.setDesired(old)
		return err
	}
	c.setDesired(config)
	return nil
}

func (c *RoutingController) Start(cfg object) error {
	config, err := c.Config(cfg)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.setDesired(config)
	if len(config) > 0 {
		if err := c.bridge.Check(config); err != nil {
			return err
		}
		return c.bridge.Start(config)
	}
	return nil
}

func (c *RoutingController) Stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.setDesired(nil)
	c.bridge.Stop()
}

func (c *RoutingController) Running() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bridge.Running()
}

func (c *RoutingController) Run(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			c.mu.Lock()
			if len(c.desired) > 0 && !c.bridge.Running() && !now.Before(c.next) {
				if err := c.bridge.Start(c.desired); err != nil {
					c.delay = min(c.delay*2, time.Minute)
					c.next = time.Now().Add(c.delay)
					fmt.Fprintln(os.Stderr, "[web] awgm-box restart failed")
				} else {
					c.delay, c.next = time.Second, time.Time{}
				}
			}
			c.mu.Unlock()
		}
	}
}

func (c *RoutingController) prune(cfg object) {
	var snapshots map[string]object
	_ = json.Unmarshal(cfg["geo_snapshots"], &snapshots)
	used := map[string]bool{}
	for _, snapshot := range snapshots {
		used[stringValue(snapshot["file"])] = true
	}
	dir := filepath.Join(c.Root, "geo-cache", "rules")
	paths, _ := os.ReadDir(dir)
	for _, entry := range paths {
		if ruleFile.MatchString(entry.Name()) && !used[entry.Name()] {
			if info, err := entry.Info(); err == nil && info.Mode().IsRegular() && time.Since(info.ModTime()) > time.Hour {
				_ = os.Remove(filepath.Join(dir, entry.Name()))
			}
		}
	}
}

func (c *RoutingController) restart(ctx context.Context, cfg object, users []object) (string, error) {
	portsValue, ok := os.LookupEnv("MITA_MIERU_LISTEN_PORTS")
	if !ok {
		portsValue = "2022"
	}
	ports, err := mieru.Ports(portsValue)
	if err != nil {
		return "", err
	}
	managed, err := mieru.ManagedEgress(cfg, c.Available)
	if err != nil {
		return "", err
	}
	config, err := mieru.BuildConfig(users, cfg, ports, managed)
	if err != nil {
		return "", err
	}
	if err := store.Write(filepath.Join(c.Root, "mita-server.json"), py.Marshal(config)); err != nil {
		return "", err
	}
	socket := os.Getenv("MITA_CONTROL_SOCKET")
	if socket == "" {
		socket = filepath.Join(c.Root, "mita-control.sock")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	dialer := net.Dialer{}
	conn, err := dialer.DialContext(ctx, "unix", socket)
	if err != nil {
		return "", errors.New("Mita control service unavailable")
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	if _, err := conn.Write([]byte("restart\n")); err != nil {
		return "", err
	}
	var response struct {
		OK    bool
		Error string
	}
	if err := json.NewDecoder(conn).Decode(&response); err != nil || !response.OK {
		return "", errors.New("Mita restart failed")
	}
	if !routingConfigured(cfg) {
		c.Stop()
	}
	return "Mita restarted in its own container", nil
}

func (c *RoutingController) applyGeo(ctx context.Context, fresh json.RawMessage) error {
	lease, err := store.LockDirectory(ctx, c.Root, true)
	if err != nil {
		return err
	}
	defer lease.Close()
	previous, err := loadObject(filepath.Join(c.Root, "settings.json"))
	if err != nil {
		return err
	}
	merged := geo.Merge(geo.RefreshRequest{Settings: py.Marshal(previous), Fresh: fresh, DataDir: c.Root})
	if !merged.Changed {
		config, err := c.Config(previous)
		if err != nil {
			return err
		}
		c.mu.Lock()
		current := bytes.Equal(config, c.desired)
		c.mu.Unlock()
		if current {
			return nil
		}
	}
	updated := copyFields(previous)
	updated["geo_snapshots"] = py.Marshal(merged.Snapshots)
	if err := c.Apply(updated, previous); err != nil {
		return err
	}
	c.prune(updated)
	return nil
}

func (c *RoutingController) applySubscriptions(ctx context.Context, raw json.RawMessage) error {
	var results map[string]outbound.RefreshResult
	if err := json.Unmarshal(raw, &results); err != nil {
		return err
	}
	if len(results) == 0 {
		return nil
	}
	lease, err := store.LockDirectory(ctx, c.Root, true)
	if err != nil {
		return err
	}
	defer lease.Close()
	path := filepath.Join(c.Root, "settings.json")
	previous, err := loadObject(path)
	if err != nil {
		return err
	}
	plan := outbound.PlanRefresh(previous, results, py.ISOTime(time.Now()))
	if plan.Changed {
		if err := c.Apply(plan.Settings, previous); err == nil {
			return nil
		}
		plan.Settings = outbound.RollbackRefresh(plan.Settings, previous)
	}
	return store.Write(path, py.Marshal(plan.Settings))
}
