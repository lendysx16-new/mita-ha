package adminapi

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"mita/helper/errs"
	"mita/helper/outbound"
	"mita/helper/py"
	"mita/helper/store"
	"mita/helper/worker"
)

func findOutbound(settings object, name string) (object, bool) {
	var entries []object
	_ = json.Unmarshal(settings["outbounds"], &entries)
	for _, entry := range entries {
		if stringValue(entry["name"]) == name {
			return entry, true
		}
	}
	return nil, false
}

func (c *RoutingController) probe(ctx context.Context, name string) (outbound.ProbeResult, bool, error) {
	cfg, err := loadObject(filepath.Join(c.Root, "settings.json"))
	if err != nil {
		return outbound.ProbeResult{}, false, err
	}
	entry, exists := findOutbound(cfg, name)
	if !exists {
		return outbound.ProbeResult{}, false, nil
	}
	result, err := worker.Probe(ctx, py.Marshal(entry))
	if err != nil {
		return result, true, err
	}
	lease, err := store.LockDirectory(ctx, c.Root, false)
	if err != nil {
		return result, true, err
	}
	defer lease.Close()
	latest, err := loadObject(filepath.Join(c.Root, "settings.json"))
	if err != nil {
		return result, true, err
	}
	current, exists := findOutbound(latest, name)
	if exists && sameValue(entry, current) {
		c.mu.Lock()
		c.health[name] = result
		c.mu.Unlock()
	}
	return result, exists, nil
}

func sameValue(a, b any) bool {
	var left, right any
	return json.Unmarshal(py.Marshal(a), &left) == nil && json.Unmarshal(py.Marshal(b), &right) == nil && reflect.DeepEqual(left, right)
}

func (c *RoutingController) candidate(ctx context.Context, config object) (outbound.ProbeResult, error) {
	if !c.preview.TryLock() {
		return outbound.ProbeResult{}, errs.Delivery{Msg: "another unsaved server is being tested"}
	}
	defer c.preview.Unlock()
	if _, err := outbound.Commands["subscription-validate-outbound"](py.Marshal(map[string]any{"outbound": config})); err != nil {
		return outbound.ProbeResult{}, err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return outbound.ProbeResult{}, err
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	random := make([]byte, 24)
	if _, err := rand.Read(random); err != nil {
		return outbound.ProbeResult{}, err
	}
	password := base64.RawURLEncoding.EncodeToString(random)
	config = copyFields(config)
	config["tag"] = py.Marshal("candidate")
	kind := "outbounds"
	if protocol := stringValue(config["type"]); protocol == "awg" || protocol == "masque-client" {
		kind = "endpoints"
	}
	raw := py.Marshal(map[string]any{
		"inbounds": []map[string]any{{"type": "socks", "tag": "probe", "listen": "127.0.0.1", "listen_port": port,
			"users": []map[string]string{{"username": "mita", "password": password}}}},
		kind: []object{config}, "route": map[string]string{"final": "candidate"},
	})
	bridge := outbound.NewBridge("/usr/local/bin/awgm-box")
	defer bridge.Stop()
	if err := bridge.Check(raw); err != nil {
		return outbound.ProbeResult{}, errs.Invalidf("%s", err.Error())
	}
	if err := bridge.Start(raw); err != nil {
		return outbound.ProbeResult{}, errs.Delivery{Msg: "could not start outbound preview"}
	}
	return worker.Probe(ctx, py.Marshal(outbound.ProbeEntry{Port: port, Password: password}))
}

func (s *Server) routingRoute(w http.ResponseWriter, r *http.Request, match Match) {
	c := s.Routing
	if match.Name == "get_state" {
		s.nativeState(w, r)
		return
	}
	if match.Name != "restart_mita" && !c.Available {
		fail(w, 404, "outbounds are only available in the Linux image")
		return
	}
	name, err := url.PathUnescape(match.Params["name"])
	if err != nil {
		fail(w, 400, "invalid outbound name")
		return
	}
	if match.Name == "test_outbound" {
		result, found, err := c.probe(r.Context(), name)
		if err != nil {
			nativeError(w, err, 503)
		} else if !found {
			fail(w, 404, "outbound not found")
		} else {
			reply(w, 200, map[string]any{"health": result})
		}
		return
	}
	body := object{}
	if match.Name == "add_outbound" || match.Name == "update_outbound" || match.Name == "test_outbound_candidate" {
		body, err = readLimitedBody(r, 3*64*1024)
		if err != nil {
			nativeError(w, err, 503)
			return
		}
	}
	if match.Name == "test_outbound_candidate" {
		config, _, err := outbound.ParseOutbound(body["config"])
		if err != nil {
			nativeError(w, err, 503)
			return
		}
		result, err := c.candidate(r.Context(), config)
		if err != nil {
			nativeError(w, err, 503)
			return
		}
		reply(w, 200, map[string]any{"health": result})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	lease, err := store.LockDirectory(ctx, s.DataDir, true)
	if err != nil {
		fail(w, 503, "state is busy")
		return
	}
	defer func() {
		if lease != nil {
			_ = lease.Close()
		}
	}()
	cfg, err := loadObject(filepath.Join(s.DataDir, "settings.json"))
	if err != nil {
		nativeError(w, err, 503)
		return
	}
	if match.Name == "restart_mita" {
		users, err := loadUsers(s.DataDir)
		if err != nil {
			nativeError(w, err, 503)
			return
		}
		output, err := c.restart(r.Context(), cfg, users)
		if err != nil {
			fail(w, 503, "Mita restart failed: "+err.Error())
			return
		}
		reply(w, 200, map[string]any{"restarted": true, "mita_output": output})
		return
	}
	action := map[string]string{"add_outbound": "add", "update_outbound": "update", "delete_outbound": "delete"}[match.Name]
	plan, err := outbound.PlanMutation(outbound.MutationRequest{Action: action, Name: name, Body: body, Settings: cfg, Now: py.ISOTime(time.Now())})
	if err != nil {
		nativeError(w, err, 503)
		return
	}
	if plan.NotFound != "" {
		fail(w, 404, plan.NotFound)
		return
	}
	var public object
	if action != "delete" {
		public, err = PublicOutbound(plan.Entry)
		if err != nil {
			nativeError(w, err, 503)
			return
		}
	}
	if err := c.Apply(plan.Settings, cfg); err != nil {
		nativeError(w, err, 503)
		return
	}
	pending := restartRequired(s.DataDir, plan.Settings)
	lease.Close()
	lease = nil
	if action == "delete" {
		c.mu.Lock()
		delete(c.health, name)
		c.mu.Unlock()
		reply(w, 200, map[string]any{"deleted": name, "restart_required": pending})
		return
	}
	name = stringValue(plan.Entry["name"])
	result, found, err := c.probe(r.Context(), name)
	var health any
	if err == nil && found {
		health = result
	}
	status := 200
	if action == "add" {
		status = 201
	} else {
		pending = false
	}
	reply(w, status, map[string]any{"outbound": public, "restart_required": pending, "health": health})
}

func (s *Server) nativeState(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	lease, err := store.LockDirectory(ctx, s.DataDir, false)
	if err != nil {
		fail(w, 503, "state is busy")
		return
	}
	defer func() {
		if lease != nil {
			_ = lease.Close()
		}
	}()
	cfg, err := loadObject(filepath.Join(s.DataDir, "settings.json"))
	if err != nil {
		nativeError(w, err, 503)
		return
	}
	users, err := loadUsers(s.DataDir)
	if err != nil {
		nativeError(w, err, 503)
		return
	}
	projected := []object{}
	for _, user := range users {
		value, err := PublicUser(user, cfg)
		if err != nil {
			nativeError(w, err, 503)
			return
		}
		projected = append(projected, value)
	}
	settings, err := PublicSettings(cfg)
	if err != nil {
		nativeError(w, err, 503)
		return
	}
	c := s.Routing
	raw, _ := c.Config(cfg)
	var router object
	_ = json.Unmarshal(raw, &router)
	c.mu.Lock()
	health := map[string]outbound.ProbeResult{}
	for name, result := range c.health {
		if _, exists := findOutbound(cfg, name); exists {
			health[name] = result
		}
	}
	running := c.bridge.Running()
	c.mu.Unlock()
	geoStatus := map[string]object{}
	for _, kind := range []string{"geosite", "geoip"} {
		meta, err := loadObject(filepath.Join(s.DataDir, "geo-cache", kind+".json"))
		if err == nil && py.Truthy(meta["url"]) {
			geoStatus[kind] = object{"url": meta["url"], "downloaded_at": getOr(meta, "downloaded_at", nil), "bytes": getOr(meta, "bytes", nil)}
		}
	}
	pending := restartRequired(s.DataDir, cfg)
	lease.Close()
	lease = nil
	ipsDone := make(chan struct{})
	go func() {
		defer close(ipsDone)
		s.addClientIPs(r.Context(), users, projected, cfg)
	}()
	hy := hysteriaStatus(r.Context(), cfg)
	<-ipsDone
	reply(w, 200, map[string]any{"users": projected, "settings": settings, "outbound_enabled": true,
		"sing_box_available": c.Available, "sing_box_running": running, "outbound_health": health,
		"restart_pending": pending, "geo_dat": geoStatus, "routing_active": c.Available && routingConfigured(cfg),
		"sing_box_route": router["route"], "hysteria2": hy})
}

func hysteriaStatus(ctx context.Context, cfg object) map[string]any {
	if !py.Truthy(cfg["hysteria2_enabled"]) {
		return map[string]any{"enabled": false}
	}
	result := map[string]any{"enabled": true, "running": false, "online": 0, "error": ""}
	if _, err := os.Stat("/hysteria-config/hysteria2.yaml"); err != nil {
		result["error"] = "the Hysteria config was not written: the backend needs the hysteria-config volume from compose.yaml"
		return result
	}
	client := &http.Client{Timeout: 1500 * time.Millisecond, Transport: &http.Transport{Proxy: nil},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:9090/online", nil)
	if err == nil {
		req.Header.Set("Authorization", stringValue(cfg["hysteria2_stats_secret"]))
		resp, err := client.Do(req)
		if err == nil {
			defer resp.Body.Close()
			var online map[string]int
			if resp.StatusCode == 200 && json.NewDecoder(io.LimitReader(resp.Body, 1024*1024)).Decode(&online) == nil {
				count := 0
				for _, value := range online {
					count += value
				}
				result["running"], result["online"] = true, count
				return result
			}
		}
	}
	result["error"] = "Hysteria is not answering. Start it with docker compose --profile hysteria2 up -d and check docker compose logs hysteria2"
	return result
}
