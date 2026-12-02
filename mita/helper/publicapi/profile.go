package publicapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mita/helper/mieru"
	"mita/helper/py"
	"mita/helper/store"
)

type record = map[string]json.RawMessage

func profileText(raw json.RawMessage) string {
	value, _ := py.String(raw)
	return value
}

func profileDeviceName(device record) string {
	model := strings.TrimSpace(profileText(device["model"]))
	if model != "" {
		return model
	}
	name := strings.TrimSpace(profileText(device["os"]))
	version := strings.TrimSpace(profileText(device["os_version"]))
	if name != "" {
		if version != "" {
			return name + " " + version
		}
		return name
	}
	id := []rune(profileText(device["id"]))
	return "Device " + string(id[:min(len(id), 6)])
}

func (s *Server) resolveProfile(ctx context.Context, token string, headers http.Header, yaml bool) (ProfileUser, *Credential, ProfileSettings, map[string]string, int, string) {
	var user ProfileUser
	var cfg ProfileSettings
	response := map[string]string{}
	unavailable := func() (ProfileUser, *Credential, ProfileSettings, map[string]string, int, string) {
		return user, nil, cfg, response, 503, "subscription service unavailable"
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	lease, err := store.LockDirectory(ctx, s.DataDir, yaml)
	if err != nil {
		return unavailable()
	}
	defer lease.Close()
	raw, err := store.Read(s.Users, json.RawMessage("[]"), true)
	if err != nil {
		return unavailable()
	}
	var users []record
	var identities []HWIDUser
	if json.Unmarshal(raw, &users) != nil || users == nil || json.Unmarshal(raw, &identities) != nil {
		return unavailable()
	}
	values := map[string]string{}
	if yaml {
		for _, key := range []string{"x-hwid", "x-device-os", "x-ver-os", "x-device-model", "user-agent"} {
			values[key] = headers.Get(key)
		}
	}
	plan, err := PlanHWID(HWIDRequest{Token: token, Users: identities, Headers: values}, time.Now())
	if err != nil {
		return unavailable()
	}
	if plan.Kind == "not-found" {
		return user, nil, cfg, response, 404, "subscription not found"
	}
	current := users[plan.UserIndex]
	if err := json.Unmarshal(py.Marshal(current), &user); err != nil || user.Username == "" {
		return unavailable()
	}
	rawSettings, err := store.Read(filepath.Join(s.DataDir, "settings.json"), json.RawMessage("{}"), true)
	if err != nil {
		return unavailable()
	}
	var settings record
	if json.Unmarshal(rawSettings, &settings) != nil || settings == nil {
		return unavailable()
	}
	if err := json.Unmarshal(rawSettings, &cfg); err != nil {
		return unavailable()
	}
	if !yaml {
		return user, nil, cfg, response, 200, ""
	}
	response["x-hwid-active"] = "true"
	switch plan.Kind {
	case "legacy":
		return user, nil, cfg, response, 200, ""
	case "required":
		response["x-hwid-not-supported"] = "true"
		return user, nil, cfg, response, 404, "HWID is required for this subscription"
	case "limit":
		response["x-hwid-max-devices-reached"] = "true"
		response["x-hwid-limit"] = "true"
		return user, nil, cfg, response, 404, "device limit reached"
	}
	var previous []record
	if json.Unmarshal(raw, &previous) != nil {
		return unavailable()
	}
	devices := []record{}
	if field, ok := current["devices"]; ok && json.Unmarshal(field, &devices) != nil {
		return unavailable()
	}
	var device record
	switch plan.Kind {
	case "existing":
		if plan.DeviceIndex < 0 || plan.DeviceIndex >= len(devices) {
			return unavailable()
		}
		device = devices[plan.DeviceIndex]
		for key, value := range plan.Metadata {
			if value != "" {
				device[key] = py.Marshal(value)
			}
		}
		device["last_seen"] = py.Marshal(plan.LastSeen)
	case "new":
		device = record{}
		for key, value := range plan.Device {
			device[key] = py.Marshal(value)
		}
		devices = append(devices, device)
	default:
		return unavailable()
	}
	current["devices"] = py.Marshal(devices)
	if plan.Kind == "new" {
		reload := s.Reload
		if reload == nil {
			reload = mieru.ReloadNative
		}
		if _, err := mieru.ApplyUserState(s.DataDir, users, previous, settings, reload); err != nil {
			return unavailable()
		}
	} else if err := store.Write(s.Users, py.Marshal(users)); err != nil {
		return unavailable()
	}
	credential := &Credential{
		Username: profileText(device["mita_username"]), Password: profileText(device["password"]),
		Label: profileDeviceName(device),
	}
	if credential.Username == "" || credential.Password == "" {
		return unavailable()
	}
	return user, credential, cfg, response, 200, ""
}

func (s *Server) serveProfile(w http.ResponseWriter, r *http.Request, kind, token string) {
	user, credential, cfg, headers, status, message := s.resolveProfile(r.Context(), token, r.Header, kind == "yaml")
	for key, value := range headers {
		w.Header().Set(key, value)
	}
	if status != 200 {
		if kind == "html" && status == 404 {
			page, err := os.ReadFile(filepath.Join(s.WebDir, "not-found.html"))
			if err == nil {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("X-Content-Type-Options", "nosniff")
				w.WriteHeader(404)
				_, _ = w.Write(page)
				return
			}
		}
		respondJSON(w, status, message)
		return
	}
	if kind == "yaml" {
		w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
		_, _ = w.Write([]byte(Profile(user, credential, cfg)))
		return
	}
	template, err := os.ReadFile(filepath.Join(s.WebDir, "subscription.html"))
	if errors.Is(err, os.ErrNotExist) {
		template, err = os.ReadFile("/app/subscription.html")
	}
	if err != nil {
		respondJSON(w, 500, "subscription page unavailable")
		return
	}
	page, err := Page(string(template), user, cfg, r.Header.Get("User-Agent"), s.Clients)
	if err != nil {
		respondJSON(w, 500, "subscription page unavailable")
		return
	}
	for key, value := range PageHeaders(page) {
		w.Header().Set(key, value)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(page))
}
