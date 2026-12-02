package outbound

import (
	"encoding/base64"
	"encoding/json"
	"testing"
)

func TestShareLinks(t *testing.T) {
	vmess := base64.RawStdEncoding.EncodeToString([]byte("{\"add\":\"vm.example\",\"port\":\"443\",\"id\":\"uuid\",\"net\":\"ws\",\"path\":\"/ws\",\"tls\":\"tls\",\"ps\":\"VMess\"}"))
	ss := base64.RawURLEncoding.EncodeToString([]byte("aes-128-gcm:secret"))
	legacy := base64.RawStdEncoding.EncodeToString([]byte("aes-128-gcm:secret@ss.example:8388"))
	for _, tc := range []struct {
		link string
		kind string
		name string
	}{
		{"hysteria2://secret@hy.example:8443?sni=tls.example&alpn=h3&fp=firefox#Hysteria", "hysteria2", "Hysteria"},
		{"hy2://user:pass@hy.example:443#Hy2", "hysteria2", "Hy2"},
		{"vless://uuid@v.example:443?security=reality&pbk=example#DE", "vless", "DE"},
		{"trojan://secret@tcp.example:443?sni=tls.example&fp=firefox#TCP", "trojan", "TCP"},
		{"ss://" + ss + "@ss.example:8388#SS", "shadowsocks", "SS"},
		{"ss://" + legacy + "#Legacy", "shadowsocks", "Legacy"},
		{"vmess://" + vmess, "vmess", "VMess"},
		{"tuic://uuid:password@tuic.example:443#TUIC", "tuic", "TUIC"},
		{"socks5://user:secret@127.0.0.1:1080#SOCKS", "socks", "SOCKS"},
		{"https://user:secret@proxy.example:443#HTTP", "http", "HTTP"},
	} {
		out, name, err := ParseShareLink(tc.link)
		if err != nil || name != tc.name || out["type"] != tc.kind {
			t.Fatalf("parse %s: kind=%v name=%q err=%v", tc.kind, out["type"], name, err)
		}
		raw, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		var parsed object
		if err := json.Unmarshal(raw, &parsed); err != nil {
			t.Fatal(err)
		}
		if err := Validate(parsed, len(raw)); err != nil {
			t.Fatalf("generated %s configuration failed validation: %v", tc.kind, err)
		}
	}
}

func TestLinkOptions(t *testing.T) {
	hy, _, err := ParseShareLink("hysteria2://secret@hy.example:8443?sni=tls.example&alpn=h3&fp=firefox&obfs=salamander&obfs-password=ob")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := hy["tls"].(configObject)["utls"]; ok {
		t.Fatal("Hysteria fingerprint was not ignored")
	}
	if hy["obfs"].(configObject)["password"] != "ob" {
		t.Fatal("Hysteria obfuscation lost")
	}
	vless, _, err := ParseShareLink("vless://uuid@v.example:443?security=reality&pbk=example&support-x25519mlkem768=false&type=xhttp&path=%2Fsub&mode=packet-up&extra=%7B%22xPaddingBytes%22%3A%22100-500%22%7D")
	if err != nil {
		t.Fatal(err)
	}
	tls := vless["tls"].(configObject)
	if tls["reality"].(configObject)["support_x25519mlkem768"] != false {
		t.Fatal("REALITY flag lost")
	}
	transport := vless["transport"].(configObject)
	if string(transport["x_padding_bytes"].(json.RawMessage)) != "\"100-500\"" {
		t.Fatal("XHTTP padding lost")
	}
	for _, link := range []string{
		"ftp://example.com:1",
		"vless://uuid@v.example:443?security=reality",
		"vless://uuid@v.example:443?security=reality&pbk=x&support-x25519mlkem768=invalid",
		"ss://YWVzOnBhc3M@ss.example:8388?plugin=unsupported",
	} {
		if _, _, err := ParseShareLink(link); err == nil {
			t.Fatal("invalid link accepted")
		}
	}
}

func TestShareLinksAreLenientLikeURLSplit(t *testing.T) {
	_, name, err := ParseShareLink("vless://id@h.com:443?security=tls#50% off")
	if err != nil || name != "50% off" {
		t.Fatalf("stray percent in name: %q %v", name, err)
	}
	_, name, err = ParseShareLink("trojan://p%40ss%zz@h.com:443#Na%20me")
	if err != nil || name != "Na me" {
		t.Fatalf("stray percent in userinfo: %q %v", name, err)
	}
	cfg, _, err := ParseShareLink("vless://id@h.com:443?type=ws&path=/ws;ed=2048&security=tls#ws")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(cfg["transport"])
	if string(raw) != `{"path":"/ws;ed=2048","type":"ws"}` {
		t.Fatalf("semicolon in query value: %s", raw)
	}
}
