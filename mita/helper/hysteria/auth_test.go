package hysteria

import (
	"encoding/base64"
	"testing"
)

func TestAuthenticateReplacementCharacter(t *testing.T) {
	users := []User{{Username: "alice", Password: "pa�ss"}}
	encode := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	escape := "\\u"
	cases := map[string]string{
		"[\"alice\",\"pa�ss\"]":                                    "alice",
		"[\"alice\",\"pa" + escape + "fffdss\"]":                   "alice",
		"[\"alice\",\"pa" + escape + "d800ss\"]":                   "",
		"[\"alice\",\"pa" + escape + "dc00ss\"]":                   "",
		"[\"alice\",\"pa" + escape + "d800\"]":                     "",
		"[\"alice\",\"pa" + escape + "d800" + escape + "d800ss\"]": "",
		"[\"alice\",\"pa\\" + escape + "d800ss\"]":                 "",
	}
	for raw, want := range cases {
		if got := Authenticate(encode(raw), users); got != want {
			t.Fatalf("%s: got %q want %q", raw, got, want)
		}
	}
	emoji := []User{{Username: "b\U0001F600", Password: "x"}}
	if got := Authenticate(encode("[\"b"+escape+"d83d"+escape+"de00\",\"x\"]"), emoji); got != "b\U0001F600" {
		t.Fatalf("surrogate pair rejected: %q", got)
	}
}
