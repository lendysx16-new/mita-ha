package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"mita/helper/adminapi"
	"mita/helper/catalog"
	"mita/helper/database"
	"mita/helper/hysteria"
	"mita/helper/mieru"
	"mita/helper/publicapi"
	"mita/helper/store"
	"mita/helper/worker"
)

func rootPath() string {
	if root := os.Getenv("MITA_HTTP_DATA_DIR"); root != "" {
		return root
	}
	return "/data"
}

func envDefault(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func initialize(ctx context.Context, root string) error {
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	lease, err := store.LockDirectory(ctx, root, true)
	if err != nil {
		return err
	}
	defer lease.Close()
	messages, err := mieru.Initialize(root, syscall.Access("/usr/local/bin/awgm-box", 1) == nil)
	if err != nil {
		return err
	}
	for _, message := range messages {
		fmt.Println(message)
	}
	return nil
}

func configureMieruEnvironment(root string) {
	for key, value := range map[string]string{
		"MITA_CONFIG_JSON_FILE": filepath.Join(root, "mita-server.json"),
		"MITA_LOG_NO_TIMESTAMP": "true", "MITA_UDS_PATH": filepath.Join(root, "mita.sock"),
		"MITA_INSECURE_UDS": "1",
	} {
		_ = os.Setenv(key, value)
	}
}

func Serve(ctx context.Context, root string) error {
	configureMieruEnvironment(root)
	password := os.Getenv("MITA_ADMIN_PASSWORD")
	if utf8.RuneCountInString(password) < 24 {
		return errors.New("set MITA_ADMIN_PASSWORD to a password of at least 24 characters")
	}
	if err := initialize(ctx, root); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	statusDir, err := os.MkdirTemp("", "mita-db-status-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(statusDir)
	webDir := envDefault("MITA_HTTP_WEB_DIR", "/app/web")
	data, err := os.ReadFile(envDefault("MITA_HTTP_CATALOG", "/app/clients.json"))
	if err != nil {
		return err
	}
	var document struct{ Clients []map[string]json.RawMessage }
	if err := json.Unmarshal(data, &document); err != nil {
		return err
	}
	clients, err := catalog.Public(document.Clients)
	if err != nil {
		return err
	}
	encodedClients, err := json.Marshal(clients)
	if err != nil {
		return err
	}
	resolver, err := catalog.NewResolver(data, &http.Client{Timeout: 10 * time.Second}, "https://api.github.com")
	if err != nil {
		return err
	}
	router := adminapi.NewRoutingController(root)
	raw, err := store.Read(filepath.Join(root, "settings.json"), nil, true)
	if err != nil {
		return err
	}
	var settings map[string]json.RawMessage
	if json.Unmarshal(raw, &settings) != nil || settings == nil {
		return errors.New("invalid backend settings")
	}
	if err := router.Start(settings); err != nil {
		fmt.Fprintf(os.Stderr, "[web] awgm-box unavailable at startup: %v\n", err)
	}
	defer router.Stop()
	ips := []string{"127.0.0.1", "::1"}
	for _, ip := range strings.Split(os.Getenv("MITA_ADMIN_ALLOWED_IPS"), ",") {
		if ip = strings.TrimSpace(ip); ip != "" {
			ips = append(ips, ip)
		}
	}
	admin := &adminapi.Server{
		Username: envDefault("MITA_ADMIN_USERNAME", "admin"), Password: password, IPs: ips,
		DataDir: root, WebDir: webDir, DBStatusDir: statusDir, Routing: router,
	}
	public := &publicapi.Server{DataDir: root, Users: filepath.Join(root, "users.json"), WebDir: webDir, Resolver: resolver, Clients: encodedClients}
	hy := &hysteria.Service{
		Root: root, ConfigPath: "/hysteria-config/hysteria2.yaml", Generation: "/run/hysteria2/generation",
		Cert: os.Getenv("MITA_HY2_TLS_CERT"), Key: os.Getenv("MITA_HY2_TLS_KEY"),
		StatsURL: "http://127.0.0.1:9090",
		Client: &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{Proxy: nil},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	admin.HysteriaClientIPs = hy.ClientIPs
	if err := hy.Sync(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "[web] initial Hysteria configuration sync failed: %v\n", err)
	}
	type endpoint struct {
		address      string
		handler      http.Handler
		writeTimeout time.Duration
	}
	endpoints := []endpoint{{"127.0.0.1:8098", admin, 10 * time.Minute}, {"127.0.0.1:8099", public, 60 * time.Second}, {"127.0.0.1:8097", hy, 10 * time.Second}}
	servers := []*http.Server{}
	listeners := []net.Listener{}
	defer func() {
		for _, listener := range listeners {
			_ = listener.Close()
		}
	}()
	for _, endpoint := range endpoints {
		listener, err := net.Listen("tcp4", endpoint.address)
		if err != nil {
			return err
		}
		listeners = append(listeners, listener)
		servers = append(servers, &http.Server{Handler: endpoint.handler, ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:  30 * time.Second,
			WriteTimeout: endpoint.writeTimeout, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 * 1024, ErrorLog: log.New(io.Discard, "", 0)})
	}
	var group sync.WaitGroup
	failures := make(chan error, 8)
	run := func(task func() error) {
		group.Add(1)
		go func() {
			defer group.Done()
			if err := task(); err != nil && ctx.Err() == nil && !errors.Is(err, http.ErrServerClosed) {
				select {
				case failures <- err:
				default:
				}
			}
		}()
	}
	for i, server := range servers {
		server, listener := server, listeners[i]
		run(func() error { return server.Serve(listener) })
	}
	run(func() error { hy.Run(ctx); return nil })
	run(func() error {
		db := database.Worker{Root: root, Status: statusDir}
		db.Run(ctx)
		return nil
	})
	if router.Available {
		run(func() error { router.Run(ctx); return nil })
		for _, kind := range []string{"health", "geo", "subscriptions"} {
			kind := kind
			run(func() error { return worker.RunWithPublisher(ctx, kind, root, router.Publish) })
		}
	}
	fmt.Println("[web] native Go backend listening on 127.0.0.1:8097-8099")
	var result error
	select {
	case <-ctx.Done():
	case result = <-failures:
	}
	cancel()
	shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	for _, server := range servers {
		if err := server.Shutdown(shutdown); err != nil {
			_ = server.Close()
		}
	}
	done := make(chan struct{})
	go func() { group.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
	return result
}

func Command(ctx context.Context, args []string) error {
	switch args[0] {
	case "healthcheck":
		conn, err := net.DialTimeout("tcp4", "127.0.0.1:8098", 1500*time.Millisecond)
		if err == nil {
			conn.Close()
		}
		return err
	case "init-backend":
		configureMieruEnvironment(rootPath())
		return initialize(ctx, rootPath())
	case "serve-backend":
		return Serve(ctx, rootPath())
	case "restore-postgres":
		if len(args) != 2 {
			return errors.New("usage: mita-helper restore-postgres latest|BACKUP_ID")
		}
		return restore(ctx, rootPath(), args[1])
	default:
		return errors.New("unknown backend command")
	}
}
