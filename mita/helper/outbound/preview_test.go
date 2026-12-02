package outbound

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
)

func TestSubscriptionPreview(t *testing.T) {
	source := "trojan://secret@a.example:443#NL%20\ntrojan://secret@b.example:443#B"
	result, err := ParseSubscription(source, nil)
	if err != nil || len(result.Servers) != 2 || result.Servers[0].Name != "NL" {
		t.Fatalf("unexpected preview: %+v %v", result, err)
	}
	digest := sha256.Sum256([]byte("[\"NL \", \"trojan\"]"))
	if result.Servers[0].Selector != hex.EncodeToString(digest[:]) {
		t.Fatal("existing subscription selector changed")
	}
	source = "{\"proxies\":[{\"name\":\"NL\",\"type\":\"trojan\",\"server\":\"a.example\",\"port\":443,\"password\":\"secret\"},{\"name\":\"unsupported\",\"type\":\"wireguard\"}],\"proxy-groups\":[{\"name\":\"Europe\",\"proxies\":[\"NL\",\"Main\"]},{\"name\":\"Main\",\"proxies\":[\"Europe\"]}]}"
	result, err = ParseSubscription(source, nil)
	if err != nil || result.Skipped != 1 || len(result.Servers) != 1 || len(result.Servers[0].Groups) != 2 {
		t.Fatalf("unexpected groups: %+v %v", result, err)
	}
	if _, _, err := ParseOutbound(json.RawMessage("{\"type\":\"socks\",\"server\":\"host\",\"server_port\":\"1080\"}")); err == nil {
		t.Fatal("string port accepted")
	}
}

func TestHealthTransitions(t *testing.T) {
	results := map[string]HealthResult{"NL": {OK: false, Error: "TLS\nfailed"}, "DE": {OK: true}}
	transition := Transition([]string{"DE", "removed"}, results)
	if len(transition.Events) != 2 || transition.Events[0].Name != "DE" || transition.Events[0].Down ||
		transition.Events[1].Name != "NL" || !transition.Events[1].Down {
		t.Fatalf("incorrect transitions: %+v", transition)
	}
	state := ChannelState{}.Configure(true, true, results)
	if len(state.Pending) != 1 || state.Pending[0].Reason != "TLS failed" {
		t.Fatalf("incorrect queue: %+v", state)
	}
	state.Pending[0].Remaining = []string{"-1001"}
	state = state.Add(true, "NL", true, "different")
	if len(state.Pending) != 1 || len(state.Pending[0].Remaining) != 1 {
		t.Fatal("repeat failure lost retry state")
	}
	state = state.Add(true, "NL", false, "")
	if len(state.Pending) != 2 || state.Pending[1].Down {
		t.Fatal("recovery not queued")
	}
}
