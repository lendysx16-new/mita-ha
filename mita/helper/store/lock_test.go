package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestDirectoryLease(t *testing.T) {
	path := t.TempDir()
	exclusive, err := LockDirectory(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer exclusive.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if lease, err := LockDirectory(ctx, path, false); !errors.Is(err, context.DeadlineExceeded) {
		if lease != nil {
			lease.Close()
		}
		t.Fatalf("shared reader escaped exclusive transaction: %v", err)
	}
	if err := exclusive.Close(); err != nil {
		t.Fatal(err)
	}
	first, err := LockDirectory(context.Background(), path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := LockDirectory(context.Background(), path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
}
