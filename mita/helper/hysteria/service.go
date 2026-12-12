package hysteria

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"mita/helper/errs"
	"mita/helper/store"
	"mita/helper/traffic"
)

type Service struct {
	Root       string
	ConfigPath string
	Generation string
	Cert       string
	Key        string
	Client     *http.Client
	StatsURL   string
	last       map[string]Account
	pending    map[string]bool
	syncMu     sync.Mutex
	ipMu       sync.Mutex
	clientIPs  map[string]authAddress
}

func (s *Service) state() (object, []User, error) {
	raw, err := store.Read(filepath.Join(s.Root, "settings.json"), json.RawMessage("{}"), true)
	if err != nil {
		return nil, nil, err
	}
	var settings object
	if json.Unmarshal(raw, &settings) != nil || settings == nil {
		return nil, nil, errors.New("invalid settings")
	}
	raw, err = store.Read(filepath.Join(s.Root, "users.json"), json.RawMessage("[]"), true)
	if err != nil {
		return nil, nil, err
	}
	var users []User
	if json.Unmarshal(raw, &users) != nil || users == nil {
		return nil, nil, errors.New("invalid users")
	}
	for _, user := range users {
		if user.Username == "" {
			return nil, nil, errors.New("invalid user")
		}
	}
	return settings, users, nil
}

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.EscapedPath(), "/auth/") {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, "{\"error\":\"not found\"}")
		return
	}
	data, bodyErr := io.ReadAll(io.LimitReader(r.Body, 8193))
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	lease, err := store.LockDirectory(ctx, s.Root, false)
	if err == nil {
		defer lease.Close()
	} else if !errors.Is(err, context.DeadlineExceeded) {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	settings, users, err := s.state()
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	expected := text(settings["hysteria2_auth_secret"])
	if expected == "" || !equal(strings.TrimPrefix(r.URL.EscapedPath(), "/auth/"), expected) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, "{\"error\":\"not found\"}")
		return
	}
	id := ""
	if bodyErr == nil && len(data) > 0 && len(data) <= 8192 {
		var req struct{ Auth, Addr string }
		if json.Unmarshal(data, &req) == nil {
			id = Authenticate(req.Auth, users)
			if id != "" && enabled(settings) {
				if account, ok := Accounts(users)[id]; ok {
					s.rememberClientIP(id, account.Password, req.Addr)
				}
			}
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": id != "", "id": id})
}

func (s *Service) api(ctx context.Context, settings object, method, path string, payload any) ([]byte, error) {
	secret := text(settings["hysteria2_stats_secret"])
	if secret == "" || !enabled(settings) {
		return []byte("{}"), nil
	}
	var data []byte
	if payload != nil {
		var err error
		data, err = json.Marshal(payload)
		if err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, s.StatsURL+path, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", secret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 && resp.StatusCode != 204 {
		return nil, errors.New("Hysteria stats API returned an error")
	}
	data, err = io.ReadAll(io.LimitReader(resp.Body, 1024*1024+1))
	if err != nil || len(data) > 1024*1024 {
		return nil, errors.New("invalid Hysteria stats response")
	}
	return data, nil
}

func enabled(settings object) bool {
	return string(settings["hysteria2_enabled"]) == "true"
}

func (s *Service) generation() (string, error) {
	raw, err := os.ReadFile(s.Generation)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return strings.TrimSpace(string(raw)), err
}

func MigrateTraffic(state object) (object, error) {
	if state == nil {
		return nil, errs.Invalidf("invalid Hysteria traffic state")
	}
	if string(state["version"]) == "3" {
		return state, nil
	}
	if string(state["version"]) != "2" {
		raw, err := json.Marshal(state)
		if err != nil {
			return nil, err
		}
		state = object{"hours": raw, "counters": json.RawMessage("{}")}
	}
	var old object
	if json.Unmarshal(state["hours"], &old) != nil {
		return nil, errs.Invalidf("invalid Hysteria traffic history")
	}
	history := map[string]object{}
	for name, raw := range old {
		var buckets object
		if json.Unmarshal(raw, &buckets) != nil || buckets == nil {
			continue
		}
		swapped := object{}
		for hour, raw := range buckets {
			var counts []json.RawMessage
			if json.Unmarshal(raw, &counts) == nil && len(counts) == 2 {
				value, err := json.Marshal([]json.RawMessage{counts[1], counts[0]})
				if err != nil {
					return nil, err
				}
				swapped[hour] = value
			}
		}
		history[name] = swapped
	}
	data, err := json.Marshal(history)
	if err != nil {
		return nil, err
	}
	state["hours"], state["version"] = data, json.RawMessage("3")
	return state, nil
}

func (s *Service) checkpoint(ctx context.Context, settings object) error {
	if !enabled(settings) {
		return nil
	}
	before, err := s.generation()
	if err != nil {
		return err
	}
	data, err := s.api(ctx, settings, http.MethodGet, "/traffic", nil)
	if err != nil {
		return err
	}
	lease, err := store.LockDirectory(ctx, s.Root, true)
	if err != nil {
		return err
	}
	defer lease.Close()
	after, err := s.generation()
	if err != nil || before != after {
		return errors.New("Hysteria restarted during traffic collection")
	}
	var counters object
	if json.Unmarshal(data, &counters) != nil || counters == nil {
		return errors.New("invalid Hysteria traffic statistics")
	}
	path := filepath.Join(s.Root, "hysteria2-traffic.json")
	raw, err := store.Read(path, json.RawMessage("{}"), false)
	if err != nil {
		return err
	}
	var state object
	if json.Unmarshal(raw, &state) != nil {
		return errors.New("invalid Hysteria traffic history")
	}
	state, err = MigrateTraffic(state)
	if err != nil {
		return err
	}
	next, err := traffic.Checkpoint(state, counters, before, time.Now().Unix())
	if err != nil {
		return err
	}
	raw, err = json.Marshal(next)
	if err != nil {
		return err
	}
	return store.Write(path, raw)
}

func (s *Service) Poll(ctx context.Context) error {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	lease, err := store.LockDirectory(ctx, s.Root, true)
	if err != nil {
		return err
	}
	settings, _, err := s.state()
	lease.Close()
	if err != nil {
		return err
	}
	return s.checkpoint(ctx, settings)
}

func sameJSON(a, b []byte) bool {
	var left, right any
	return json.Unmarshal(a, &left) == nil && json.Unmarshal(b, &right) == nil && reflect.DeepEqual(left, right)
}

func (s *Service) syncConfig(ctx context.Context, collect bool) (object, map[string]Account, error) {
	lease, err := store.LockDirectory(ctx, s.Root, true)
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		if lease != nil {
			lease.Close()
		}
	}()
	settings, users, err := s.state()
	if err != nil {
		return nil, nil, err
	}
	accounts := Accounts(users)
	s.pruneClientIPs(accounts, enabled(settings))
	if !enabled(settings) {
		if err := os.Remove(s.ConfigPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, nil, err
		}
		return settings, accounts, nil
	}
	cfg, err := Config(settings, users, s.Cert, s.Key)
	if err != nil {
		return nil, nil, err
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return nil, nil, err
	}
	old, err := os.ReadFile(s.ConfigPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	if sameJSON(old, data) {
		return settings, accounts, nil
	}
	if err == nil && collect {
		lease.Close()
		lease = nil
		_ = s.checkpoint(ctx, settings)
		return s.syncConfig(ctx, false)
	}
	return settings, accounts, store.Write(s.ConfigPath, data)
}

func (s *Service) Sync(ctx context.Context) error {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	settings, accounts, err := s.syncConfig(ctx, true)
	if err != nil {
		return err
	}
	if s.pending == nil {
		s.pending = map[string]bool{}
	}
	for name, previous := range s.last {
		current, exists := accounts[name]
		if !exists || current.Password != previous.Password {
			s.pending[name] = true
		}
	}
	s.last = accounts
	if len(s.pending) > 0 && enabled(settings) {
		names := make([]string, 0, len(s.pending))
		for name := range s.pending {
			names = append(names, name)
		}
		sort.Strings(names)
		if _, err := s.api(ctx, settings, http.MethodPost, "/kick", names); err != nil {
			return err
		}
		clear(s.pending)
	}
	return nil
}

func (s *Service) Run(ctx context.Context) {
	syncTicker := time.NewTicker(2 * time.Second)
	pollTicker := time.NewTicker(time.Minute)
	defer syncTicker.Stop()
	defer pollTicker.Stop()
	lastSync := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-syncTicker.C:
			err := s.Sync(ctx)
			if ctx.Err() != nil {
				continue
			}
			message := ""
			if err != nil {
				message = err.Error()
			}
			if message != lastSync {
				if message == "" {
					log.Print("Hysteria configuration sync recovered")
				} else {
					log.Printf("Hysteria configuration sync failed: %s", message)
				}
				lastSync = message
			}
		case <-pollTicker.C:
			if err := s.Poll(ctx); err != nil && ctx.Err() == nil {
				log.Printf("Hysteria traffic collection failed: %v", err)
			}
		}
	}
}

func ServeInherited(ctx context.Context) error {
	fd, err := strconv.Atoi(os.Getenv("MITA_HTTP_LISTEN_FD"))
	if err != nil || fd < 3 {
		return errors.New("invalid Hysteria listener")
	}
	file := os.NewFile(uintptr(fd), "hysteria-auth")
	listener, err := net.FileListener(file)
	file.Close()
	if err != nil {
		return err
	}
	defer listener.Close()
	service := &Service{
		Root: os.Getenv("MITA_HTTP_DATA_DIR"), ConfigPath: "/hysteria-config/hysteria2.yaml",
		Generation: "/run/hysteria2/generation",
		Cert:       os.Getenv("MITA_HY2_TLS_CERT"), Key: os.Getenv("MITA_HY2_TLS_KEY"),
		StatsURL: "http://127.0.0.1:9090",
		Client: &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{Proxy: nil},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	if err := service.Sync(ctx); err != nil {
		log.Printf("initial Hysteria configuration sync failed: %v", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.Run(ctx)
	}()
	server := &http.Server{Handler: service, ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 10 * time.Second, MaxHeaderBytes: 16 * 1024, ErrorLog: log.New(io.Discard, "", 0)}
	go func() {
		<-ctx.Done()
		shutdown, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		_ = server.Shutdown(shutdown)
	}()
	err = server.Serve(listener)
	cancel()
	<-done
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
