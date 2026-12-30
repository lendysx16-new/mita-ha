package ingress

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mita/helper/hysteria"
	"mita/helper/py"
	"mita/helper/store"
	"mita/helper/traffic"
)

func PrepareMigration(ctx context.Context, root string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	lease, err := store.LockDirectory(ctx, root, true)
	if err != nil {
		return err
	}
	defer lease.Close()
	if err := loadHistory(root); err != nil {
		return err
	}
	e := &Engine{root: root, listen: "0.0.0.0", counters: make(map[string]*counter)}
	cfg, _, err := e.load()
	if err != nil {
		return err
	}
	if _, err = e.prepare(cfg); err != nil {
		return err
	}
	if !cfg.Hy2Enabled {
		return nil
	}
	return checkpointLegacy(ctx, root, "/run/hysteria2/generation", "http://127.0.0.1:9090/traffic")
}

func checkpointLegacy(ctx context.Context, root, marker, url string) error {
	generation, err := os.ReadFile(marker)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	raw, err := store.Read(filepath.Join(root, "settings.json"), nil, true)
	if err != nil {
		return err
	}
	var settings struct {
		Secret string `json:"hysteria2_stats_secret"`
	}
	if json.Unmarshal(raw, &settings) != nil || settings.Secret == "" {
		return errors.New("missing Hysteria 2 stats secret")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", settings.Secret)
	client := http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Hysteria 2 stats returned %d", resp.StatusCode)
	}
	var counters map[string]json.RawMessage
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&counters); err != nil {
		return err
	}
	after, err := os.ReadFile(marker)
	if err != nil || string(after) != string(generation) {
		return errors.New("Hysteria 2 restarted during migration")
	}
	state, err := hysteria.History(root)
	if err != nil {
		return err
	}
	updated, err := traffic.Checkpoint(state, counters, strings.TrimSpace(string(generation)), time.Now().Unix())
	if err != nil {
		return err
	}
	return store.Write(filepath.Join(root, "hysteria2-traffic.json"), py.Marshal(updated))
}
