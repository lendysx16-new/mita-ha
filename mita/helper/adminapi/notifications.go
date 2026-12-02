package adminapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"mita/helper/errs"
	"mita/helper/notify"
	"mita/helper/py"
	"mita/helper/store"
)

func loadObject(path string) (object, error) {
	raw, err := store.Read(path, json.RawMessage("{}"), true)
	if err != nil {
		return nil, err
	}
	var value object
	if json.Unmarshal(raw, &value) != nil || value == nil {
		return nil, errs.Delivery{Msg: filepath.Base(path) + " has an invalid structure"}
	}
	return value, nil
}

func getOr(fields object, key string, fallback any) json.RawMessage {
	if value, ok := fields[key]; ok {
		return value
	}
	return py.Marshal(fallback)
}

func copyFields(fields object) object {
	result := object{}
	for key, value := range fields {
		result[key] = value
	}
	return result
}

func notifyCall(command string, value any) (any, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return notify.Commands[command](data)
}

func telegramSettings(saved object) (object, error) {
	ids := os.Getenv("MITA_TELEGRAM_CHAT_IDS")
	if ids == "" {
		ids = os.Getenv("MITA_TELEGRAM_CHAT_ID")
	}
	chats := getOr(saved, "chat_ids", getOr(saved, "chat_id", ids))
	normalized, err := notifyCall("telegram-normalize", map[string]any{"chat_ids": chats})
	if err != nil {
		return nil, err
	}
	return object{
		"enabled":   getOr(saved, "enabled", strings.EqualFold(os.Getenv("MITA_TELEGRAM_ENABLED"), "true")),
		"bot_token": getOr(saved, "bot_token", strings.TrimSpace(os.Getenv("MITA_TELEGRAM_BOT_TOKEN"))),
		"chat_ids":  py.Marshal(normalized),
		"outbound":  getOr(saved, "outbound", ""),
	}, nil
}

func smtpSettings(saved object) (object, error) {
	fields := object{}
	if raw, ok := saved["smtp"]; ok {
		if json.Unmarshal(raw, &fields) != nil || fields == nil {
			return nil, errs.Delivery{Msg: "notifications.json has invalid SMTP settings"}
		}
	}
	defaults := map[string]any{
		"enabled": false, "host": "", "port": 587, "security": "starttls",
		"username": "", "password": "", "sender": "", "recipient": "",
	}
	settings := object{}
	for key, value := range defaults {
		settings[key] = getOr(fields, key, value)
	}
	return settings, nil
}

func publicNotification(settings object, smtp bool) object {
	result := copyFields(settings)
	key, flag := "bot_token", "has_bot_token"
	if smtp {
		key, flag = "password", "has_password"
	}
	result[flag] = py.Marshal(py.Truthy(result[key]))
	delete(result, key)
	return result
}

func applyNotification(settings, body object, smtp bool) error {
	if raw, ok := body["enabled"]; ok {
		if string(raw) != "true" && string(raw) != "false" {
			return errs.Invalidf("enabled must be true or false")
		}
		settings["enabled"] = raw
	}
	if smtp {
		if raw, ok := body["port"]; ok {
			value := string(raw)
			if py.IsString(raw) {
				value = strings.TrimSpace(stringValue(raw))
				if !digits.MatchString(value) {
					return errs.Invalidf("port must be an integer")
				}
			}
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				if digits.MatchString(value) {
					return errs.Invalidf("port must be between 1 and 65535")
				}
				return errs.Invalidf("port must be an integer")
			}
			if n < 1 || n > 65535 {
				return errs.Invalidf("port must be between 1 and 65535")
			}
			settings["port"] = py.Marshal(n)
		}
		for _, key := range []string{"host", "security", "username", "password", "sender", "recipient"} {
			raw, ok := body[key]
			if !ok {
				continue
			}
			value, valid := py.String(raw)
			if !valid || utf8.RuneCountInString(value) > 1024 || strings.ContainsAny(value, "\r\n\x00") {
				return errs.Invalidf("invalid SMTP %s", key)
			}
			if key != "password" {
				value = strings.TrimSpace(value)
			}
			settings[key] = py.Marshal(value)
		}
		if _, ok := body["username"]; ok && stringValue(settings["username"]) == "" {
			if _, provided := body["password"]; !provided {
				settings["password"] = py.Marshal("")
			}
		}
		return nil
	}
	for _, key := range []string{"bot_token", "outbound"} {
		if raw, ok := body[key]; ok {
			value, valid := py.String(raw)
			if !valid {
				return errs.Invalidf("%s must be a string", key)
			}
			settings[key] = py.Marshal(strings.TrimSpace(value))
		}
	}
	var raw json.RawMessage
	if value, ok := body["chat_ids"]; ok {
		if py.Kind(value) != '[' {
			return errs.Invalidf("chat_ids must be an array")
		}
		raw = value
	} else if value, ok := body["chat_id"]; ok {
		if !py.IsString(value) {
			return errs.Invalidf("chat_id must be a string")
		}
		raw = value
	}
	if raw != nil {
		ids, err := notifyCall("telegram-normalize", map[string]any{"chat_ids": raw})
		if err != nil {
			return err
		}
		settings["chat_ids"] = py.Marshal(ids)
	}
	return nil
}

func notificationOutbound(root, name string) (object, error) {
	settings, err := loadObject(filepath.Join(root, "settings.json"))
	if err != nil {
		return nil, err
	}
	var entries []object
	if raw, ok := settings["outbounds"]; ok && json.Unmarshal(raw, &entries) != nil {
		return nil, errs.Delivery{Msg: "invalid outbound settings"}
	}
	for _, entry := range entries {
		if stringValue(entry["name"]) == name {
			return object{"port": entry["port"], "password": entry["password"]}, nil
		}
	}
	return nil, nil
}

func readBody(r *http.Request) (object, error) {
	return readLimitedBody(r, 65536)
}

func readLimitedBody(r *http.Request, limit int64) (object, error) {
	data, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errs.Invalidf("request size is invalid")
	}
	if len(data) == 0 {
		data = []byte("{}")
	}
	if !utf8.Valid(data) || !json.Valid(data) {
		return nil, errs.Invalidf("invalid JSON body")
	}
	var body object
	if json.Unmarshal(data, &body) != nil || body == nil {
		return nil, errs.Invalidf("JSON body must be an object")
	}
	return body, nil
}

func nativeError(w http.ResponseWriter, err error, deliveryStatus int) {
	var invalid errs.Invalid
	var delivery errs.Delivery
	switch {
	case errors.As(err, &invalid):
		fail(w, 400, invalid.Msg)
	case errors.As(err, &delivery):
		fail(w, deliveryStatus, delivery.Msg)
	default:
		fail(w, 503, "state operation failed")
	}
}

func (s *Server) notification(w http.ResponseWriter, r *http.Request, route string) {
	smtp := strings.Contains(route, "smtp")
	test := strings.HasPrefix(route, "test_")
	update := strings.HasPrefix(route, "update_")
	body := object{}
	if update || test {
		var err error
		body, err = readBody(r)
		if err != nil {
			nativeError(w, err, 503)
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	lease, err := store.LockDirectory(ctx, s.DataDir, update)
	if err != nil {
		fail(w, 503, "state is busy")
		return
	}
	defer func() {
		if lease != nil {
			_ = lease.Close()
		}
	}()
	path := filepath.Join(s.DataDir, "notifications.json")
	saved, err := loadObject(path)
	if err != nil {
		nativeError(w, err, 503)
		return
	}
	var settings object
	prefix := "telegram"
	if smtp {
		prefix = "smtp"
		settings, err = smtpSettings(saved)
	} else {
		settings, err = telegramSettings(saved)
	}
	if err != nil {
		nativeError(w, err, 503)
		return
	}
	if update {
		err = applyNotification(settings, body, smtp)
		if err == nil && !smtp && body["outbound"] != nil && stringValue(settings["outbound"]) != "" {
			var entry object
			entry, err = notificationOutbound(s.DataDir, stringValue(settings["outbound"]))
			if err == nil && entry == nil {
				err = errs.Invalidf("select an existing outbound for Telegram")
			}
		}
		if err == nil {
			_, err = notifyCall(prefix+"-validate", map[string]any{"settings": settings})
		}
		if err != nil {
			nativeError(w, err, 503)
			return
		}
		if smtp {
			saved["smtp"] = py.Marshal(settings)
		} else {
			delete(saved, "chat_id")
			for key, value := range settings {
				saved[key] = value
			}
		}
		if err := store.Write(path, py.Marshal(saved)); err != nil {
			nativeError(w, err, 503)
			return
		}
	}
	if test {
		message := "Mita: Telegram test notification."
		payload := map[string]any{"settings": settings}
		if smtp {
			message = "Mita: SMTP test notification."
		} else if via := stringValue(settings["outbound"]); via != "" {
			entry, err := notificationOutbound(s.DataDir, via)
			if err != nil {
				nativeError(w, err, 503)
				return
			}
			if entry == nil {
				fail(w, 502, "The Telegram outbound no longer exists. Select another in Notifications.")
				return
			}
			payload["outbound"] = entry
		}
		_ = lease.Close()
		lease = nil
		payload["message"] = message
		if _, err := notifyCall(prefix+"-send", payload); err != nil {
			nativeError(w, err, 502)
			return
		}
		reply(w, 200, map[string]bool{"sent": true})
		return
	}
	reply(w, 200, publicNotification(settings, smtp))
}
