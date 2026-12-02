package adminapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os/exec"
	"path/filepath"
	"time"

	"mita/helper/hysteria"
	"mita/helper/store"
	"mita/helper/traffic"
)

func mitaCommand(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "/usr/bin/mita", args...).CombinedOutput()
}

func trafficState(root string) (object, error) {
	raw, err := store.Read(filepath.Join(root, "hysteria2-traffic.json"), json.RawMessage("{}"), false)
	if err != nil {
		return nil, err
	}
	var state object
	if json.Unmarshal(raw, &state) != nil || state == nil {
		return nil, errors.New("invalid Hysteria traffic state")
	}
	return hysteria.MigrateTraffic(state)
}

func (s *Server) traffic(w http.ResponseWriter, r *http.Request, match Match) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	lease, err := store.LockDirectory(ctx, s.DataDir, false)
	cancel()
	if err != nil {
		fail(w, 503, "state is busy")
		return
	}
	users, err := loadUsers(s.DataDir)
	var state object
	if err == nil {
		state, err = trafficState(s.DataDir)
	}
	lease.Close()
	if err != nil {
		fail(w, 503, "traffic state unavailable")
		return
	}
	run := s.MitaCommand
	if run == nil {
		run = mitaCommand
	}
	now := time.Now()
	if match.Name == "get_traffic" {
		raw, err := run(r.Context(), "get", "users")
		if err != nil {
			fail(w, 503, "Mieru traffic is unavailable")
			return
		}
		records := []traffic.User{}
		for _, user := range users {
			devices, err := userDevices(user)
			if err != nil {
				fail(w, 503, "invalid device list")
				return
			}
			record := traffic.User{Username: stringValue(user["username"])}
			for _, device := range devices {
				record.Devices = append(record.Devices, traffic.Device{
					ID: stringValue(device["id"]), Account: stringValue(device["mita_username"]),
					Name: stringValue(publicDevice(device)["name"]),
				})
			}
			records = append(records, record)
		}
		reply(w, 200, map[string]any{"users": traffic.View(records, traffic.ParseUsers(string(raw)), traffic.HysteriaRows(state, now.Unix()))})
		return
	}
	username, err := url.PathUnescape(match.Params["username"])
	if err != nil {
		fail(w, 400, "invalid username")
		return
	}
	var user object
	for _, candidate := range users {
		if stringValue(candidate["username"]) == username {
			user = candidate
			break
		}
	}
	if user == nil {
		fail(w, 404, "user not found")
		return
	}
	devices, err := userDevices(user)
	if err != nil {
		fail(w, 503, "invalid device list")
		return
	}
	accounts := []string{}
	if match.Name == "get_user_traffic" {
		accounts = append(accounts, username)
		for _, device := range devices {
			if account := stringValue(device["mita_username"]); account != "" {
				accounts = append(accounts, account)
			}
		}
	} else {
		for _, device := range devices {
			if stringValue(device["id"]) == match.Params["device_id"] {
				if account := stringValue(device["mita_username"]); account != "" {
					accounts = append(accounts, account)
				}
				break
			}
		}
		if len(accounts) == 0 {
			fail(w, 404, "device not found")
			return
		}
	}
	var rows [][]int64
	for _, account := range accounts {
		raw, err := run(r.Context(), "get", "users", "history", account)
		var history [][]int64
		if err != nil || json.Unmarshal(raw, &history) != nil || history == nil {
			fail(w, 503, "Daily traffic is unavailable. Try again.")
			return
		}
		rows = append(rows, history...)
		rows = append(rows, traffic.HysteriaHistory(state, account, now.Unix())...)
	}
	reply(w, 200, map[string]any{"buckets": traffic.History(rows, now.UnixMilli())})
}

