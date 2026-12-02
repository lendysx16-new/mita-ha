package outbound

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestRestartBackoff(t *testing.T) {
	var state restartState
	state.set(json.RawMessage("{\"inbounds\":[]}"))
	calls := 0
	start := func(raw json.RawMessage) error {
		calls++
		if string(raw) != "{\"inbounds\":[]}" {
			t.Fatal("desired configuration changed")
		}
		if calls < 3 {
			return errors.New("temporarily unavailable")
		}
		return nil
	}
	state.tick(time.Now(), false, start)
	if calls != 1 || state.delay != 2*time.Second {
		t.Fatal("initial retry delay changed")
	}
	state.tick(state.next.Add(-time.Millisecond), false, start)
	if calls != 1 {
		t.Fatal("retried before deadline")
	}
	state.tick(state.next, false, start)
	if calls != 2 || state.delay != 4*time.Second {
		t.Fatal("backoff did not increase")
	}
	state.tick(state.next, false, start)
	if calls != 3 || state.delay != time.Second || !state.next.IsZero() {
		t.Fatal("backoff not reset after recovery")
	}
	state.tick(time.Now(), true, start)
	state.set(nil)
	state.tick(time.Now(), false, start)
	if calls != 3 {
		t.Fatal("running or disabled worker restarted")
	}
}
