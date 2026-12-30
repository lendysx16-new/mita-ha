package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"syscall"
	"time"

	"mita/helper/connections"
	"mita/helper/geo"
	"mita/helper/mieru"
	"mita/helper/py"
	"mita/helper/settings"
	"mita/helper/store"
)

func routingConfigured(cfg object) bool {
	var egress object
	_ = json.Unmarshal(cfg["egress"], &egress)
	final := stringValue(cfg["routing_final"])
	return py.Truthy(cfg["outbounds"]) || py.Truthy(egress["rules"]) || (final != "" && final != "direct")
}

func restartRequired(root string, cfg object) bool {
	raw, err := store.Read(filepath.Join(root, "mita-applied-outbounds.json"), json.RawMessage("null"), false)
	if err != nil {
		return false
	}
	var applied object
	if json.Unmarshal(raw, &applied) != nil || !py.IsString(applied["egress"]) {
		return false
	}
	active := routingConfigured(cfg) && syscall.Access("/usr/local/bin/awgm-box", 1) == nil
	return active != (string(applied["router"]) == "true")
}

func inboundChanged(updated, previous object) bool {
	for _, name := range connections.Names {
		enabled := name + "_enabled"
		on := string(getOr(updated, enabled, name == "mieru")) == "true"
		if on != (string(getOr(previous, enabled, name == "mieru")) == "true") {
			return true
		}
		if on && name != "mieru" && !bytes.Equal(updated[name+"_port"], previous[name+"_port"]) {
			return true
		}
	}
	for _, key := range []string{"log_level", "prefer_ipv4", "public_mieru_host", "inbound_secret"} {
		if !bytes.Equal(updated[key], previous[key]) {
			return true
		}
	}
	return false
}

func connectionError(w http.ResponseWriter, err error) {
	var conflicts connections.PortConflicts
	if errors.As(err, &conflicts) {
		reply(w, http.StatusConflict, map[string]any{"error": conflicts.Error(), "port_conflicts": conflicts})
		return
	}
	fail(w, 503, "Mihomo settings reload failed: "+err.Error())
}

func (s *Server) checkPorts(w http.ResponseWriter, body, previous, updated object, options connections.Options) bool {
	if s.CheckIngressPorts == nil {
		return true
	}
	for _, name := range connections.Names {
		if body[name+"_enabled"] != nil || body[name+"_port"] != nil || body["public_mieru_port"] != nil {
			newPublicPort := !bytes.Equal(previous["public_mieru_port"], updated["public_mieru_port"])
			if err := s.CheckIngressPorts(options, newPublicPort); err != nil {
				connectionError(w, err)
				return false
			}
			break
		}
	}
	return true
}

func (s *Server) updateSettings(w http.ResponseWriter, r *http.Request) {
	body, err := readLimitedBody(r, 4*1024*1024)
	if err != nil {
		nativeError(w, err, 503)
		return
	}
	forward := func() {
		if s.Backend == nil {
			fail(w, 503, "routing coordinator unavailable")
			return
		}
		raw := py.Marshal(body)
		r.Body = io.NopCloser(bytes.NewReader(raw))
		r.ContentLength = int64(len(raw))
		r.TransferEncoding = nil
		w.Header().Del("Cache-Control")
		s.Backend.ServeHTTP(w, r)
	}
	if s.Routing != nil {
		s.updateRoutingSettings(w, r, body)
		return
	}
	for _, key := range []string{"egress", "geo_sources", "routing_final", "postgres_outbound"} {
		if _, ok := body[key]; ok {
			forward()
			return
		}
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
	path := filepath.Join(s.DataDir, "settings.json")
	previous, err := loadObject(path)
	if err != nil {
		nativeError(w, err, 503)
		return
	}
	if _, ok := body["postgres_dsn"]; ok && py.Truthy(previous["postgres_outbound"]) {
		_ = lease.Close()
		lease = nil
		forward()
		return
	}
	plan, err := settings.Update(settings.UpdateRequest{
		Body: py.Marshal(body), Settings: py.Marshal(previous),
		Downloaded: json.RawMessage("{}"), DataDir: s.DataDir,
	})
	if err != nil {
		nativeError(w, err, 503)
		return
	}
	if plan.RoutingChanged {
		_ = lease.Close()
		lease = nil
		forward()
		return
	}
	var updated object
	if err := json.Unmarshal(py.Marshal(plan.Settings), &updated); err != nil || updated == nil {
		fail(w, 503, "invalid settings update")
		return
	}
	if !s.checkPorts(w, body, previous, updated, plan.Connections) {
		return
	}
	public, err := PublicSettings(updated)
	if err != nil {
		nativeError(w, err, 503)
		return
	}
	reloadNeeded := inboundChanged(updated, previous)
	output := ""
	if reloadNeeded {
		users, err := loadUsers(s.DataDir)
		if err != nil {
			nativeError(w, err, 503)
			return
		}
		output, err = mieru.ApplySettingsState(s.DataDir, users, updated, previous, s.ReloadIngress)
		if err != nil {
			connectionError(w, err)
			return
		}
	} else if err := store.Write(path, py.Marshal(updated)); err != nil {
		nativeError(w, err, 503)
		return
	}
	reply(w, 200, map[string]any{
		"settings": public, "restart_required": restartRequired(s.DataDir, updated),
		"mita_reloaded": reloadNeeded, "mita_output": output,
	})
}

func (s *Server) updateRoutingSettings(w http.ResponseWriter, r *http.Request, body object) {
	s.tryRoutingSettings(w, r, body, true)
}
func (s *Server) tryRoutingSettings(w http.ResponseWriter, r *http.Request, body object, retry bool) {
	path := filepath.Join(s.DataDir, "settings.json")
	current, err := loadObject(path)
	if err != nil {
		nativeError(w, err, 503)
		return
	}
	downloaded, err := geo.Prefetch(geo.PrefetchRequest{Body: py.Marshal(body), Settings: py.Marshal(current), DataDir: s.DataDir})
	if err != nil {
		nativeError(w, err, 503)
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
			lease.Close()
		}
	}()
	previous, err := loadObject(path)
	if err != nil {
		nativeError(w, err, 503)
		return
	}
	_, names, err := routingEntries(previous)
	if err != nil {
		nativeError(w, err, 503)
		return
	}
	plan, err := settings.Update(settings.UpdateRequest{Body: py.Marshal(body), Settings: py.Marshal(previous),
		Downloaded: py.Marshal(downloaded), OutboundNames: names, DataDir: s.DataDir})
	if retry && err == settings.ErrGeoChanged {
		lease.Close()
		lease = nil
		s.tryRoutingSettings(w, r, body, false)
		return
	}
	if err != nil {
		nativeError(w, err, 503)
		return
	}
	var updated object
	if json.Unmarshal(py.Marshal(plan.Settings), &updated) != nil || updated == nil {
		fail(w, 503, "invalid settings update")
		return
	}
	if !s.checkPorts(w, body, previous, updated, plan.Connections) {
		return
	}
	public, err := PublicSettings(updated)
	if err != nil {
		nativeError(w, err, 503)
		return
	}
	reloadNeeded := inboundChanged(updated, previous)
	var users []object
	if reloadNeeded {
		users, err = loadUsers(s.DataDir)
		if err != nil {
			nativeError(w, err, 503)
			return
		}
	}
	if plan.RoutingChanged {
		if err := s.Routing.Apply(updated, previous); err != nil {
			nativeError(w, err, 503)
			return
		}
	}
	output := ""
	if reloadNeeded {
		output, err = mieru.ApplySettingsState(s.DataDir, users, updated, previous, s.ReloadIngress)
		if err != nil {
			if plan.RoutingChanged {
				if rollback := s.Routing.Apply(previous, updated); rollback != nil {
					fail(w, 503, "Mieru reload and routing rollback failed: "+err.Error())
					return
				}
			}
			connectionError(w, err)
			return
		}
	} else if !plan.RoutingChanged {
		if err := store.Write(path, py.Marshal(updated)); err != nil {
			nativeError(w, err, 503)
			return
		}
	}
	if plan.RoutingChanged {
		s.Routing.prune(updated)
	}
	reply(w, 200, map[string]any{"settings": public, "restart_required": restartRequired(s.DataDir, updated),
		"mita_reloaded": reloadNeeded, "mita_output": output})
}
