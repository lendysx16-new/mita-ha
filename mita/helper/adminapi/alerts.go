package adminapi

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"mita/helper/outbound"
	"mita/helper/py"
	"mita/helper/store"
)

type alertChannel struct {
	settings object
	state    outbound.ChannelState
}

type alertPublisher struct {
	down     []string
	telegram alertChannel
	smtp     alertChannel
}

func (c *RoutingController) Publish(ctx context.Context, kind string, payload json.RawMessage) ([]string, error) {
	switch kind {
	case "geo":
		return nil, c.applyGeo(ctx, payload)
	case "subscriptions":
		return nil, c.applySubscriptions(ctx, payload)
	case "health":
		return c.publishHealth(ctx, payload)
	default:
		return nil, fmt.Errorf("unknown publication %s", kind)
	}
}

func (c *RoutingController) publishHealth(ctx context.Context, payload json.RawMessage) ([]string, error) {
	var samples map[string]struct {
		Entry  object
		Result outbound.ProbeResult
	}
	if err := json.Unmarshal(payload, &samples); err != nil {
		return nil, err
	}
	lease, err := store.LockDirectory(ctx, c.Root, false)
	if err != nil {
		return nil, err
	}
	cfg, err := loadObject(filepath.Join(c.Root, "settings.json"))
	if err != nil {
		lease.Close()
		return nil, err
	}
	saved, notifyErr := loadObject(filepath.Join(c.Root, "notifications.json"))
	lease.Close()
	entries := map[string]object{}
	var list []object
	_ = json.Unmarshal(cfg["outbounds"], &list)
	for _, entry := range list {
		entries[stringValue(entry["name"])] = entry
	}
	results := map[string]outbound.HealthResult{}
	c.mu.Lock()
	for name := range c.health {
		if _, ok := entries[name]; !ok {
			delete(c.health, name)
		}
	}
	for name, sample := range samples {
		if entry, ok := entries[name]; ok && sameValue(entry, sample.Entry) {
			c.health[name] = sample.Result
			results[name] = outbound.HealthResult{OK: sample.Result.OK, Error: sample.Result.Error}
		}
	}
	for name, result := range c.health {
		if _, exists := results[name]; !exists {
			results[name] = outbound.HealthResult{OK: result.OK, Error: result.Error}
		}
	}
	c.mu.Unlock()
	transition := outbound.Transition(c.alerts.down, results)
	c.alerts.down = transition.Down
	if notifyErr != nil {
		fmt.Fprintln(os.Stderr, "[web] Could not load notification settings")
		return transition.Down, nil
	}
	channels := []struct {
		name string
		slot *alertChannel
		load func(object) (object, error)
	}{
		{"telegram", &c.alerts.telegram, telegramSettings},
		{"smtp", &c.alerts.smtp, smtpSettings},
	}
	for _, channel := range channels {
		settings, err := channel.load(saved)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[web] Could not load %s notification settings\n", channel.name)
			continue
		}
		if !py.Truthy(settings["enabled"]) {
			settings = nil
		}
		slot := channel.slot
		changed := !sameValue(settings, slot.settings)
		slot.settings = settings
		slot.state = slot.state.Configure(settings != nil, changed, results)
		for _, event := range transition.Events {
			slot.state = slot.state.Add(settings != nil, event.Name, event.Down, results[event.Name].Error)
		}
		if settings != nil && ctx.Err() == nil {
			if err := slot.deliver(ctx, channel.name, entries); err != nil {
				fmt.Fprintf(os.Stderr, "[web] %s outbound notification failed; retrying on the next health check\n", channel.name)
			}
		}
	}
	return transition.Down, nil
}

func endpointLabel(name string, entry object) string {
	var binding, config object
	_ = json.Unmarshal(entry["subscription"], &binding)
	_ = json.Unmarshal(entry["outbound"], &config)
	label := name
	if provider := stringValue(binding["server_name"]); provider != "" && provider != name {
		label += " → " + provider
	}
	host := stringValue(config["server"])
	port := config["server_port"]
	if !py.Truthy(port) {
		port = config["server_ports"]
	}
	if stringValue(config["type"]) == "awg" {
		var peers []object
		if json.Unmarshal(config["peers"], &peers) == nil && len(peers) > 0 {
			host, port = stringValue(peers[0]["address"]), peers[0]["port"]
		}
	}
	if host == "" {
		return label
	}
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	if py.Truthy(port) {
		var ports []json.RawMessage
		if json.Unmarshal(port, &ports) == nil {
			values := []string{}
			for _, value := range ports {
				if py.IsString(value) {
					values = append(values, stringValue(value))
				} else {
					values = append(values, string(value))
				}
			}
			host += ":" + strings.Join(values, ",")
		} else if py.IsString(port) {
			host += ":" + stringValue(port)
		} else {
			host += ":" + string(port)
		}
	}
	return label + " (" + host + ")"
}

func markdownEscape(value string) string {
	var result strings.Builder
	for _, r := range value {
		if strings.ContainsRune("_*[]()~\x60>#+-=|{}.!\\", r) {
			result.WriteByte('\\')
		}
		result.WriteRune(r)
	}
	return result.String()
}

var fallbackReason = regexp.MustCompile("(?s)^primary:\\s*(.*?);\\s*fallback:\\s*(.*)$")

func alertMessage(alert outbound.Alert, label string, telegram bool) string {
	if telegram {
		title := "🟢 *Outbound восстановлен*"
		if alert.Down {
			title = "🔴 *Outbound недоступен*"
		}
		message := title + "\n*Сервер:* " + markdownEscape(label)
		if alert.Down && alert.Reason != "" {
			if match := fallbackReason.FindStringSubmatch(alert.Reason); len(match) == 3 {
				message += "\n*Google — основная проверка:* " + markdownEscape(match[1])
				message += "\n*Cloudflare — резервная проверка:* " + markdownEscape(match[2])
			} else {
				message += "\n*Причина:* " + markdownEscape(alert.Reason)
			}
		}
		return message
	}
	status := "has recovered"
	if alert.Down {
		status = "is down"
	}
	message := "Mita: outbound " + label + " " + status + "."
	if alert.Down && alert.Reason != "" {
		message += " Reason: " + strings.TrimRight(alert.Reason, ".") + "."
	}
	return message
}

func (slot *alertChannel) deliver(ctx context.Context, channel string, entries map[string]object) error {
	for len(slot.state.Pending) > 0 && ctx.Err() == nil {
		alert := &slot.state.Pending[0]
		telegram := channel == "telegram"
		message := alertMessage(*alert, endpointLabel(alert.Name, entries[alert.Name]), telegram)
		settings := copyFields(slot.settings)
		payload := map[string]any{"settings": settings, "message": message}
		if telegram {
			if name := stringValue(settings["outbound"]); name != "" {
				entry := entries[name]
				if entry == nil {
					return fmt.Errorf("notification outbound unavailable")
				}
				payload["outbound"] = object{"port": entry["port"], "password": entry["password"]}
			}
			recipients := alert.Remaining
			if recipients == nil {
				if json.Unmarshal(settings["chat_ids"], &recipients) != nil {
					return fmt.Errorf("invalid notification recipients")
				}
			}
			settings["_parse_mode"] = py.Marshal("MarkdownV2")
			failed := []string{}
			for i, recipient := range recipients {
				if ctx.Err() != nil {
					failed = append(failed, recipients[i:]...)
					break
				}
				settings["chat_ids"] = py.Marshal([]string{recipient})
				if _, err := notifyCall("telegram-send", payload); err != nil {
					failed = append(failed, recipient)
				}
			}
			if len(failed) > 0 {
				alert.Remaining = failed
				return fmt.Errorf("notification delivery failed")
			}
		} else if _, err := notifyCall("smtp-send", payload); err != nil {
			return err
		}
		slot.state.Pending = slot.state.Pending[1:]
	}
	return nil
}
