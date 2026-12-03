package database

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"
)

func TestDomainSampleValidation(t *testing.T) {
	now := time.Now().Truncate(time.Minute)
	row := DomainSample{Account: "dev_a", Domain: "api.example.com", Minute: now.Unix(), Down: 100}
	if !validDomainSample(row, now) {
		t.Fatal("valid row rejected")
	}
	for _, domain := range []string{"192.0.2.1", "2001:db8::1", "https://example.com", "example.com/path", "example..com", "example.COM", "localhost"} {
		bad := row
		bad.Domain = domain
		if validDomainSample(bad, now) {
			t.Fatal("invalid hostname accepted")
		}
	}
	row.Minute = now.Add(-3 * time.Minute).Unix()
	if validDomainSample(row, now) {
		t.Fatal("expired sample accepted")
	}
}

func TestDomainTrafficPostgres(t *testing.T) {
	dsn := os.Getenv("MITA_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("MITA_TEST_POSTGRES_DSN not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	conn, err := Connect(ctx, dsn, false)
	if err != nil {
		t.Fatal(safeDBError(err))
	}
	defer closeConn(conn)
	schema := fmt.Sprintf("mita_domain_test_%d", time.Now().UnixNano())
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(safeDBError(err))
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = conn.Exec(cleanup, "DROP SCHEMA "+schema+" CASCADE")
	}()
	if _, err := conn.Exec(ctx, "SET search_path TO "+schema); err != nil {
		t.Fatal(safeDBError(err))
	}
	now := time.Now().Truncate(time.Minute)
	samples := []DomainSample{
		{Account: "alice", Domain: "example.com", Minute: now.Unix(), Down: 10, Up: 20},
		{Account: "alice", Domain: "example.com", Minute: now.Unix(), Down: 30, Up: 40},
		{Account: "dev_a", Domain: "example.com", Minute: now.Unix(), Down: 50, Up: 60},
		{Account: "bob", Domain: "example.com", Minute: now.Unix(), Down: 999, Up: 999},
		{Account: "alice", Domain: "expired.example", Minute: now.Add(-49 * time.Hour).Unix(), Down: 100},
	}
	if err := initializeDomains(ctx, conn); err != nil {
		t.Fatal(safeDBError(err))
	}
	if err := writeDomainRows(ctx, conn, samples); err != nil {
		t.Fatal(safeDBError(err))
	}
	if _, err := conn.Exec(ctx, "INSERT INTO mita_domain_traffic VALUES (NOW() - INTERVAL '47 hours 30 minutes', 'bob', 'old.example', 500, 0)"); err != nil {
		t.Fatal(safeDBError(err))
	}
	totals, err := readDomainTotals(ctx, conn, []string{"alice", "dev_a"})
	if err != nil || !reflect.DeepEqual(totals, []DomainTotal{{Domain: "example.com", Down: 90, Up: 120}}) {
		t.Fatalf("aggregation, account isolation or read retention failed: %v", err)
	}
	if err := purgeDomains(ctx, conn); err != nil {
		t.Fatal(safeDBError(err))
	}
	var count int
	if err := conn.QueryRow(ctx, "SELECT COUNT(*) FROM mita_domain_traffic WHERE bucket <= NOW() - INTERVAL '47 hours'").Scan(&count); err != nil || count != 0 {
		t.Fatal("expired data was not deleted")
	}
}
