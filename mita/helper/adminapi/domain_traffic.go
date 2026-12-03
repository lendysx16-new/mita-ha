package adminapi

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"mita/helper/database"
	"mita/helper/store"
)

func (s *Server) domainTraffic(w http.ResponseWriter, r *http.Request, match Match) {
	username, err := url.PathUnescape(match.Params["username"])
	if err != nil {
		fail(w, 400, "invalid username")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	lease, err := store.LockDirectory(ctx, s.DataDir, false)
	if err != nil {
		fail(w, 503, "state is busy")
		return
	}
	users, err := loadUsers(s.DataDir)
	lease.Close()
	if err != nil {
		fail(w, 503, "user state unavailable")
		return
	}
	var accounts []string
	found := false
	for _, user := range users {
		if stringValue(user["username"]) != username {
			continue
		}
		devices, err := userDevices(user)
		if err != nil {
			fail(w, 503, "invalid device list")
			return
		}
		if match.Name == "get_user_domains" {
			found = true
			accounts = append(accounts, username)
			for _, device := range devices {
				if account := stringValue(device["mita_username"]); account != "" {
					accounts = append(accounts, account)
				}
			}
		} else {
			for _, device := range devices {
				if stringValue(device["id"]) == match.Params["device_id"] {
					found = true
					if account := stringValue(device["mita_username"]); account != "" {
						accounts = append(accounts, account)
					}
					break
				}
			}
		}
		break
	}
	if !found {
		fail(w, 404, "user or device not found")
		return
	}
	rows, enabled, err := (database.Worker{Root: s.DataDir}).DomainTotals(ctx, accounts)
	if err != nil {
		fail(w, 503, err.Error())
		return
	}
	reply(w, 200, map[string]any{"enabled": enabled, "domains": rows, "retention_hours": 48})
}
