package notify

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"mita/helper/errs"
	"net"
	"net/mail"
	"net/netip"
	"net/smtp"
	"net/textproto"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	smtpHostPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)

	smtpRoots   *x509.CertPool
	smtpTimeout = 5 * time.Second
)

const smtpDeliveryFailed = "SMTP delivery failed. Check the server, port, TLS mode and email addresses."

type smtpSettings struct {
	Enabled   json.RawMessage `json:"enabled"`
	Host      string          `json:"host"`
	Port      int             `json:"port"`
	Security  string          `json:"security"`
	Username  string          `json:"username"`
	Password  string          `json:"password"`
	Sender    string          `json:"sender"`
	Recipient string          `json:"recipient"`
}

func decodeSMTP(raw json.RawMessage) (smtpSettings, error) {
	var settings smtpSettings
	if err := json.Unmarshal(raw, &settings); err != nil {
		return smtpSettings{}, errs.Invalidf("invalid SMTP settings")
	}
	return settings, nil
}

func validEmail(value string) bool {

	address, err := mail.ParseAddress(value)
	if err != nil || address.Name != "" || strings.HasPrefix(value, "<") || strings.HasSuffix(value, ">") {
		return false
	}
	at := strings.LastIndexByte(address.Address, '@')
	return at > 0 && at < len(address.Address)-1
}

func (s smtpSettings) validate(requireServer bool) error {
	if s.Host != "" && !smtpHostPattern.MatchString(s.Host) {
		if address, err := netip.ParseAddr(s.Host); err != nil || !address.Is6() {
			return errs.Invalidf("enter an SMTP hostname or IP address")
		}
	}
	if s.Security != "starttls" && s.Security != "tls" {
		return errs.Invalidf("SMTP security must be STARTTLS or TLS")
	}
	for _, field := range []struct{ name, value string }{{"sender", s.Sender}, {"recipient", s.Recipient}} {
		if field.value != "" && !validEmail(field.value) {
			return errs.Invalidf("enter a single valid email address for %s", field.name)
		}
	}
	if truthy(s.Enabled) || requireServer {
		if s.Host == "" || s.Sender == "" || s.Recipient == "" {
			return errs.Invalidf("SMTP host, sender and recipient are required")
		}
		if (s.Username == "") != (s.Password == "") {
			return errs.Invalidf("SMTP authentication requires both username and password")
		}
	}
	return nil
}

func sendSMTP(s smtpSettings, message string) error {
	if err := s.validate(true); err != nil {
		return err
	}
	client, err := dialSMTP(s)
	if err != nil {
		return errs.Delivery{Msg: smtpDeliveryFailed}
	}
	if s.Username != "" {
		if client, err = authenticate(client, s); err != nil {
			return err
		}
	}
	defer client.Close()
	if err := writeMessage(client, s, message); err != nil {
		return errs.Delivery{Msg: smtpDeliveryFailed}
	}
	_ = client.Quit()
	return nil
}

func dialSMTP(s smtpSettings) (*smtp.Client, error) {
	address := net.JoinHostPort(s.Host, strconv.Itoa(s.Port))
	config := &tls.Config{ServerName: s.Host, RootCAs: smtpRoots}
	dialer := &net.Dialer{Timeout: smtpTimeout}
	var conn net.Conn
	var err error
	if s.Security == "tls" {
		conn, err = tls.DialWithDialer(dialer, "tcp", address, config)
	} else {
		conn, err = dialer.Dial("tcp", address)
	}
	if err != nil {
		return nil, err
	}

	_ = conn.SetDeadline(time.Now().Add(6 * smtpTimeout))
	client, err := smtp.NewClient(conn, s.Host)
	if err != nil {
		conn.Close()
		return nil, err
	}
	if s.Security == "starttls" {
		if err := client.StartTLS(config); err != nil {
			client.Close()
			return nil, err
		}
	}
	return client, nil
}

func authenticate(client *smtp.Client, s smtpSettings) (*smtp.Client, error) {
	_, offered := client.Extension("AUTH")
	mechanisms := strings.Fields(strings.ToUpper(offered))
	var candidates []smtp.Auth
	if contains(mechanisms, "CRAM-MD5") {
		candidates = append(candidates, smtp.CRAMMD5Auth(s.Username, s.Password))
	}
	if contains(mechanisms, "PLAIN") {
		candidates = append(candidates, smtp.PlainAuth("", s.Username, s.Password, s.Host))
	}
	if contains(mechanisms, "LOGIN") {
		candidates = append(candidates, loginAuth{s.Username, s.Password})
	}
	if len(candidates) == 0 {
		client.Close()
		return nil, errs.Delivery{Msg: smtpDeliveryFailed}
	}
	for i, auth := range candidates {
		if i > 0 {
			var err error
			if client, err = dialSMTP(s); err != nil {
				return nil, errs.Delivery{Msg: smtpDeliveryFailed}
			}
		}
		err := client.Auth(auth)
		if err == nil {
			return client, nil
		}
		client.Close()
		var reply *textproto.Error
		if !errors.As(err, &reply) {
			return nil, errs.Delivery{Msg: smtpDeliveryFailed}
		}
	}
	return nil, errs.Delivery{Msg: "SMTP authentication failed. Check the username and password."}
}

type loginAuth struct{ username, password string }

func (a loginAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS {
		return "", nil, errors.New("refusing LOGIN authentication without TLS")
	}
	return "LOGIN", nil, nil
}

func (a loginAuth) Next(challenge []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	switch strings.ToLower(strings.TrimSpace(string(challenge))) {
	case "username:":
		return []byte(a.username), nil
	case "password:":
		return []byte(a.password), nil
	}
	return nil, fmt.Errorf("unexpected LOGIN challenge")
}

func writeMessage(client *smtp.Client, s smtpSettings, message string) error {
	if err := client.Mail(s.Sender); err != nil {
		return err
	}
	if err := client.Rcpt(s.Recipient); err != nil {
		return err
	}
	data, err := client.Data()
	if err != nil {
		return err
	}
	if _, err := data.Write(composeMessage(s, message, time.Now())); err != nil {
		data.Close()
		return err
	}
	return data.Close()
}

func composeMessage(s smtpSettings, message string, now time.Time) []byte {
	subject := strings.NewReplacer("\r", " ", "\n", " ").Replace(message)
	var b strings.Builder
	header := func(name, value string) { b.WriteString(name + ": " + value + "\r\n") }
	header("From", s.Sender)
	header("To", s.Recipient)
	header("Subject", encodeSubject(subject))
	header("Date", now.Format(time.RFC1123Z))
	header("MIME-Version", "1.0")
	header("Content-Type", `text/plain; charset="utf-8"`)
	body := strings.ReplaceAll(strings.ReplaceAll(message, "\r\n", "\n"), "\n", "\r\n") + "\r\n"
	if isASCII(body) {
		header("Content-Transfer-Encoding", "7bit")
		b.WriteString("\r\n" + body)
		return []byte(b.String())
	}
	header("Content-Transfer-Encoding", "base64")
	b.WriteString("\r\n")
	encoded := base64.StdEncoding.EncodeToString([]byte(body))
	for len(encoded) > 76 {
		b.WriteString(encoded[:76] + "\r\n")
		encoded = encoded[76:]
	}
	b.WriteString(encoded + "\r\n")
	return []byte(b.String())
}

func encodeSubject(subject string) string {
	if isASCII(subject) {
		return subject
	}
	var words []string
	var chunk []byte
	for _, r := range subject {
		if len(chunk)+utf8.RuneLen(r) > 39 {
			words = append(words, mime.BEncoding.Encode("utf-8", string(chunk)))
			chunk = chunk[:0]
		}
		chunk = utf8.AppendRune(chunk, r)
	}
	words = append(words, mime.BEncoding.Encode("utf-8", string(chunk)))
	return strings.Join(words, "\r\n ")
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}
