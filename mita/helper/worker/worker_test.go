package worker

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"mita/helper/outbound"
)

func TestHealthConfirmation(t *testing.T) {
	entry := json.RawMessage("{\"name\":\"nl\",\"port\":1081}")
	load := func(context.Context) ([]json.RawMessage, error) {
		return []json.RawMessage{entry}, nil
	}
	tests := []struct {
		name      string
		previous  []string
		recoverAt int
		wantCalls int
		wantOK    bool
	}{
		{name: "transient", recoverAt: 2, wantCalls: 2, wantOK: true},
		{name: "confirmed", wantCalls: 3},
		{name: "already down", previous: []string{"nl"}, wantCalls: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			delays := []time.Duration{}
			check := func(context.Context, json.RawMessage) (outbound.ProbeResult, error) {
				calls++
				return outbound.ProbeResult{OK: calls == tc.recoverAt, Error: "timeout"}, nil
			}
			pause := func(_ context.Context, delay time.Duration) bool {
				delays = append(delays, delay)
				return true
			}
			results, err := collectHealth(context.Background(), load, check, pause, tc.previous)
			if err != nil || len(results) != 1 || results["nl"].Result.OK != tc.wantOK || calls != tc.wantCalls {
				t.Fatalf("unexpected confirmation: calls=%d, results=%v, err=%v", calls, results, err)
			}
			if len(delays) != tc.wantCalls-1 {
				t.Fatal("unexpected confirmation count")
			}
			for _, delay := range delays {
				if delay != 5*time.Second {
					t.Fatal("confirmation interval changed")
				}
			}
		})
	}
}

func TestHealthChangedDuringConfirmation(t *testing.T) {
	initial := json.RawMessage("{\"name\":\"nl\",\"port\":1081,\"password\":\"old\"}")
	updated := json.RawMessage("{\"name\":\"nl\",\"port\":1081,\"password\":\"new\"}")
	loads, probes := 0, 0
	load := func(context.Context) ([]json.RawMessage, error) {
		loads++
		if loads == 1 {
			return []json.RawMessage{initial}, nil
		}
		return []json.RawMessage{updated}, nil
	}
	check := func(context.Context, json.RawMessage) (outbound.ProbeResult, error) {
		probes++
		return outbound.ProbeResult{Error: "timeout"}, nil
	}
	result, err := collectHealth(context.Background(), load, check, func(context.Context, time.Duration) bool {
		return true
	}, nil)
	if err != nil || len(result) != 0 || probes != 1 {
		t.Fatal("stale health result was not discarded")
	}
}

func TestHealthShutdown(t *testing.T) {
	entry := json.RawMessage("{\"name\":\"nl\",\"port\":1081}")
	load := func(context.Context) ([]json.RawMessage, error) {
		return []json.RawMessage{entry}, nil
	}
	check := func(context.Context, json.RawMessage) (outbound.ProbeResult, error) {
		return outbound.ProbeResult{Error: "timeout"}, nil
	}
	result, err := collectHealth(context.Background(), load, check, func(context.Context, time.Duration) bool {
		return false
	}, nil)
	if err != context.Canceled || !reflect.DeepEqual(result, map[string]sample(nil)) {
		t.Fatal("confirmation did not stop on shutdown")
	}
}
