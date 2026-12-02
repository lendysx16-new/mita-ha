package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"mita/helper/errs"
)

const forwardPort = 1179

func connString(params map[string]string) string {
	keys := []string{"host", "port", "dbname", "user", "password"}
	seen := map[string]bool{}
	for _, key := range keys {
		seen[key] = true
	}
	for key := range params {
		if !seen[key] {
			keys = append(keys, key)
		}
	}
	var out strings.Builder
	for _, key := range keys {
		if value, ok := params[key]; ok {
			fmt.Fprintf(&out, "%s='%s' ", key, strings.NewReplacer("\\", "\\\\", "'", "\\'").Replace(value))
		}
	}
	return out.String()
}

func connectionConfig(dsn string, via bool) (*pgx.ConnConfig, error) {
	dsn = strings.TrimSpace(dsn)
	params, err := DSNParams(dsn)
	if err != nil {
		return nil, errs.Invalidf("invalid PostgreSQL connection string")
	}
	if strings.HasPrefix(dsn, "postgresql://") || strings.HasPrefix(dsn, "postgres://") {
		if u, err := parseURI(dsn); err == nil {
			for key, value := range u {
				if _, exists := params[key]; !exists {
					params[key] = value
				}
			}
		} else {
			return nil, errs.Invalidf("invalid PostgreSQL connection string")
		}
	}
	for key := range params {
		match := dsnField.FindStringIndex(key)
		if match == nil || match[0] != 0 || match[1] != len(key) {
			return nil, errs.Invalidf("invalid PostgreSQL connection string")
		}
	}
	for _, key := range []string{"host", "port"} {
		if params[key] == "" {
			delete(params, key)
		}
	}
	hostaddr := params["hostaddr"]
	delete(params, "hostaddr")
	for _, key := range []string{"keepalives", "keepalives_idle", "keepalives_interval", "keepalives_count", "tcp_user_timeout"} {
		delete(params, key)
	}
	params["connect_timeout"] = "8"
	if hostaddr != "" && params["host"] == "" {
		params["host"] = hostaddr
	}
	if via || hostaddr != "" {
		if _, err := ForwardTarget(dsn); err != nil {
			return nil, err
		}
		if strings.Contains(params["host"], ",") {
			return nil, errs.Invalidf("connecting through an outbound needs one TCP host in the PostgreSQL connection")
		}
	}
	cfg, err := pgx.ParseConfig(connString(params))
	if err != nil {
		return nil, errs.Invalidf("invalid PostgreSQL connection string")
	}
	cfg.ConnectTimeout = 8 * time.Second
	dialer := net.Dialer{
		Timeout: 8 * time.Second,
		KeepAliveConfig: net.KeepAliveConfig{
			Enable: true, Idle: 30 * time.Second, Interval: 10 * time.Second, Count: 3,
		},
		Control: func(network, _ string, conn syscall.RawConn) error {
			if network != "tcp" && network != "tcp4" && network != "tcp6" {
				return nil
			}
			var sockErr error
			err := conn.Control(func(fd uintptr) {
				sockErr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, 18, 60000)
			})
			if err != nil {
				return err
			}
			return sockErr
		},
	}
	cfg.DialFunc = dialer.DialContext
	if via || hostaddr != "" {
		cfg.LookupFunc = func(_ context.Context, host string) ([]string, error) {
			if via {
				return []string{"127.0.0.1"}, nil
			}
			if hostaddr == "" {
				return []string{host}, nil
			}
			return []string{hostaddr}, nil
		}
		cfg.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			if via {
				return dialer.DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(forwardPort)))
			}
			_, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(hostaddr, port))
		}
	}
	return cfg, nil
}

func Connect(ctx context.Context, dsn string, via bool) (*pgx.Conn, error) {
	cfg, err := connectionConfig(dsn, via)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	return pgx.ConnectConfig(ctx, cfg)
}

func safeDBError(err error) string {
	var invalid errs.Invalid
	if errors.As(err, &invalid) {
		return invalid.Msg
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "PostgreSQL operation timed out"
	}
	return "PostgreSQL operation failed; check connection and database permissions"
}

type BackupRecord struct {
	ID       int64  `json:"id"`
	Checksum string `json:"checksum"`
}

func FetchBackup(ctx context.Context, dsn string, id *int64, output string) (BackupRecord, error) {
	conn, err := Connect(ctx, dsn, false)
	if err != nil {
		return BackupRecord{}, errs.Delivery{Msg: safeDBError(err)}
	}
	defer conn.Close(context.Background())
	var record BackupRecord
	var payload []byte
	err = conn.QueryRow(ctx, "SELECT id, checksum_sha256, payload FROM mita_backups WHERE ($1::bigint IS NULL OR id = $1) ORDER BY created_at DESC, id DESC LIMIT 1", id).Scan(&record.ID, &record.Checksum, &payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return record, errs.Invalidf("no matching PostgreSQL backup")
	}
	if err != nil {
		return record, errs.Delivery{Msg: safeDBError(err)}
	}
	if len(payload) > 65*1024*1024 {
		return record, errs.Invalidf("backup exceeds maximum compressed size")
	}
	file, err := os.OpenFile(output, os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return record, errs.Delivery{Msg: "could not write backup archive"}
	}
	_, writeErr := file.Write(payload)
	closeErr := file.Close()
	if errors.Join(writeErr, closeErr) != nil {
		return record, errs.Delivery{Msg: "could not write backup archive"}
	}
	return record, nil
}

func init() {
	Commands["postgres-fetch-backup"] = func(raw json.RawMessage) (any, error) {
		var req struct {
			DSN    string
			ID     *int64
			Output string
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		return FetchBackup(ctx, req.DSN, req.ID, req.Output)
	}
}
