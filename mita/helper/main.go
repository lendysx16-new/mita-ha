package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"syscall"

	"mita/helper/adminapi"
	"mita/helper/backend"
	"mita/helper/backup"
	"mita/helper/catalog"
	"mita/helper/database"
	"mita/helper/egress"
	"mita/helper/errs"
	"mita/helper/geo"
	"mita/helper/hysteria"
	"mita/helper/mieru"
	"mita/helper/notify"
	"mita/helper/outbound"
	"mita/helper/publicapi"
	"mita/helper/settings"
	"mita/helper/store"
	"mita/helper/traffic"
	"mita/helper/worker"
)

type Handler = func(json.RawMessage) (any, error)

func commands() map[string]Handler {
	all := map[string]Handler{}
	for _, group := range []map[string]Handler{
		notify.Commands, egress.Commands, geo.Commands, settings.Commands, traffic.Commands,
		catalog.Commands, publicapi.Commands, store.Commands, adminapi.Commands, outbound.Commands, backup.Commands, database.Commands, hysteria.Commands, mieru.Commands,
	} {
		for name, handler := range group {
			all[name] = handler
		}
	}
	return all
}

func run(command string, raw json.RawMessage) (any, error) {
	handler, ok := commands()[command]
	if !ok {
		return nil, fmt.Errorf("unknown command %q", command)
	}
	return handler(raw)
}

func usage() {
	names := make([]string, 0)
	for name := range commands() {
		names = append(names, name)
	}
	sort.Strings(names)
	fmt.Fprintln(os.Stderr, "usage: mita-helper COMMAND < request.json")
	fmt.Fprintln(os.Stderr, "commands:", names)
}

func main() {
	if len(os.Args) >= 2 {
		switch os.Args[1] {
		case "serve-backend", "init-backend", "restore-postgres", "healthcheck":
			ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
			defer cancel()
			if err := backend.Command(ctx, os.Args[1:]); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			return
		}
	}
	if len(os.Args) == 3 && os.Args[1] == "background-worker" {
		ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
		defer cancel()
		if err := worker.Run(ctx, os.Args[2], os.Getenv("MITA_HTTP_DATA_DIR"), os.Stdin, os.Stdout); err != nil {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "mieru-transaction" {
		if err := mieru.ServeTransaction(os.Stdin, os.Stdout); err != nil {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "serve-mieru" {
		ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
		defer cancel()
		supervisor := mieru.Supervisor{Root: "/data", Binary: "/usr/bin/mita"}
		if err := supervisor.Run(ctx, "/var/lib/mita"); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "serve-hysteria" {
		ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
		defer cancel()
		if err := hysteria.ServeInherited(ctx); err != nil {
			fmt.Fprintln(os.Stderr, "Hysteria service failed")
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "database-worker" {
		ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
		defer cancel()
		go func() {
			_, _ = io.Copy(io.Discard, os.Stdin)
			cancel()
		}()
		worker := database.Worker{Root: os.Getenv("MITA_HTTP_DATA_DIR"), Status: os.Getenv("MITA_DB_STATUS_DIR")}
		if worker.Root == "" || worker.Status == "" {
			os.Exit(2)
		}
		worker.Run(ctx)
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "serve-admin" {
		if err := adminapi.ServeInherited(); err != nil {
			fmt.Fprintln(os.Stderr, "mita admin HTTP server:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "awgm-worker" {
		binary := os.Getenv("MITA_AWGM_BINARY")
		if binary == "" {
			binary = "/usr/local/bin/awgm-box"
		}
		if err := outbound.ServeBridge(binary, os.Stdin, os.Stdout); err != nil {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "serve-public" {
		if err := publicapi.ServeInherited(); err != nil {
			fmt.Fprintln(os.Stderr, "mita public HTTP server:", err)
			os.Exit(1)
		}
		return
	}

	if len(os.Args) != 2 {
		usage()
		os.Exit(2)
	}

	raw, err := io.ReadAll(io.LimitReader(os.Stdin, 64<<20))
	if err == nil && !json.Valid(raw) {
		err = errors.New("request is not JSON")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "mita-helper: invalid request:", err)
		os.Exit(2)
	}
	result, err := run(os.Args[1], raw)
	out := json.NewEncoder(os.Stdout)
	out.SetEscapeHTML(false)
	var invalid errs.Invalid
	var delivery errs.Delivery
	switch {
	case err == nil:
		_ = out.Encode(map[string]any{"result": result})
	case errors.As(err, &invalid):
		_ = out.Encode(map[string]string{"kind": "invalid", "error": invalid.Msg})
		os.Exit(1)
	case errors.As(err, &delivery):
		_ = out.Encode(map[string]string{"kind": "delivery", "error": delivery.Msg})
		os.Exit(1)
	default:
		fmt.Fprintln(os.Stderr, "mita-helper:", err)
		os.Exit(2)
	}
}
