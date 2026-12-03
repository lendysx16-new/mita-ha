package database

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

const domainSchema = "CREATE TABLE IF NOT EXISTS mita_domain_traffic (bucket TIMESTAMPTZ NOT NULL, account TEXT NOT NULL, domain TEXT NOT NULL, download BIGINT NOT NULL CHECK(download >= 0), upload BIGINT NOT NULL CHECK(upload >= 0), PRIMARY KEY(bucket, account, domain))"
const domainIndex = "CREATE INDEX IF NOT EXISTS mita_domain_traffic_account_bucket ON mita_domain_traffic (account, bucket)"
const domainPurge = "DELETE FROM mita_domain_traffic WHERE bucket <= NOW() - INTERVAL '46 hours 59 minutes'"

type DomainSample struct {
	Account string `json:"account"`
	Domain  string `json:"domain"`
	Minute  int64  `json:"minute"`
	Down    int64  `json:"down"`
	Up      int64  `json:"up"`
}

type DomainTotal struct {
	Domain string `json:"domain"`
	Down   int64  `json:"down"`
	Up     int64  `json:"up"`
}

func DomainsEnabled() bool {
	return os.Getenv("MITA_DOMAIN_STATS") == "true"
}

func validDomainSample(row DomainSample, now time.Time) bool {
	if row.Account == "" || len(row.Account) > 256 || row.Domain == "" || len(row.Domain) > 253 ||
		row.Minute%60 != 0 || row.Minute < now.Unix()-120 || row.Minute > now.Unix() ||
		row.Down < 0 || row.Up < 0 || row.Down > 1<<50 || row.Up > 1<<50 || (row.Down == 0 && row.Up == 0) {
		return false
	}
	if net.ParseIP(row.Domain) != nil || !strings.Contains(row.Domain, ".") {
		return false
	}
	for _, label := range strings.Split(row.Domain, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

func (w Worker) domainListener(ctx context.Context, queue chan<- []DomainSample) {
	if err := os.MkdirAll("/run/mita-domain-stats", 0700); err != nil {
		return
	}
	path := "/run/mita-domain-stats/collector.sock"
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return
		}
		conn, err := net.DialTimeout("unix", path, 100*time.Millisecond)
		if err == nil {
			conn.Close()
			return
		}
		if os.Remove(path) != nil {
			return
		}
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return
	}
	defer listener.Close()
	if os.Chmod(path, 0600) != nil {
		return
	}
	for ctx.Err() == nil {
		_ = listener.SetDeadline(time.Now().Add(time.Second))
		conn, err := listener.AcceptUnix()
		if err != nil {
			continue
		}
		_ = conn.SetReadDeadline(time.Now().Add(time.Second))
		raw, err := io.ReadAll(io.LimitReader(conn, 4*1024*1024+1))
		conn.Close()
		if err != nil || len(raw) > 4*1024*1024 {
			continue
		}
		var rows []DomainSample
		if json.Unmarshal(raw, &rows) != nil || len(rows) > 4096 {
			continue
		}
		now := time.Now()
		valid := rows[:0]
		for _, row := range rows {
			if validDomainSample(row, now) {
				valid = append(valid, row)
			}
		}
		if len(valid) != 0 {
			select {
			case queue <- valid:
			default:
			}
		}
	}
}

func initializeDomains(ctx context.Context, conn *pgx.Conn) error {
	if _, err := conn.Exec(ctx, domainSchema); err != nil {
		return err
	}
	_, err := conn.Exec(ctx, domainIndex)
	return err
}

func purgeDomains(ctx context.Context, conn *pgx.Conn) error {
	_, err := conn.Exec(ctx, domainPurge)
	return err
}

func writeDomainRows(ctx context.Context, conn *pgx.Conn, rows []DomainSample) error {
	if len(rows) == 0 {
		return nil
	}
	raw, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	_, err = conn.Exec(ctx, "INSERT INTO mita_domain_traffic (bucket, account, domain, download, upload) SELECT to_timestamp(minute), account, domain, SUM(down)::bigint, SUM(up)::bigint FROM jsonb_to_recordset($1::jsonb) AS x(minute bigint, account text, domain text, down bigint, up bigint) WHERE to_timestamp(minute) > NOW() - INTERVAL '47 hours' GROUP BY minute, account, domain ON CONFLICT(bucket, account, domain) DO UPDATE SET download = mita_domain_traffic.download + EXCLUDED.download, upload = mita_domain_traffic.upload + EXCLUDED.upload", string(raw))
	return err
}

func (w Worker) RunDomains(ctx context.Context) {
	queue := make(chan []DomainSample, 32)
	var group sync.WaitGroup
	if DomainsEnabled() {
		group.Add(1)
		go func() {
			defer group.Done()
			w.domainListener(ctx, queue)
		}()
	}
	defer group.Wait()
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	var active Config
	var conn *pgx.Conn
	var lastCleanup time.Time
	defer func() { closeConn(conn) }()
	flush := func() {
		rows := []DomainSample{}
		for len(rows) < 32768 {
			select {
			case batch := <-queue:
				rows = append(rows, batch...)
			default:
				goto drained
			}
		}
	drained:
		job, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		cfg, err := w.config(job)
		if err != nil {
			return
		}
		if cfg != active {
			closeConn(conn)
			conn, active, lastCleanup = nil, cfg, time.Time{}
		}
		if cfg.DSN == "" {
			return
		}
		cleanup := lastCleanup.IsZero() || time.Since(lastCleanup) >= time.Hour
		if len(rows) == 0 && !cleanup {
			return
		}
		if conn == nil || conn.IsClosed() {
			conn, err = Connect(job, cfg.DSN, cfg.Outbound != "")
			if err == nil {
				err = initializeDomains(job, conn)
			}
		}
		if err == nil && cleanup {
			err = purgeDomains(job, conn)
			if err == nil {
				lastCleanup = time.Now().Truncate(time.Minute)
			}
		}
		if err == nil && DomainsEnabled() {
			err = writeDomainRows(job, conn, rows)
		}
		if err != nil {
			closeConn(conn)
			conn = nil
		}
	}
	flush()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			flush()
		}
	}
}

func (w Worker) DomainTotals(ctx context.Context, accounts []string) ([]DomainTotal, bool, error) {
	result := []DomainTotal{}
	cfg, err := w.config(ctx)
	if err != nil {
		return result, false, errors.New("domain statistics unavailable")
	}
	if !DomainsEnabled() || cfg.DSN == "" {
		return result, false, nil
	}
	conn, err := Connect(ctx, cfg.DSN, cfg.Outbound != "")
	if err != nil {
		return result, true, errors.New("domain statistics database unavailable")
	}
	defer closeConn(conn)
	result, err = readDomainTotals(ctx, conn, accounts)
	if err != nil {
		return []DomainTotal{}, true, errors.New("domain statistics unavailable")
	}
	return result, true, nil
}

func readDomainTotals(ctx context.Context, conn *pgx.Conn, accounts []string) ([]DomainTotal, error) {
	result := []DomainTotal{}
	rows, err := conn.Query(ctx, "SELECT domain, SUM(download)::bigint, SUM(upload)::bigint FROM mita_domain_traffic WHERE account = ANY($1::text[]) AND bucket > NOW() - INTERVAL '48 hours' GROUP BY domain ORDER BY SUM(download)+SUM(upload) DESC, domain LIMIT 200", accounts)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var total DomainTotal
		if err := rows.Scan(&total.Domain, &total.Down, &total.Up); err != nil {
			return nil, err
		}
		result = append(result, total)
	}
	return result, rows.Err()
}
