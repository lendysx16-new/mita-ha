package outbound

import (
	"encoding/json"
	"strings"
	"testing"

	"mita/helper/py"
)

const awgKey = "ICEiIyQlJicoKSorLC0uLzAxMjM0NTY3ODk6Ozw9Pj8="

func awgConf(extra string) string {
	return "[Interface]\n# Name = test\nPrivateKey = " + awgKey + "\nAddress = 10.9.0.2/32, fd00::2/128\nDNS = 1.1.1.1\nMTU = 1280\n" +
		"Jc = 4\nJmin = 40\nJmax = 70\nS1 = 15\nS2 = 16\nS3 = 17\nS4 = 18\nH1 = 100-200\nH2 = 300-400\nH3 = 500-600\nH4 = 700-800\n" +
		"I1 = <b 0xf6ab3267fa><r 10>\nHeaderProtectionKey = " + awgKey + "\nContentPaddingAddition = 0-16\nRekeyAfterTime = 100-140\n" +
		"RekeyTimeout = 5\nRejectAfterTime = 180\nKeepaliveTimeout = 10\nMaxHandshakeAttempts = 20\nRandomTrailers = on\nDisableCookies = true\n" +
		extra + "\n[Peer]\nPublicKey = " + awgKey + "\nPresharedKey = " + awgKey + "\nEndpoint = [2001:db8::1]:51821\n" +
		"AllowedIPs = 0.0.0.0/0, ::/0\nPersistentKeepalive = 20-30\n"
}

func TestParseAWG31Config(t *testing.T) {
	out, name, err := ParseOutbound(py.Marshal(awgConf("")))
	if err != nil {
		t.Fatal(err)
	}
	if name != "2001:db8::1" {
		t.Fatalf("name = %q", name)
	}
	var got map[string]any
	if err := json.Unmarshal(py.Marshal(out), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"type": "awg", "useIntegratedTun": false, "private_key": awgKey,
		"address": []any{"10.9.0.2/32", "fd00::2/128"}, "mtu": 1280.0,
		"jc": 4.0, "jmin": 40.0, "jmax": 70.0, "s1": 15.0, "s2": 16.0, "s3": 17.0, "s4": 18.0,
		"h1": "100-200", "h2": "300-400", "h3": "500-600", "h4": "700-800", "i1": "<b 0xf6ab3267fa><r 10>",
		"header_protection_key": awgKey, "content_padding_addition": "0-16", "rekey_after_time": "100-140",
		"rekey_timeout": "5", "reject_after_time": "180", "keepalive_timeout": "10", "max_handshake_attempts": "20",
		"random_trailers": true, "disable_cookies": true,
		"peers": []any{map[string]any{
			"address": "2001:db8::1", "port": 51821.0, "public_key": awgKey, "preshared_key": awgKey,
			"allowed_ips": []any{"0.0.0.0/0", "::/0"}, "persistent_keepalive_interval": "20-30",
		}},
	}
	if string(py.Marshal(got)) != string(py.Marshal(want)) {
		t.Fatalf("got  %s\nwant %s", py.Marshal(got), py.Marshal(want))
	}
}

func TestParseAWGConfigKeepaliveNumber(t *testing.T) {
	conf := "[Interface]\nPrivateKey = " + awgKey + "\nAddress = 10.0.0.2/32\nRandomTrailers = false\n[Peer]\nPublicKey = " + awgKey +
		"\nEndpoint = awg.example:51820\nAllowedIPs = 0.0.0.0/0\nPersistentKeepalive = 25\n"
	out, name, err := ParseOutbound(py.Marshal(conf))
	if err != nil {
		t.Fatal(err)
	}
	if name != "awg.example" {
		t.Fatalf("name = %q", name)
	}
	if _, ok := out["random_trailers"]; ok {
		t.Fatal("random_trailers false must be omitted")
	}
	peer := asObject(asList(out["peers"])[0])
	if string(peer["persistent_keepalive_interval"]) != "25" || string(peer["port"]) != "51820" {
		t.Fatalf("peer = %s", py.Marshal(peer))
	}
}

func TestParseAWGConfigErrors(t *testing.T) {
	peer := "\n[Peer]\nPublicKey = " + awgKey + "\nEndpoint = awg.example:51820\nAllowedIPs = 0.0.0.0/0\n"
	base := "[Interface]\nPrivateKey = " + awgKey + "\nAddress = 10.0.0.2/32\n"
	cases := map[string]string{
		"no private key":  "[Interface]\nAddress = 10.0.0.2/32\n" + peer,
		"no peer":         base,
		"unknown key":     base + "Bogus = 1\n" + peer,
		"hpk small s":     base + "HeaderProtectionKey = " + awgKey + "\nS1 = 5\nS2 = 15\nS3 = 15\nS4 = 15\n" + peer,
		"hpk bad":         base + "HeaderProtectionKey = abc\nS1 = 15\nS2 = 15\nS3 = 15\nS4 = 15\n" + peer,
		"jmin over jmax":  base + "Jmin = 80\nJmax = 40\n" + peer,
		"bad endpoint":    base + "\n[Peer]\nPublicKey = " + awgKey + "\nEndpoint = awg.example\n",
		"no endpoint":     base + "\n[Peer]\nPublicKey = " + awgKey + "\nAllowedIPs = 0.0.0.0/0\n",
		"bad range":       base + "RekeyTimeout = soon\n" + peer,
		"bad bool":        base + "DisableCookies = maybe\n" + peer,
		"unknown section": base + "[Wat]\n" + peer,
		"two interfaces":  base + base + peer,
	}
	for name, conf := range cases {
		if _, _, err := ParseOutbound(py.Marshal(conf)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestIsAWGConfig(t *testing.T) {
	if !IsAWGConfig("[Interface]\nPrivateKey = x") || IsAWGConfig("vless://x") || IsAWGConfig(strings.Repeat("[", 3)) {
		t.Fatal("IsAWGConfig detection is wrong")
	}
}
