package adminapi

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"mita/helper/errs"
)

type object = map[string]json.RawMessage

func stringValue(raw json.RawMessage) string {
	var value string
	_ = json.Unmarshal(raw, &value)
	return value
}

func token() (string, error) {
	data := make([]byte, 24)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func Password(body object) (string, string, error) {
	raw := body["password"]
	if len(raw) == 0 || string(raw) == "null" || string(raw) == `""` {
		password, err := token()
		return password, password, err
	}
	var value string
	if raw[0] != '"' || json.Unmarshal(raw, &value) != nil {
		return "", "", errs.Invalidf("password must be a string")
	}
	if value == "change-this-password" {
		return "", "", errs.Invalidf("this placeholder password is public; choose another one")
	}
	if utf8.RuneCountInString(value) > 256 || strings.IndexFunc(value, func(r rune) bool { return r < 32 || r == 127 }) >= 0 {
		return "", "", errs.Invalidf("password must be at most 256 printable characters")
	}
	return value, "", nil
}

func boolean(body object, key string, fallback bool) (bool, error) {
	raw, ok := body[key]
	if !ok {
		return fallback, nil
	}
	switch string(raw) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	default:
		return false, errs.Invalidf("%s must be true or false", key)
	}
}

var digits = regexp.MustCompile("^[0-9]+$")
var usernamePattern = regexp.MustCompile("^[A-Za-z0-9_.-]{1,64}$")

func deviceLimit(body object, fallback int) (int, error) {
	raw, exists := body["device_limit"]
	if !exists {
		return fallback, nil
	}
	value := string(raw)
	if len(raw) > 0 && raw[0] == '"' {
		value = strings.TrimSpace(stringValue(raw))
		if !digits.MatchString(value) {
			return 0, errs.Invalidf("device_limit must be an integer")
		}
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		if digits.MatchString(value) {
			return 0, errs.Invalidf("device_limit must be between 0 and 100")
		}
		return 0, errs.Invalidf("device_limit must be an integer")
	}
	if n < 0 || n > 100 {
		return 0, errs.Invalidf("device_limit must be between 0 and 100")
	}
	return int(n), nil
}

type UserRequest struct {
	Action      string
	Body        object
	Username    string
	Names       []string
	Private     bool
	Loopback    bool
	Legacy      bool
	DeviceLimit int
	DeviceIDs   []string
	DeviceID    string
}

type UserPlan struct {
	Fields    map[string]any `json:"fields"`
	Generated string         `json:"generated"`
	Reload    bool           `json:"reload"`
	NotFound  string         `json:"not_found,omitempty"`
}

func PlanUser(req UserRequest) (UserPlan, error) {
	plan := UserPlan{Fields: map[string]any{}}
	switch req.Action {
	case "create":
		name := strings.TrimSpace(stringValue(req.Body["username"]))
		if !usernamePattern.MatchString(name) {
			return plan, errs.Invalidf("username must contain only A-Z, a-z, 0-9, _, . or -")
		}
		for _, existing := range req.Names {
			if existing == name {
				return plan, errs.Invalidf("user already exists")
			}
		}
		password, generated, err := Password(req.Body)
		if err != nil {
			return plan, err
		}
		private, err := boolean(req.Body, "allow_private_ip", req.Private)
		if err != nil {
			return plan, err
		}
		loopback, err := boolean(req.Body, "allow_loopback_ip", req.Loopback)
		if err != nil {
			return plan, err
		}
		legacy, err := boolean(req.Body, "legacy_enabled", true)
		if err != nil {
			return plan, err
		}
		subToken, err := token()
		if err != nil {
			return plan, err
		}
		plan.Fields = map[string]any{
			"username": name, "password": password, "allow_private_ip": private,
			"allow_loopback_ip": loopback, "legacy_enabled": legacy,
			"token": subToken, "device_limit": 0, "devices": []any{},
		}
		plan.Generated, plan.Reload = generated, true
	case "rotate":
		value, err := token()
		if err != nil {
			return plan, err
		}
		plan.Fields["token"] = value
	case "password":
		password, generated, err := Password(req.Body)
		if err != nil {
			return plan, err
		}
		plan.Fields["password"] = password
		plan.Generated, plan.Reload = generated, req.Legacy
	case "update":
		private, err := boolean(req.Body, "allow_private_ip", req.Private)
		if err != nil {
			return plan, err
		}
		loopback, err := boolean(req.Body, "allow_loopback_ip", req.Loopback)
		if err != nil {
			return plan, err
		}
		legacy, err := boolean(req.Body, "legacy_enabled", req.Legacy)
		if err != nil {
			return plan, err
		}
		limit, err := deviceLimit(req.Body, req.DeviceLimit)
		if err != nil {
			return plan, err
		}
		if limit > 0 && len(req.DeviceIDs) > limit {
			return plan, errs.Invalidf("device_limit is lower than the number of registered devices")
		}
		if _, exists := req.Body["proxy_outbound"]; exists {
			return plan, errs.Invalidf("per-user outbound assignment is no longer supported")
		}
		plan.Fields = map[string]any{
			"allow_private_ip": private, "allow_loopback_ip": loopback,
			"legacy_enabled": legacy, "device_limit": limit,
		}
		plan.Reload = private != req.Private || loopback != req.Loopback || legacy != req.Legacy
	case "delete-device":
		found := false
		for _, id := range req.DeviceIDs {
			if id == req.DeviceID {
				found = true
			}
		}
		if !found {
			plan.NotFound = "device not found"
			return plan, nil
		}
		if !req.Legacy && len(req.DeviceIDs) == 1 {
			return plan, errs.Invalidf("enable legacy access before removing the last device")
		}
		plan.Reload = true
	case "delete-user":
		if len(req.Names) <= 1 {
			return plan, errs.Invalidf("at least one user must remain")
		}
		plan.Reload = true
	default:
		return plan, errs.Invalidf("invalid user operation")
	}
	return plan, nil
}

func init() {
	Commands["admin-user-plan"] = func(raw json.RawMessage) (any, error) {
		var req UserRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return PlanUser(req)
	}
}
