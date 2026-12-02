package adminapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"mita/helper/errs"
	"mita/helper/mieru"
	"mita/helper/py"
	"mita/helper/store"
)

func loadUsers(root string) ([]object, error) {
	raw, err := store.Read(filepath.Join(root, "users.json"), json.RawMessage("[]"), true)
	if err != nil {
		return nil, err
	}
	var users []object
	if json.Unmarshal(raw, &users) != nil || users == nil {
		return nil, errs.Delivery{Msg: "users.json has an invalid structure; restore it from a backup"}
	}
	for _, user := range users {
		if !py.IsString(user["username"]) {
			return nil, errs.Delivery{Msg: "users.json has an invalid structure; restore it from a backup"}
		}
	}
	return users, nil
}

func userDevices(user object) ([]object, error) {
	devices := []object{}
	if raw, ok := user["devices"]; ok {
		if json.Unmarshal(raw, &devices) != nil || devices == nil {
			return nil, errs.Delivery{Msg: "invalid device list"}
		}
	}
	for _, device := range devices {
		if device == nil {
			return nil, errs.Delivery{Msg: "invalid device record"}
		}
	}
	return devices, nil
}

func publicDevice(device object) object {
	name := strings.TrimSpace(stringValue(device["model"]))
	if name == "" {
		name = strings.TrimSpace(stringValue(device["os"]))
		if name != "" {
			if version := strings.TrimSpace(stringValue(device["os_version"])); version != "" {
				name += " " + version
			}
		} else {
			id := []rune(stringValue(device["id"]))
			name = "Device " + string(id[:min(len(id), 6)])
		}
	}
	result := object{"name": py.Marshal(name)}
	for _, key := range []string{"id", "hwid", "os", "os_version", "model", "user_agent", "first_seen", "last_seen"} {
		result[key] = getOr(device, key, "")
	}
	return result
}

func PublicUser(user, settings object) (object, error) {
	devices, err := userDevices(user)
	if err != nil {
		return nil, err
	}
	projected := make([]object, 0, len(devices))
	for _, device := range devices {
		projected = append(projected, publicDevice(device))
	}
	limit, _ := py.Int(user["device_limit"])
	return object{
		"username": user["username"], "allow_private_ip": py.Marshal(py.Truthy(user["allow_private_ip"])),
		"allow_loopback_ip": py.Marshal(py.Truthy(user["allow_loopback_ip"])),
		"subscription_url":  py.Marshal(strings.TrimRight(stringValue(settings["subscription_base_url"]), "/") + "/sub/" + stringValue(user["token"])),
		"legacy_enabled":    py.Marshal(py.Truthy(getOr(user, "legacy_enabled", true))),
		"default_password":  py.Marshal(stringValue(user["password"]) == "change-this-password"),
		"device_limit":      py.Marshal(limit), "devices": py.Marshal(projected),
	}, nil
}

func (s *Server) mutateUser(w http.ResponseWriter, r *http.Request, match Match) {
	action := map[string]string{
		"create_user": "create", "rotate_token": "rotate", "reset_password": "password",
		"update_user": "update", "delete_device": "delete-device", "delete_user": "delete-user",
	}[match.Name]
	body := object{}
	if action == "create" || action == "password" || action == "update" {
		var err error
		body, err = readBody(r)
		if err != nil {
			nativeError(w, err, 503)
			return
		}
	}
	username, err := url.PathUnescape(match.Params["username"])
	if err != nil {
		fail(w, 400, "invalid username")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	lease, err := store.LockDirectory(ctx, s.DataDir, true)
	if err != nil {
		fail(w, 503, "state is busy")
		return
	}
	defer lease.Close()
	users, err := loadUsers(s.DataDir)
	if err != nil {
		nativeError(w, err, 503)
		return
	}
	settings, err := loadObject(filepath.Join(s.DataDir, "settings.json"))
	if err != nil {
		nativeError(w, err, 503)
		return
	}
	req := UserRequest{Action: action, Body: body, Username: username, Legacy: true, DeviceID: match.Params["device_id"]}
	index := -1
	for i, user := range users {
		name := stringValue(user["username"])
		req.Names = append(req.Names, name)
		if name == username && index < 0 {
			index = i
		}
	}
	var user object
	var devices []object
	if action == "create" {
		req.Private = py.Truthy(settings["default_allow_private_ip"])
		req.Loopback = py.Truthy(settings["default_allow_loopback_ip"])
	} else {
		if index < 0 {
			fail(w, 404, "user not found")
			return
		}
		user = copyFields(users[index])
		devices, err = userDevices(user)
		if err != nil {
			nativeError(w, err, 503)
			return
		}
		req.Private = py.Truthy(user["allow_private_ip"])
		req.Loopback = py.Truthy(user["allow_loopback_ip"])
		req.Legacy = py.Truthy(getOr(user, "legacy_enabled", true))
		limit, _ := py.Int(user["device_limit"])
		req.DeviceLimit = int(limit)
		for _, device := range devices {
			req.DeviceIDs = append(req.DeviceIDs, stringValue(device["id"]))
		}
	}
	plan, err := PlanUser(req)
	if err != nil {
		nativeError(w, err, 503)
		return
	}
	if plan.NotFound != "" {
		fail(w, 404, plan.NotFound)
		return
	}
	updated := append([]object{}, users...)
	if action == "create" {
		user = object{}
	}
	for key, value := range plan.Fields {
		user[key] = py.Marshal(value)
	}
	switch action {
	case "create":
		updated = append(updated, user)
	case "delete-user":
		updated = append(updated[:index], updated[index+1:]...)
	case "delete-device":
		remaining := []object{}
		for _, device := range devices {
			if stringValue(device["id"]) != req.DeviceID {
				remaining = append(remaining, device)
			}
		}
		user["devices"] = py.Marshal(remaining)
		updated[index] = user
	default:
		updated[index] = user
	}
	response := map[string]any{}
	if action != "delete-user" {
		projected, err := PublicUser(user, settings)
		if err != nil {
			nativeError(w, err, 503)
			return
		}
		response["user"] = projected
	}
	output := ""
	if plan.Reload {
		reload := s.ReloadMieru
		if reload == nil {
			reload = mieru.ReloadNative
		}
		output, err = mieru.ApplyUserState(s.DataDir, updated, users, settings, reload)
	} else {
		err = store.Write(filepath.Join(s.DataDir, "users.json"), py.Marshal(updated))
	}
	if err != nil {
		fail(w, 503, "Mieru user update failed: "+err.Error())
		return
	}
	status := 200
	switch action {
	case "create":
		status = 201
		response["mita_reloaded"], response["mita_output"] = true, output
		fallthrough
	case "password":
		response["generated_password"] = nil
		if plan.Generated != "" {
			response["generated_password"] = plan.Generated
		}
	case "delete-device":
		response["deleted"] = req.DeviceID
	case "delete-user":
		response["deleted"], response["mita_reloaded"], response["mita_output"] = username, true, output
	}
	reply(w, status, response)
}

func init() {
	Commands["admin-public-user"] = func(raw json.RawMessage) (any, error) {
		var req struct{ User, Settings object }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return PublicUser(req.User, req.Settings)
	}
}
