package connections

import (
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net"
	"regexp"
	"strings"

	"mita/helper/errs"
	"mita/helper/py"
)

const XHTTPPath = "/vless-xhttp"

var Names = []string{"mieru", "hysteria2", "vless", "naive", "anytls", "sudoku"}

type Options struct {
	PublicHost    string `json:"public_mieru_host"`
	PublicPort    int    `json:"public_mieru_port"`
	MieruEnabled  *bool  `json:"mieru_enabled"`
	Hy2Enabled    bool   `json:"hysteria2_enabled"`
	Hy2Host       string `json:"hysteria2_host"`
	Hy2Port       int    `json:"hysteria2_port"`
	VlessEnabled  bool   `json:"vless_enabled"`
	VlessPort     int    `json:"vless_port"`
	NaiveEnabled  bool   `json:"naive_enabled"`
	NaivePort     int    `json:"naive_port"`
	AnyTLSEnabled bool   `json:"anytls_enabled"`
	AnyTLSPort    int    `json:"anytls_port"`
	SudokuEnabled bool   `json:"sudoku_enabled"`
	SudokuPort    int    `json:"sudoku_port"`
	Secret        string `json:"inbound_secret"`
}

type Node struct {
	Type, Label string
	Port        int
	TCP, UDP    bool
}

func (o Options) Nodes() []Node {
	var result []Node
	add := func(enabled bool, kind, label string, port, fallback int, tcp, udp bool) {
		if !enabled {
			return
		}
		if port == 0 {
			port = fallback
		}
		result = append(result, Node{kind, label, port, tcp, udp})
	}
	add(o.MieruEnabled == nil || *o.MieruEnabled, "mieru", "Mieru", o.PublicPort, 2022, true, false)
	add(o.Hy2Enabled, "hysteria2", "Hysteria 2", o.Hy2Port, 443, false, true)
	add(o.VlessEnabled, "vless", "VLESS XHTTP REALITY", o.VlessPort, 8443, true, false)
	add(o.NaiveEnabled, "naive", "NaiveProxy", o.NaivePort, 8444, true, false)
	add(o.AnyTLSEnabled, "anytls", "AnyTLS", o.AnyTLSPort, 8445, true, false)
	add(o.SudokuEnabled, "sudoku", "Sudoku v2", o.SudokuPort, 8446, true, true)
	return result
}

func (o Options) NeedsCertificate() bool { return o.Hy2Enabled || o.NaiveEnabled || o.AnyTLSEnabled }
func (o Options) NeedsSecret() bool {
	return o.VlessEnabled || o.NaiveEnabled || o.AnyTLSEnabled || o.SudokuEnabled
}

var dnsLabel = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)

func validServerName(host string) bool {
	if net.ParseIP(host) != nil || len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if !dnsLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func (o Options) Validate() error {
	nodes := o.Nodes()
	if len(nodes) == 0 {
		return errs.Invalidf("enable at least one connection protocol")
	}
	if (o.NeedsCertificate() || o.VlessEnabled) && !validServerName(o.PublicHost) {
		return errs.Invalidf("use a DNS hostname for TLS SNI")
	}
	for i, n := range nodes {
		if n.Port < 1 || n.Port > 65535 {
			return errs.Invalidf("invalid %s port", n.Label)
		}
		for _, other := range nodes[:i] {
			if n.Port == other.Port && (n.TCP && other.TCP || n.UDP && other.UDP) {
				return errs.Invalidf("%s and %s cannot share port %d", other.Label, n.Label, n.Port)
			}
		}
	}
	if o.NeedsSecret() && o.Secret == "" {
		return errs.Invalidf("missing inbound credentials")
	}
	return nil
}

func (o Options) derive(purpose string, parts ...string) []byte {
	mac := hmac.New(sha256.New, []byte(o.Secret))
	mac.Write(py.Marshal(append([]string{purpose}, parts...)))
	return mac.Sum(nil)
}

func (o Options) Password(kind, name, password string) string {
	return base64.RawURLEncoding.EncodeToString(o.derive(kind+"-user", name, password))
}

func (o Options) UUID(name, password string) string {
	id := o.derive("vless-user", name, password)[:16]
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
}

func (o Options) ShortID() string { return hex.EncodeToString(o.derive("reality-short-id")[:8]) }

func (o Options) ServerKeys(kind string) (string, string) {
	key, _ := ecdh.X25519().NewPrivateKey(o.derive(kind + "-server"))
	return base64.RawURLEncoding.EncodeToString(key.Bytes()), base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes())
}
