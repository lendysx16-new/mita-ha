package adminapi

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"mita/helper/hysteria"
	"mita/helper/store"
	"mita/helper/traffic"
)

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
		state, err = hysteria.History(s.DataDir)
	}
	lease.Close()
	if err != nil {
		fail(w, 503, "traffic state unavailable")
		return
	}
	now := time.Now()
	if match.Name == "get_traffic" {
		rows := []traffic.Row{}
		records := []traffic.User{}
		for _, user := range users {
			devices, err := userDevices(user)
			if err != nil {
				fail(w, 503, "invalid device list")
				return
			}
			record := traffic.User{Username: stringValue(user["username"])}
			legacy := traffic.MieruRow(record.Username, now)
			if string(user["legacy_enabled"]) != "false" || legacy["last_active"] != "-" {
				rows = append(rows, legacy)
			}
			for _, device := range devices {
				rows = append(rows, traffic.MieruRow(stringValue(device["mita_username"]), now))
				record.Devices = append(record.Devices, traffic.Device{
					ID: stringValue(device["id"]), Account: stringValue(device["mita_username"]),
					Name: stringValue(publicDevice(device)["name"]),
				})
			}
			records = append(records, record)
		}
		reply(w, 200, map[string]any{"users": traffic.View(records, rows, traffic.HysteriaRows(state, now.Unix()))})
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
		rows = append(rows, traffic.MieruHistory(account)...)
		rows = append(rows, traffic.HysteriaHistory(state, account, now.Unix())...)
	}
	reply(w, 200, map[string]any{"buckets": traffic.History(rows, now.UnixMilli())})
}
