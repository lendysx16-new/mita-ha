package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"mita/helper/geo"
	"mita/helper/outbound"
	"mita/helper/store"
)

const (
	healthInitial = 15 * time.Second
	healthUp      = 5 * time.Minute
	healthDown    = 30 * time.Second
	confirmDelay  = 5 * time.Second
	confirmCount  = 2
)

type object = map[string]json.RawMessage

type publication struct {
	Kind    string          `json:"kind"`
	Payload json.RawMessage `json:"payload"`
}

type acknowledgement struct {
	OK   bool     `json:"ok"`
	Down []string `json:"down"`
}

type publishFunc func(string, any) (acknowledgement, error)
type loadFunc func(context.Context) ([]json.RawMessage, error)
type probeFunc func(context.Context, json.RawMessage) (outbound.ProbeResult, error)
type waitFunc func(context.Context, time.Duration) bool

func wait(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func settings(ctx context.Context, root string) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	lease, err := store.LockDirectory(ctx, root, false)
	if err != nil {
		return nil, err
	}
	defer lease.Close()
	raw, err := store.Read(filepath.Join(root, "settings.json"), json.RawMessage("{}"), true)
	if err != nil {
		return nil, err
	}
	var value object
	if json.Unmarshal(raw, &value) != nil || value == nil {
		return nil, errors.New("invalid settings")
	}
	return raw, nil
}

func entries(ctx context.Context, root string) ([]json.RawMessage, error) {
	raw, err := settings(ctx, root)
	if err != nil {
		return nil, err
	}
	var cfg struct{ Outbounds []json.RawMessage }
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, err
	}
	if len(cfg.Outbounds) > 32 {
		return nil, errors.New("too many outbounds")
	}
	return cfg.Outbounds, nil
}

func nameOf(raw json.RawMessage) string {
	var entry struct{ Name string }
	_ = json.Unmarshal(raw, &entry)
	return entry.Name
}

func same(a, b json.RawMessage) bool {
	var left, right any
	return json.Unmarshal(a, &left) == nil && json.Unmarshal(b, &right) == nil && reflect.DeepEqual(left, right)
}

func concise(value string) string {
	if value == "" {
		value = "unknown error"
	}
	runes := []rune(strings.Join(strings.Fields(value), " "))
	return string(runes[:min(300, len(runes))])
}

func envDefault(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func probe(ctx context.Context, raw json.RawMessage) (outbound.ProbeResult, error) {
	var entry outbound.ProbeEntry
	if err := json.Unmarshal(raw, &entry); err != nil {
		return outbound.ProbeResult{}, err
	}
	primary := envDefault("MITA_OUTBOUND_PROBE_URL", "https://www.gstatic.com/generate_204")
	fallback := envDefault("MITA_OUTBOUND_PROBE_FALLBACK_URL", "https://cp.cloudflare.com/generate_204")
	result, err := outbound.Probe(outbound.ProbeRequest{Entry: entry, Timeout: 8, URL: primary})
	if err != nil || result.OK || primary == fallback || ctx.Err() != nil {
		return result, err
	}
	second, err := outbound.Probe(outbound.ProbeRequest{Entry: entry, Timeout: 8, URL: fallback})
	if err != nil {
		return second, err
	}
	if second.OK {
		fmt.Fprintln(os.Stderr, "[web] outbound primary probe failed; fallback succeeded")
	} else {
		second.Error = "primary: " + concise(result.Error) + "; fallback: " + concise(second.Error)
	}
	return second, nil
}

type sample struct {
	Entry  json.RawMessage      `json:"entry"`
	Result outbound.ProbeResult `json:"result"`
}

func collectHealth(ctx context.Context, load loadFunc, check probeFunc, pause waitFunc, previouslyDown []string) (map[string]sample, error) {
	initial, err := load(ctx)
	if err != nil {
		return nil, err
	}
	down := map[string]bool{}
	for _, name := range previouslyDown {
		down[name] = true
	}
	results := map[string]sample{}
	pending := []string{}
	for _, entry := range initial {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		name := nameOf(entry)
		if name == "" {
			return nil, errors.New("invalid outbound name")
		}
		result, err := check(ctx, entry)
		if err != nil {
			return nil, err
		}
		results[name] = sample{Entry: entry, Result: result}
		if !result.OK && !down[name] {
			pending = append(pending, name)
			fmt.Fprintf(os.Stderr, "[web] outbound %s probe failed; confirming: %s\n", name, concise(result.Error))
		}
	}
	sort.Strings(pending)
	for attempt := 0; attempt < confirmCount && len(pending) > 0; attempt++ {
		if !pause(ctx, confirmDelay) {
			return nil, context.Canceled
		}
		current, err := load(ctx)
		if err != nil {
			return nil, err
		}
		byName := map[string]json.RawMessage{}
		for _, raw := range current {
			byName[nameOf(raw)] = raw
		}
		next := []string{}
		for _, name := range pending {
			entry, exists := byName[name]
			if !exists || !same(entry, results[name].Entry) {
				delete(results, name)
				continue
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			result, err := check(ctx, entry)
			if err != nil {
				return nil, err
			}
			results[name] = sample{Entry: entry, Result: result}
			if !result.OK {
				next = append(next, name)
			}
		}
		pending = next
	}
	return results, nil
}

func runHealth(ctx context.Context, root string, publish publishFunc) error {
	delay := healthInitial
	down := []string{}
	for wait(ctx, delay) {
		delay = healthUp
		results, err := collectHealth(ctx, func(ctx context.Context) ([]json.RawMessage, error) {
			return entries(ctx, root)
		}, probe, wait, down)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "[web] outbound health check failed")
			continue
		}
		ack, err := publish("health", results)
		if err != nil {
			return err
		}
		if ack.OK {
			down = ack.Down
		}
		if len(down) > 0 {
			delay = healthDown
		}
	}
	return nil
}

func runGeo(ctx context.Context, root string, publish publishFunc) error {
	for delay := time.Second; wait(ctx, delay); {
		delay = 5 * time.Minute
		raw, err := settings(ctx, root)
		if err != nil {
			fmt.Fprintln(os.Stderr, "[web] Geo update failed; keeping the previous lists")
			continue
		}
		result := geo.Refresh(geo.RefreshRequest{Settings: raw, DataDir: root})
		for _, line := range result.Log {
			fmt.Fprintln(os.Stderr, line)
		}
		if ctx.Err() != nil {
			return nil
		}
		ack, err := publish("geo", result.Fresh)
		if err != nil {
			return err
		}
		if !ack.OK {
			fmt.Fprintln(os.Stderr, "[web] Geo update failed; keeping the previous lists")
		} else {
			delay = 24 * time.Hour
		}
	}
	return nil
}

func runSubscriptions(ctx context.Context, root string, publish publishFunc) error {
	for delay := 30 * time.Second; wait(ctx, delay); delay = 5 * time.Minute {
		current, err := entries(ctx, root)
		if err != nil {
			fmt.Fprintln(os.Stderr, "[web] outbound subscription refresh could not finish")
			continue
		}
		now := time.Now()
		raw, err := json.Marshal(map[string]any{"entries": current, "now": float64(now.UnixNano()) / 1e9})
		if err != nil {
			return err
		}
		result, err := outbound.Commands["subscription-refresh-collect"](raw)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "[web] outbound subscription refresh could not finish")
			continue
		}
		ack, err := publish("subscriptions", result)
		if err != nil {
			return err
		}
		if !ack.OK {
			fmt.Fprintln(os.Stderr, "[web] outbound subscription refresh could not finish")
		}
	}
	return nil
}

func Run(ctx context.Context, kind, root string, input io.Reader, output io.Writer) error {
	if root == "" {
		return errors.New("missing worker data directory")
	}
	encoder, decoder := json.NewEncoder(output), json.NewDecoder(input)
	publish := func(kind string, value any) (acknowledgement, error) {
		raw, err := json.Marshal(value)
		if err != nil {
			return acknowledgement{}, err
		}
		if err := encoder.Encode(publication{Kind: kind, Payload: raw}); err != nil {
			return acknowledgement{}, err
		}
		var ack acknowledgement
		err = decoder.Decode(&ack)
		return ack, err
	}
	switch kind {
	case "health":
		return runHealth(ctx, root, publish)
	case "geo":
		return runGeo(ctx, root, publish)
	case "subscriptions":
		return runSubscriptions(ctx, root, publish)
	default:
		return errors.New("unknown background worker")
	}
}

func Probe(ctx context.Context, raw json.RawMessage) (outbound.ProbeResult, error) {
	return probe(ctx, raw)
}

func RunWithPublisher(ctx context.Context, kind, root string, callback func(context.Context, string, json.RawMessage) ([]string, error)) error {
	publish := func(kind string, value any) (acknowledgement, error) {
		raw, err := json.Marshal(value)
		if err != nil {
			return acknowledgement{}, err
		}
		down, err := callback(ctx, kind, raw)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[web] %s update failed\n", kind)
			return acknowledgement{OK: false}, nil
		}
		return acknowledgement{OK: true, Down: down}, nil
	}
	switch kind {
	case "health":
		return runHealth(ctx, root, publish)
	case "geo":
		return runGeo(ctx, root, publish)
	case "subscriptions":
		return runSubscriptions(ctx, root, publish)
	default:
		return errors.New("unknown background worker")
	}
}
