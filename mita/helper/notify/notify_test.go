package notify

import (
	"bufio"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mita/helper/errs"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func raw(t *testing.T, value any) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func wantInvalid(t *testing.T, err error, message string) {
	t.Helper()
	var invalid errs.Invalid
	if !errors.As(err, &invalid) || !strings.Contains(invalid.Msg, message) {
		t.Fatalf("want invalid error containing %q, got %v", message, err)
	}
}

func TestNormalizeChatIDs(t *testing.T) {
	ids, err := normalizeChatIDs(raw(t, " -100123,\n@alerts, -100123,"))
	if err != nil || !reflect.DeepEqual(ids, []string{"-100123", "@alerts"}) {
		t.Fatalf("legacy string: %v %v", ids, err)
	}
	ids, err = normalizeChatIDs(raw(t, []string{}))
	if err != nil || ids == nil || len(ids) != 0 {
		t.Fatalf("empty list must stay an empty array: %#v %v", ids, err)
	}
	_, err = normalizeChatIDs(raw(t, []any{123}))
	wantInvalid(t, err, "must be strings")
	_, err = normalizeChatIDs(json.RawMessage(`["-1", null]`))
	wantInvalid(t, err, "must be strings")
	_, err = normalizeChatIDs(json.RawMessage(`null`))
	wantInvalid(t, err, "at most 32")
	_, err = normalizeChatIDs(raw(t, []string{"not a chat"}))
	wantInvalid(t, err, "invalid Telegram chat ID: not a chat")
	_, err = normalizeChatIDs(raw(t, []string{"0"}))
	wantInvalid(t, err, "invalid Telegram chat ID")
	_, err = normalizeChatIDs(raw(t, strings.Repeat("1,", 33)))
	wantInvalid(t, err, "at most 32")
	_, err = normalizeChatIDs(raw(t, map[string]any{}))
	wantInvalid(t, err, "at most 32")
	_, err = normalizeChatIDs(raw(t, []string{"@" + strings.Repeat("я", 80)}))
	wantInvalid(t, err, "invalid Telegram chat ID: @"+strings.Repeat("я", 63))
}

func telegram(t *testing.T, fields map[string]any) telegramSettings {
	t.Helper()
	settings, err := decodeTelegram(raw(t, fields))
	if err != nil {
		t.Fatal(err)
	}
	return settings
}

func TestValidateTelegram(t *testing.T) {
	ok := map[string]any{"enabled": true, "bot_token": "123:token", "chat_ids": []string{"-1"}, "outbound": ""}
	if err := telegram(t, ok).validate(false); err != nil {
		t.Fatal(err)
	}
	wantInvalid(t, telegram(t, map[string]any{"bot_token": "bad", "chat_ids": []string{}}).validate(false),
		"invalid Telegram bot token")
	wantInvalid(t, telegram(t, map[string]any{"bot_token": 5, "chat_ids": []string{}}).validate(false),
		"invalid Telegram bot token")
	wantInvalid(t, telegram(t, map[string]any{"bot_token": "", "chat_ids": []string{"-1", "-1"}}).validate(false),
		"unique, non-empty")
	wantInvalid(t, telegram(t, map[string]any{"bot_token": "", "chat_ids": "-1"}).validate(false),
		"unique, non-empty")
	if err := telegram(t, map[string]any{"enabled": false, "bot_token": "", "chat_ids": []string{}}).validate(false); err != nil {
		t.Fatalf("disabled settings may be empty: %v", err)
	}
	wantInvalid(t, telegram(t, map[string]any{"enabled": true, "bot_token": "", "chat_ids": []string{"-1"}}).validate(false),
		"bot token and at least one chat ID")
	wantInvalid(t, telegram(t, map[string]any{"bot_token": "1:t", "chat_ids": []string{}}).validate(true),
		"bot token and at least one chat ID")
}

func telegramServer(t *testing.T, reject string) (*httptest.Server, *[]map[string]string) {
	t.Helper()
	var mu sync.Mutex
	var seen []map[string]string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		entry := map[string]string{"path": r.URL.Path, "chat_id": body["chat_id"], "text": body["text"]}
		if mode, ok := body["parse_mode"]; ok {
			entry["parse_mode"] = mode
		}
		seen = append(seen, entry)
		mu.Unlock()
		_, _ = io.WriteString(w, `{"ok":`+strconv.FormatBool(body["chat_id"] != reject)+`}`)
	}))
	t.Cleanup(server.Close)
	telegramAPI = server.URL
	telegramRoots = server.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	t.Cleanup(func() { telegramAPI, telegramRoots = "https://api.telegram.org", nil })
	return server, &seen
}

func TestSendTelegramDirect(t *testing.T) {
	_, seen := telegramServer(t, "@blocked")
	settings := telegram(t, map[string]any{"enabled": true, "bot_token": "123:secret-token",
		"chat_ids": []string{"-100", "@blocked"}, "outbound": ""})
	err := sendTelegram(settings, "Mita: привет", nil)
	var delivery errs.Delivery
	if !errors.As(err, &delivery) || delivery.Msg != "Telegram delivery failed via the direct connection for @blocked. "+
		"Check connectivity, bot permissions and chat IDs." {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []map[string]string{
		{"path": "/bot123:secret-token/sendMessage", "chat_id": "-100", "text": "Mita: привет"},
		{"path": "/bot123:secret-token/sendMessage", "chat_id": "@blocked", "text": "Mita: привет"},
	}
	if !reflect.DeepEqual(*seen, want) {
		t.Fatalf("requests: %v", *seen)
	}
}

func TestSendTelegramMarkdownV2(t *testing.T) {
	_, seen := telegramServer(t, "")
	settings := telegram(t, map[string]any{"bot_token": "1:t", "chat_ids": []string{"-1"}, "_parse_mode": "MarkdownV2"})
	if err := sendTelegram(settings, "*bold*", nil); err != nil {
		t.Fatal(err)
	}
	plain := telegram(t, map[string]any{"bot_token": "1:t", "chat_ids": []string{"-1"}, "_parse_mode": "HTML"})
	if err := sendTelegram(plain, "x", nil); err != nil {
		t.Fatal(err)
	}
	if (*seen)[0]["parse_mode"] != "MarkdownV2" || (*seen)[0]["text"] != "*bold*" {
		t.Fatalf("%v", (*seen)[0])
	}
	if _, ok := (*seen)[1]["parse_mode"]; ok {
		t.Fatalf("only MarkdownV2 is passed on: %v", (*seen)[1])
	}
}

func TestSendTelegramFailureHidesToken(t *testing.T) {
	telegramAPI = "https://127.0.0.1:1"
	t.Cleanup(func() { telegramAPI = "https://api.telegram.org" })
	settings := telegram(t, map[string]any{"bot_token": "123:secret-token", "chat_ids": []string{"-100"}})
	err := sendTelegram(settings, "x", nil)
	if err == nil || strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("error must exist and hide the token: %v", err)
	}
}

func socksServer(t *testing.T, password string) (int, *[]string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	var mu sync.Mutex
	var targets []string
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				buf := make([]byte, 512)
				if _, err := io.ReadFull(conn, buf[:3]); err != nil {
					return
				}
				_, _ = conn.Write([]byte{5, 2})
				_, _ = io.ReadFull(conn, buf[:2])
				user := make([]byte, buf[1])
				_, _ = io.ReadFull(conn, user)
				_, _ = io.ReadFull(conn, buf[:1])
				pass := make([]byte, buf[0])
				_, _ = io.ReadFull(conn, pass)
				if string(user) != "mita" || string(pass) != password {
					_, _ = conn.Write([]byte{1, 1})
					return
				}
				_, _ = conn.Write([]byte{1, 0})
				_, _ = io.ReadFull(conn, buf[:5])
				host := make([]byte, buf[4])
				_, _ = io.ReadFull(conn, host)
				_, _ = io.ReadFull(conn, buf[:2])
				port := int(buf[0])<<8 | int(buf[1])
				mu.Lock()
				targets = append(targets, net.JoinHostPort(string(host), strconv.Itoa(port)))
				mu.Unlock()
				upstream, err := net.Dial("tcp", net.JoinHostPort(string(host), strconv.Itoa(port)))
				if err != nil {
					_, _ = conn.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0})
					return
				}
				defer upstream.Close()
				_, _ = conn.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 0})
				go func() { _, _ = io.Copy(upstream, conn) }()
				_, _ = io.Copy(conn, upstream)
			}(conn)
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port, &targets
}

func TestSendTelegramThroughOutbound(t *testing.T) {
	server, seen := telegramServer(t, "")
	port, targets := socksServer(t, "local")
	settings := telegram(t, map[string]any{"enabled": true, "bot_token": "1:t",
		"chat_ids": []string{"-1", "@a"}, "outbound": "nl"})
	if err := sendTelegram(settings, "hi", &outbound{Port: port, Password: "local"}); err != nil {
		t.Fatal(err)
	}
	address := strings.TrimPrefix(server.URL, "https://")
	if len(*seen) != 2 || !reflect.DeepEqual(*targets, []string{address, address}) {
		t.Fatalf("requests %v through %v", *seen, *targets)
	}

	err := sendTelegram(settings, "hi", &outbound{Port: port, Password: "wrong"})
	var delivery errs.Delivery
	if !errors.As(err, &delivery) || !strings.HasPrefix(delivery.Msg, "Telegram delivery failed via outbound nl for -1, @a.") {
		t.Fatalf("bad credentials must fail without a direct fallback: %v", err)
	}
	if len(*seen) != 2 {
		t.Fatalf("no request may bypass the outbound: %v", *seen)
	}
	err = sendTelegram(settings, "hi", nil)
	if !errors.As(err, &delivery) || !strings.Contains(delivery.Msg, "no longer exists") {
		t.Fatalf("missing outbound: %v", err)
	}
}

func smtpConfig(t *testing.T, fields map[string]any) smtpSettings {
	t.Helper()
	base := map[string]any{"enabled": true, "host": "smtp.example.com", "port": 587, "security": "starttls",
		"username": "", "password": "", "sender": "mita@example.com", "recipient": "admin@example.com"}
	for key, value := range fields {
		base[key] = value
	}
	settings, err := decodeSMTP(raw(t, base))
	if err != nil {
		t.Fatal(err)
	}
	return settings
}

func TestValidateSMTP(t *testing.T) {
	if err := smtpConfig(t, nil).validate(false); err != nil {
		t.Fatal(err)
	}
	if err := smtpConfig(t, map[string]any{"host": "2001:db8::1"}).validate(false); err != nil {
		t.Fatalf("IPv6 host: %v", err)
	}
	wantInvalid(t, smtpConfig(t, map[string]any{"host": "bad host"}).validate(false), "SMTP hostname or IP address")
	wantInvalid(t, smtpConfig(t, map[string]any{"host": "-bad"}).validate(false), "SMTP hostname or IP address")
	wantInvalid(t, smtpConfig(t, map[string]any{"security": "none"}).validate(false), "STARTTLS or TLS")
	for _, address := range []string{`"first last"@example.com`, `"a"@example.com`, "a.b+c@example.com"} {
		if err := smtpConfig(t, map[string]any{"recipient": address}).validate(false); err != nil {
			t.Fatalf("%s must be accepted: %v", address, err)
		}
	}
	for _, address := range []string{"bad-address", "<admin@example.com>", "Admin <admin@example.com>", "a@example.com, b@example.com", "@example.com"} {
		wantInvalid(t, smtpConfig(t, map[string]any{"recipient": address}).validate(false),
			"single valid email address for recipient")
	}
	wantInvalid(t, smtpConfig(t, map[string]any{"host": ""}).validate(false), "host, sender and recipient are required")
	if err := smtpConfig(t, map[string]any{"enabled": false, "host": "", "sender": ""}).validate(false); err != nil {
		t.Fatalf("disabled SMTP may be incomplete: %v", err)
	}
	wantInvalid(t, smtpConfig(t, map[string]any{"enabled": false, "host": ""}).validate(true), "are required")
	wantInvalid(t, smtpConfig(t, map[string]any{"username": "mita"}).validate(false), "both username and password")
	if _, err := decodeSMTP(raw(t, map[string]any{"port": "587"})); err == nil {
		t.Fatal("a string port must be rejected")
	}
}

type smtpSession struct {
	auth    string
	from    string
	to      string
	data    string
	usedTLS bool
}

func smtpServer(t *testing.T, implicitTLS bool, mechanisms, password string, reject ...string) (int, chan smtpSession) {
	t.Helper()
	https := httptest.NewUnstartedServer(http.NotFoundHandler())
	https.StartTLS()
	t.Cleanup(https.Close)
	config := https.TLS.Clone()
	config.NextProtos = nil
	smtpRoots = https.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	t.Cleanup(func() { smtpRoots = nil })

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	sessions := make(chan smtpSession, 8)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			serveSMTP(conn, config, implicitTLS, mechanisms, password, reject, sessions)
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port, sessions
}

func serveSMTP(conn net.Conn, config *tls.Config, implicitTLS bool, mechanisms, password string,
	reject []string, sessions chan smtpSession) {
	{
		defer conn.Close()
		var session smtpSession
		defer func() { sessions <- session }()
		if implicitTLS {
			conn = tls.Server(conn, config)
			session.usedTLS = true
		}
		reader := bufio.NewReader(conn)
		write := func(line string) { _, _ = io.WriteString(conn, line+"\r\n") }
		write("220 fake ESMTP")
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			verb := strings.ToUpper(strings.SplitN(line, " ", 2)[0])
			switch verb {
			case "EHLO":
				if session.usedTLS {
					write("250-fake")
					write("250 AUTH " + mechanisms)
				} else {
					write("250-fake")
					write("250 STARTTLS")
				}
			case "STARTTLS":
				write("220 go ahead")
				conn = tls.Server(conn, config)
				reader = bufio.NewReader(conn)
				session.usedTLS = true
			case "AUTH":
				fields := strings.Fields(line)
				var user, pass string
				if fields[1] == "PLAIN" {
					decoded, _ := base64.StdEncoding.DecodeString(fields[2])
					parts := strings.Split(string(decoded), "\x00")
					user, pass = parts[1], parts[2]
				} else {
					write("334 " + base64.StdEncoding.EncodeToString([]byte("Username:")))
					answer, _ := reader.ReadString('\n')
					decoded, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(answer))
					user = string(decoded)
					write("334 " + base64.StdEncoding.EncodeToString([]byte("Password:")))
					answer, _ = reader.ReadString('\n')
					decoded, _ = base64.StdEncoding.DecodeString(strings.TrimSpace(answer))
					pass = string(decoded)
				}
				session.auth += fields[1] + " " + user + ":" + pass + ";"
				if pass != password || contains(reject, fields[1]) {
					write("535 5.7.8 bad credentials")
					continue
				}
				write("235 ok")
			case "MAIL":
				session.from = line
				write("250 ok")
			case "RCPT":
				session.to = line
				write("250 ok")
			case "DATA":
				write("354 go")
				var data strings.Builder
				for {
					text, err := reader.ReadString('\n')
					if err != nil || text == ".\r\n" {
						break
					}
					data.WriteString(text)
				}
				session.data = data.String()
				write("250 queued")
			case "QUIT":
				write("221 bye")
				return
			case "*":
				write("501 cancelled")
			default:
				write("502 unknown")
			}
		}
	}
}

func TestSendSMTPStartTLSWithPlainAuth(t *testing.T) {
	port, sessions := smtpServer(t, false, "PLAIN LOGIN", "smtp-secret")
	settings := smtpConfig(t, map[string]any{"host": "127.0.0.1", "port": port,
		"username": "mita", "password": "smtp-secret"})
	if err := sendSMTP(settings, "Mita: outbound nl is down."); err != nil {
		t.Fatal(err)
	}
	session := <-sessions
	if !session.usedTLS || session.auth != "PLAIN mita:smtp-secret;" ||
		session.from != "MAIL FROM:<mita@example.com>" || !strings.HasPrefix(session.to, "RCPT TO:<admin@example.com>") {
		t.Fatalf("session: %+v", session)
	}
	for _, want := range []string{"To: admin@example.com\r\n", "Subject: Mita: outbound nl is down.\r\n",
		"\r\n\r\nMita: outbound nl is down.\r\n"} {
		if !strings.Contains(session.data, want) {
			t.Fatalf("message lacks %q:\n%s", want, session.data)
		}
	}
}

func TestSendSMTPImplicitTLSWithLoginAuth(t *testing.T) {
	port, sessions := smtpServer(t, true, "LOGIN", "smtp-secret")
	settings := smtpConfig(t, map[string]any{"host": "127.0.0.1", "port": port, "security": "tls",
		"username": "mita", "password": "smtp-secret"})
	if err := sendSMTP(settings, "Mita: сервер nl недоступен"); err != nil {
		t.Fatal(err)
	}
	session := <-sessions
	if session.auth != "LOGIN mita:smtp-secret;" {
		t.Fatalf("session: %+v", session)
	}
	if !strings.Contains(session.data, "Subject: =?utf-8?b?") || !strings.Contains(session.data, "Content-Transfer-Encoding: base64") {
		t.Fatalf("non-ASCII text must be encoded:\n%s", session.data)
	}
}

func TestSendSMTPErrorsHideDetails(t *testing.T) {
	port, sessions := smtpServer(t, false, "PLAIN", "smtp-secret")
	settings := smtpConfig(t, map[string]any{"host": "127.0.0.1", "port": port,
		"username": "mita", "password": "wrong"})
	err := sendSMTP(settings, "x")
	<-sessions
	var delivery errs.Delivery
	if !errors.As(err, &delivery) || delivery.Msg != "SMTP authentication failed. Check the username and password." {
		t.Fatalf("auth failure: %v", err)
	}

	smtpTimeout = 200 * time.Millisecond
	t.Cleanup(func() { smtpTimeout = 5 * time.Second })
	listener, _ := net.Listen("tcp", "127.0.0.1:0")
	closed := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	err = sendSMTP(smtpConfig(t, map[string]any{"host": "127.0.0.1", "port": closed}), "x")
	if !errors.As(err, &delivery) || delivery.Msg != smtpDeliveryFailed {
		t.Fatalf("connection failure: %v", err)
	}
}

func TestSendSMTPFallsBackToTheNextMechanism(t *testing.T) {
	port, sessions := smtpServer(t, false, "PLAIN LOGIN", "smtp-secret", "PLAIN")
	settings := smtpConfig(t, map[string]any{"host": "127.0.0.1", "port": port,
		"username": "mita", "password": "smtp-secret"})
	if err := sendSMTP(settings, "x"); err != nil {
		t.Fatal(err)
	}
	if first := <-sessions; first.auth != "PLAIN mita:smtp-secret;" || first.data != "" {
		t.Fatalf("first session: %+v", first)
	}
	if second := <-sessions; second.auth != "LOGIN mita:smtp-secret;" || second.data == "" {
		t.Fatalf("second session: %+v", second)
	}
}

func TestLongUnicodeSubjectIsFolded(t *testing.T) {
	message := "Mita: outbound " + strings.Repeat("Нидерланды ", 20) + "is down."
	composed := string(composeMessage(smtpConfig(t, nil), message, time.Unix(0, 0)))
	header := composed[:strings.Index(composed, "\r\n\r\n")]
	for _, line := range strings.Split(header, "\r\n") {
		if len(line) > 78 {
			t.Fatalf("header line of %d bytes: %s", len(line), line)
		}
	}
	start := strings.Index(header, "Subject: ")
	end := strings.Index(header, "\r\nDate:")
	subject, err := new(mime.WordDecoder).DecodeHeader(strings.ReplaceAll(header[start+9:end], "\r\n ", " "))
	if err != nil || subject != message {
		t.Fatalf("subject round trip: %q %v", subject, err)
	}
}

func TestCommands(t *testing.T) {
	result, err := Commands["telegram-normalize"](raw(t, map[string]any{"chat_ids": "-1,-1"}))
	if err != nil || !reflect.DeepEqual(result, []string{"-1"}) {
		t.Fatalf("%v %v", result, err)
	}
	if _, err := Commands["smtp-validate"](json.RawMessage(`{"settings": []}`)); err == nil {
		t.Fatal("a non-object SMTP setting must be rejected")
	}
}
