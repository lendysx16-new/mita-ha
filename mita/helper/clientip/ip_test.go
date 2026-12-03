package clientip

import "testing"

func TestParseEndpoint(t *testing.T) {
	for input, want := range map[string]string{
		"192.0.2.1:443":          "192.0.2.1",
		"[2001:db8::1]:12345":    "2001:db8::1",
		"[::ffff:192.0.2.1]:443": "192.0.2.1",
		"[fe80::1%eth0]:443":     "fe80::1",
		"192.0.2.1:0":            "",
		"192.0.2.1:65536":        "",
		"192.0.2.1":              "",
		"hostname:443":           "",
		"2001:db8::1:443":        "",
		"[::]:443":               "",
		"224.0.0.1:443":          "",
	} {
		if got := ParseEndpoint(input); got != want {
			t.Errorf("ParseEndpoint(%q) = %q; want %q", input, got, want)
		}
	}
}
