package server

import "testing"

func TestDomainTrafficHostname(t *testing.T) {
	for input, want := range map[string]string{
		"Api.Example.COM.:443": "api.example.com",
		"192.0.2.1:443":      "",
		"[2001:db8::1]:443":  "",
		"example.com":       "",
		"example.com/a:443": "",
	} {
		if got := hysteriaDomain(input); got != want {
			t.Errorf("hysteriaDomain(%q) = %q; want %q", input, got, want)
		}
	}
}
