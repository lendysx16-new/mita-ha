package ingress

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	C "github.com/metacubex/mihomo/constant"

	"mita/helper/hysteria"
	"mita/helper/py"
	"mita/helper/traffic"
)

func TestCheckpointLegacy(t *testing.T) {
	root := t.TempDir()
	marker := filepath.Join(root, "generation")
	hour := time.Now().Unix() / 3600
	for file, raw := range map[string][]byte{
		"generation":    []byte("previous\n"),
		"settings.json": []byte(`{"hysteria2_stats_secret":"test-key"}`),
		"hysteria2-traffic.json": py.Marshal(map[string]any{
			"version": 2, "generation": "previous", "counters": map[string][]int{"dev": {20, 10}},
			"hours": map[string]any{"dev": map[int64][]int{hour: {20, 10}}},
		}),
	} {
		if err := os.WriteFile(filepath.Join(root, file), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "test-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"dev":{"tx":23,"rx":15}}`)
	}))
	defer api.Close()
	for i := 0; i < 2; i++ {
		if err := checkpointLegacy(context.Background(), root, marker, api.URL); err != nil {
			t.Fatal(err)
		}
		state, err := hysteria.History(root)
		if err != nil {
			t.Fatal(err)
		}
		var down, up int64
		for _, row := range traffic.HysteriaHistory(state, "dev", time.Now().Unix()) {
			down += row[2]
			up += row[3]
		}
		if down != 15 || up != 23 {
			t.Fatal("incorrect legacy deltas", down, up)
		}
	}
}

func TestIngressPolicies(t *testing.T) {
	for _, routed := range []bool{false, true} {
		g := newGateway(config{Router: routed, Users: map[string]account{"alice": {}, "bob": {AllowPrivateIP: true}}})
		for _, tc := range []struct {
			name, ip string
			want     bool
		}{
			{"missing", "192.0.2.1", false}, {"alice", "192.0.2.1", true},
			{"alice", "10.0.0.1", false}, {"alice", "100.64.0.1", false}, {"alice", "fe80::1", false},
			{"bob", "10.0.0.1", true}, {"bob", "::1", false}, {"bob", "::ffff:127.0.0.1", false}, {"bob", "0.0.0.0", false},
		} {
			m := &C.Metadata{InUser: tc.name, DstIP: netip.MustParseAddr(tc.ip)}
			if ok := g.authorize(m); ok != tc.want || (ok && ((routed && m.SpecialProxy != "router") || (!routed && m.SpecialProxy != "DIRECT"))) {
				t.Fatal("unexpected access or route", tc, m.SpecialProxy)
			}
		}
		if g.authorize(&C.Metadata{InUser: "bob", Host: "localhost"}) {
			t.Fatal("allowed loopback by name")
		}
	}
}
