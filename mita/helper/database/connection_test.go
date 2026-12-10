package database

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestForwardedTLS(t *testing.T) {
	cfg, err := connectionConfig("postgresql://mita:secret@db.example:6432/mita?sslmode=verify-full", true)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "db.example" || cfg.Port != 6432 || cfg.TLSConfig == nil || cfg.TLSConfig.ServerName != "db.example" {
		t.Fatal("forwarding changed the TLS identity")
	}
	addresses, err := cfg.LookupFunc(context.Background(), cfg.Host)
	if err != nil || len(addresses) != 1 || addresses[0] != "127.0.0.1" {
		t.Fatal("forwarded connection resolved the remote host")
	}
	if _, err := connectionConfig("host=/var/run/postgresql", true); err == nil {
		t.Fatal("Unix socket accepted for remote forwarding")
	}
	if _, err := connectionConfig("host=a,b port=5432", true); err == nil {
		t.Fatal("multiple outbound destinations accepted")
	}
	secret := "do-not-log-this"
	if _, err := connectionConfig("postgresql://user:"+secret+"@db.example/mita?sslmode=invalid", false); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatal("connection error disclosed credentials")
	}
}

func TestPostgresBackupIntegration(t *testing.T) {
	dsn := os.Getenv("MITA_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("MITA_TEST_POSTGRES_DSN not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	root := t.TempDir()
	for name, data := range map[string]string{"users.json": "[{\"username\":\"test\"}]", "settings.json": "{}"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	conn, err := Connect(ctx, dsn, false)
	if err != nil {
		t.Fatal(safeDBError(err))
	}
	defer closeConn(conn)
	schema := fmt.Sprintf("mita_test_%d", time.Now().UnixNano())
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(safeDBError(err))
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = conn.Exec(cleanup, "DROP SCHEMA "+schema+" CASCADE")
	}()
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal("invalid test DSN")
		}
		query := u.Query()
		query.Set("search_path", schema)
		u.RawQuery = query.Encode()
		dsn = u.String()
	} else {
		dsn += " search_path=" + schema
	}
	if _, err := conn.Exec(ctx, "SET search_path TO "+schema); err != nil {
		t.Fatal(safeDBError(err))
	}
	if _, err := conn.Exec(ctx, "CREATE TABLE mita_logs(created_at timestamptz NOT NULL); INSERT INTO mita_logs VALUES(now()),(now()-interval '5 days'),(now()-interval '8 days')"); err != nil {
		t.Fatal(err)
	}
	for i, days := range []string{"", "3"} {
		if err := pruneLogs(ctx, conn, days); err != nil {
			t.Fatal(err)
		}
		var rows int
		if err := conn.QueryRow(ctx, "SELECT count(*) FROM mita_logs").Scan(&rows); err != nil || rows != 2-i {
			t.Fatal(rows, err)
		}
	}
	worker := Worker{Root: root, Status: t.TempDir()}
	if _, err := worker.save(ctx, Config{DSN: dsn}, "startup"); err != nil {
		t.Fatal(safeDBError(err))
	}
	if _, err := conn.Exec(ctx, "INSERT INTO mita_backups (reason,file_names,checksum_sha256,payload) SELECT 'test','[]'::jsonb,'',decode('00','hex') FROM generate_series(1,35)"); err != nil {
		t.Fatal(safeDBError(err))
	}
	count, err := worker.save(ctx, Config{DSN: dsn}, "scheduled")
	if err != nil || count != 30 {
		t.Fatalf("backup retention: count=%d, failed=%t", count, err != nil)
	}
	path := filepath.Join(root, "download.tar.gz")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	record, err := FetchBackup(ctx, dsn, nil, path)
	if err != nil {
		t.Fatal(safeDBError(err))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(data)
	if record.Checksum != hex.EncodeToString(digest[:]) {
		t.Fatal("backup payload checksum mismatch")
	}
}
