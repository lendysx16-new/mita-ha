package database

import (
	"os"
	"path/filepath"
	"testing"
)

func TestForwardTarget(t *testing.T) {
	cases := map[string]string{
		"postgresql://u:p%40ss@db.example:5433/mita?sslmode=require": "db.example",
		"postgres://u:p@[2001:db8::1]:6432/x":                        "2001:db8::1",
		"host=db.example port=6543 password='a b'":                   "db.example",
		"postgresql://u:p@db/x?hostaddr=10.0.0.5":                    "10.0.0.5",
	}
	for dsn, host := range cases {
		got, err := ForwardTarget(dsn)
		if err != nil || got[0] != host {
			t.Fatalf("target mismatch: %v", err)
		}
	}
	for _, dsn := range []string{"host=a,b", "host=/var/run/postgresql", "", "host=db port=99999"} {
		if _, err := ForwardTarget(dsn); err == nil {
			t.Fatal("invalid forward target accepted")
		}
	}
}

func TestLogBatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mita.log")
	data := []byte("INFO start\nWARNING slow\n\nERROR failure\nunstructured\n")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	batch, err := ReadBatch(path, 999)
	if err != nil || len(batch.Rows) != 4 || batch.Offset != int64(len(data)) || batch.Rows[1][0] != "WARN" {
		t.Fatalf("invalid batch: %+v %v", batch, err)
	}
	next, err := ReadBatch(path, batch.Offset)
	if err != nil || len(next.Rows) != 0 {
		t.Fatal("committed log rows reread")
	}
}
