package notify

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"mita/helper/errs"
	"mita/helper/py"
	"net"
	"net/http"
	"reflect"
	"regexp"
	"strings"
	"time"
)

const telegramMaxChats = 32

var (
	chatIDPattern   = regexp.MustCompile(`^(?:-?[1-9][0-9]{0,19}|@[A-Za-z0-9_]{1,32})$`)
	botTokenPattern = regexp.MustCompile(`^[0-9]{1,20}:[A-Za-z0-9_-]{1,128}$`)

	telegramAPI   = "https://api.telegram.org"
	telegramRoots *x509.CertPool
)

type telegramSettings struct {
	Enabled   bool
	BotToken  json.RawMessage
	ChatIDs   json.RawMessage
	Outbound  string
	ParseMode string
}

func decodeTelegram(raw json.RawMessage) (telegramSettings, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return telegramSettings{}, errs.Invalidf("Telegram settings must be an object")
	}
	settings := telegramSettings{
		Enabled:  truthy(fields["enabled"]),
		BotToken: fields["bot_token"],
		ChatIDs:  fields["chat_ids"],
	}
	if mode, ok := py.String(fields["_parse_mode"]); ok && mode == "MarkdownV2" {
		settings.ParseMode = mode
	}
	if value, ok := fields["outbound"]; ok && string(value) != "null" {
		if err := json.Unmarshal(value, &settings.Outbound); err != nil {
			return telegramSettings{}, errs.Invalidf("outbound must be a string")
		}
	}
	return settings, nil
}

func normalizeChatIDs(raw json.RawMessage) ([]string, error) {
	tooMany := errs.Invalidf("chat_ids must be an array of at most %d chat IDs", telegramMaxChats)
	var items []json.RawMessage
	var text string
	if isJSONString(raw) && json.Unmarshal(raw, &text) == nil {
		for _, part := range strings.Split(strings.ReplaceAll(text, "\n", ","), ",") {
			encoded, _ := json.Marshal(part)
			items = append(items, encoded)
		}
	} else if json.Unmarshal(raw, &items) != nil || items == nil {
		return nil, tooMany
	}
	if len(items) > telegramMaxChats {
		return nil, tooMany
	}
	ids := []string{}
	for _, item := range items {
		var id string
		if !isJSONString(item) || json.Unmarshal(item, &id) != nil {
			return nil, errs.Invalidf("Telegram chat IDs must be strings")
		}
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if !chatIDPattern.MatchString(id) {
			return nil, errs.Invalidf("invalid Telegram chat ID: %s", truncate(id, 64))
		}
		if !contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func (s telegramSettings) token() (string, error) {
	var token string
	if json.Unmarshal(s.BotToken, &token) != nil || (token != "" && !botTokenPattern.MatchString(token)) {
		return "", errs.Invalidf("invalid Telegram bot token")
	}
	return token, nil
}

func (s telegramSettings) chatIDs() ([]string, error) {
	var saved any
	ids, err := normalizeChatIDs(s.ChatIDs)
	if err != nil {
		return nil, err
	}
	if json.Unmarshal(s.ChatIDs, &saved) != nil || !sameStrings(saved, ids) {
		return nil, errs.Invalidf("chat_ids must contain unique, non-empty Telegram chat IDs")
	}
	return ids, nil
}

func (s telegramSettings) validate(requireCredentials bool) error {
	token, err := s.token()
	if err != nil {
		return err
	}
	ids, err := s.chatIDs()
	if err != nil {
		return err
	}
	if (s.Enabled || requireCredentials) && (token == "" || len(ids) == 0) {
		return errs.Invalidf("a Telegram bot token and at least one chat ID are required")
	}
	return nil
}

func sendTelegram(s telegramSettings, message string, via *outbound) error {
	if err := s.validate(true); err != nil {
		return err
	}
	token, _ := s.token()
	ids, _ := s.chatIDs()
	if s.Outbound != "" && via == nil {
		return errs.Delivery{Msg: "The Telegram outbound no longer exists. Select another in Notifications."}
	}
	timeout := 5 * time.Second
	transport := &http.Transport{

		Proxy:             nil,
		DisableKeepAlives: true,
		TLSClientConfig:   &tls.Config{RootCAs: telegramRoots},
	}
	if s.Outbound != "" {
		timeout = 10 * time.Second
		transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			return dialOutbound(ctx, via, address)
		}
	}
	client := &http.Client{Transport: transport, Timeout: timeout}
	var failures []string
	for _, id := range ids {
		if !postTelegram(client, token, id, message, s.ParseMode) {
			failures = append(failures, id)
		}
	}
	if len(failures) > 0 {
		route := "via the direct connection"
		if s.Outbound != "" {
			route = "via outbound " + s.Outbound
		}
		return errs.Delivery{Msg: fmt.Sprintf("Telegram delivery failed %s for %s. "+
			"Check connectivity, bot permissions and chat IDs.", route, strings.Join(failures, ", "))}
	}
	return nil
}

func postTelegram(client *http.Client, token, chatID, message, parseMode string) bool {
	payload := map[string]string{"chat_id": chatID, "text": message}
	if parseMode != "" {
		payload["parse_mode"] = parseMode
	}
	body, _ := json.Marshal(payload)
	response, err := client.Post(telegramAPI+"/bot"+token+"/sendMessage", "application/json", bytes.NewReader(body))
	if err != nil {
		return false
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, 65536))
	if err != nil {
		return false
	}
	var answer map[string]any
	return json.Unmarshal(raw, &answer) == nil && answer["ok"] == true
}

func truthy(raw json.RawMessage) bool {
	var value any
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil {
		return false
	}
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case float64:
		return v != 0
	case string:
		return v != ""
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	}
	return true
}

func sameStrings(saved any, ids []string) bool {
	list, ok := saved.([]any)
	if !ok {
		return false
	}
	want := make([]any, len(ids))
	for i, id := range ids {
		want[i] = id
	}
	return reflect.DeepEqual(list, want)
}

func isJSONString(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && trimmed[0] == '"'
}

func truncate(s string, n int) string {
	runes := []rune(s)
	if len(runes) > n {
		return string(runes[:n])
	}
	return s
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}
