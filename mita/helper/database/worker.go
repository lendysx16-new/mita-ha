package database

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"mita/helper/backup"
	"mita/helper/py"
	"mita/helper/store"
)

type Config struct {
	DSN      string `json:"postgres_dsn"`
	Outbound string `json:"postgres_outbound"`
}

type Worker struct {
	Root   string
	Status string
}

type BackupStatus struct {
	Enabled     bool    `json:"enabled"`
	Connected   bool    `json:"connected"`
	LastError   string  `json:"last_error"`
	LastBackup  *string `json:"last_backup"`
	LastReason  *string `json:"last_reason"`
	BackupCount int     `json:"backup_count"`
}

type LogStatus struct {
	Enabled     bool    `json:"enabled"`
	Connected   bool    `json:"connected"`
	LastError   string  `json:"last_error"`
	LastWrite   *string `json:"last_write"`
	RowsWritten int64   `json:"rows_written"`
}

func (w Worker) config(ctx context.Context) (Config, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	lease, err := store.LockDirectory(ctx, w.Root, false)
	if err != nil {
		return Config{}, err
	}
	defer lease.Close()
	raw, err := store.Read(filepath.Join(w.Root, "settings.json"), json.RawMessage("{}"), true)
	if err != nil {
		return Config{}, err
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return Config{}, err
	}
	cfg.DSN = strings.TrimSpace(cfg.DSN)
	return cfg, nil
}

func (w Worker) publish(name string, value any) {
	raw, err := json.Marshal(value)
	if err == nil {
		_ = store.Write(filepath.Join(w.Status, name+".json"), raw)
	}
}

func utcNow() *string {
	stamp := py.ISOTime(time.Now())
	return &stamp
}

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

func closeConn(conn *pgx.Conn) {
	if conn != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = conn.Close(ctx)
	}
}

func (w Worker) snapshot(ctx context.Context) ([]byte, backup.Snapshot, error) {
	lease, err := store.LockDirectory(ctx, w.Root, false)
	if err != nil {
		return nil, backup.Snapshot{}, err
	}
	defer lease.Close()
	file, err := os.CreateTemp("", "mita-snapshot-*.tar.gz")
	if err != nil {
		return nil, backup.Snapshot{}, err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	snapshot, err := backup.Build(w.Root, file, 64*1024*1024)
	if err != nil {
		return nil, snapshot, err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, snapshot, err
	}
	data, err := io.ReadAll(io.LimitReader(file, 65*1024*1024+1))
	if len(data) > 65*1024*1024 {
		return nil, snapshot, errors.New("backup exceeds compressed limit")
	}
	return data, snapshot, err
}

func (w Worker) save(ctx context.Context, cfg Config, reason string) (int, error) {
	conn, err := Connect(ctx, cfg.DSN, cfg.Outbound != "")
	if err != nil {
		return 0, err
	}
	defer closeConn(conn)
	payload, snapshot, err := w.snapshot(ctx)
	if err != nil {
		return 0, err
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() {
		rollback, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	_, err = tx.Exec(ctx, "CREATE TABLE IF NOT EXISTS mita_backups (id BIGSERIAL PRIMARY KEY, created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(), reason TEXT NOT NULL, file_names JSONB NOT NULL, checksum_sha256 TEXT NOT NULL, payload BYTEA NOT NULL)")
	if err != nil {
		return 0, err
	}
	names, err := json.Marshal(snapshot.Names)
	if err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, "INSERT INTO mita_backups (reason,file_names,checksum_sha256,payload) VALUES ($1,$2::jsonb,$3,$4)", reason, string(names), snapshot.Digest, payload); err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, "DELETE FROM mita_backups WHERE id NOT IN (SELECT id FROM mita_backups ORDER BY created_at DESC,id DESC LIMIT 30)"); err != nil {
		return 0, err
	}
	var count int
	if err = tx.QueryRow(ctx, "SELECT COUNT(*) FROM mita_backups").Scan(&count); err != nil {
		return 0, err
	}
	if err = tx.Commit(ctx); err != nil {
		return 0, err
	}
	return count, nil
}

func (w Worker) backups(ctx context.Context) {
	status := BackupStatus{}
	w.publish("backup", status)
	var active Config
	var next time.Time
	reason := "startup"
	for ctx.Err() == nil {
		cfg, err := w.config(ctx)
		if err != nil {
			status.Connected, status.LastError = false, "could not read database settings"
			w.publish("backup", status)
			wait(ctx, 5*time.Second)
			continue
		}
		status.Enabled = cfg.DSN != ""
		if !status.Enabled {
			active, next, reason = Config{}, time.Time{}, "startup"
			status.Connected, status.LastError = false, ""
			w.publish("backup", status)
			wait(ctx, 30*time.Second)
			continue
		}
		if cfg != active {
			active, next, reason = cfg, time.Time{}, "startup"
			status.Connected, status.LastError = false, ""
			w.publish("backup", status)
		}
		if delay := time.Until(next); delay > 0 {
			wait(ctx, min(delay, time.Minute))
			continue
		}
		job, cancel := context.WithTimeout(ctx, 120*time.Second)
		count, err := w.save(job, cfg, reason)
		cancel()
		if err == nil {
			status.Connected, status.LastError, status.BackupCount = true, "", count
			status.LastBackup = utcNow()
			value := reason
			status.LastReason = &value
			next, reason = time.Now().Add(24*time.Hour), "scheduled"
		} else {
			status.Connected, status.LastError = false, safeDBError(err)
			delay := 5 * time.Minute
			if cfg.Outbound != "" && errors.Is(err, syscall.ECONNREFUSED) {
				delay = 5 * time.Second
			}
			next = time.Now().Add(delay)
		}
		w.publish("backup", status)
		wait(ctx, time.Second)
	}
}

func (w Worker) offset() int64 {
	raw, err := store.Read(filepath.Join(w.Root, "log-forwarder-state.json"), json.RawMessage("{}"), false)
	if err != nil {
		return 0
	}
	var state struct{ Offset int64 }
	if json.Unmarshal(raw, &state) != nil {
		return 0
	}
	return max(0, state.Offset)
}

func (w Worker) commitOffset(offset int64) error {
	raw, err := json.Marshal(map[string]int64{"offset": offset})
	if err != nil {
		return err
	}
	return store.Write(filepath.Join(w.Root, "log-forwarder-state.json"), raw)
}

func pruneLogs(ctx context.Context, conn *pgx.Conn, retention string) error {
	days := 7
	if retention != "" {
		n, err := strconv.Atoi(retention)
		if err != nil || n < 1 || n > 36500 {
			return errors.New("invalid log retention")
		}
		days = n
	}
	if _, err := conn.Exec(ctx, "CREATE INDEX IF NOT EXISTS mita_logs_created_at_idx ON mita_logs (created_at)"); err != nil {
		return err
	}
	_, err := conn.Exec(ctx, "DELETE FROM mita_logs WHERE created_at < NOW() - make_interval(days => $1)", days)
	return err
}
func (w Worker) logForwarder(ctx context.Context) {
	status := LogStatus{}
	w.publish("logs", status)
	var active Config
	var conn *pgx.Conn
	defer func() { closeConn(conn) }()
	var nextCleanup time.Time
	offset := w.offset()
	for ctx.Err() == nil {
		cfg, err := w.config(ctx)
		if err != nil {
			status.Connected, status.LastError = false, "could not read database settings"
			w.publish("logs", status)
			wait(ctx, 5*time.Second)
			continue
		}
		status.Enabled = cfg.DSN != ""
		if cfg != active {
			closeConn(conn)
			conn, active = nil, cfg
			nextCleanup = time.Time{}
		}
		if !status.Enabled {
			status.Connected, status.LastError = false, ""
			w.publish("logs", status)
			wait(ctx, 2*time.Second)
			continue
		}
		job, cancel := context.WithTimeout(ctx, 60*time.Second)
		var count int
		if conn == nil || conn.IsClosed() {
			conn, err = Connect(job, cfg.DSN, cfg.Outbound != "")
			if err == nil {
				_, err = conn.Exec(job, "CREATE TABLE IF NOT EXISTS mita_logs (id BIGSERIAL PRIMARY KEY, created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(), level TEXT, message TEXT NOT NULL)")
			}
		}
		if err == nil && !time.Now().Before(nextCleanup) {
			nextCleanup = time.Now().Add(time.Hour)
			err = pruneLogs(job, conn, os.Getenv("MITA_LOG_RETENTION_DAYS"))
		}
		if err == nil {
			var batch Batch
			batch, err = ReadBatch(filepath.Join(w.Root, "mita.log"), offset)
			if err == nil && len(batch.Rows) == 0 && batch.Offset != offset {
				offset = batch.Offset
				err = w.commitOffset(offset)
			} else if err == nil && len(batch.Rows) > 0 {
				_, err = conn.CopyFrom(job, pgx.Identifier{"mita_logs"}, []string{"level", "message"}, pgx.CopyFromRows(batch.Rows))
				if err == nil {
					offset, count = batch.Offset, len(batch.Rows)
					err = w.commitOffset(offset)
				}
			}
		}
		cancel()
		if err != nil {
			status.Connected, status.LastError = false, safeDBError(err)
			closeConn(conn)
			conn = nil
			w.publish("logs", status)
			wait(ctx, 5*time.Second)
			continue
		}
		status.Connected, status.LastError = true, ""
		if count > 0 {
			status.RowsWritten += int64(count)
			status.LastWrite = utcNow()
		}
		w.publish("logs", status)
		wait(ctx, time.Second)
	}
}

func (w Worker) Run(ctx context.Context) {
	var group sync.WaitGroup
	group.Add(2)
	go func() {
		defer group.Done()
		w.backups(ctx)
	}()
	go func() {
		defer group.Done()
		w.logForwarder(ctx)
	}()
	group.Wait()
}
