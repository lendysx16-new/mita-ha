package store

import (
	"context"
	"errors"
	"os"
	"syscall"
	"time"
)

// LockDirectory coordinates native Go operations with the Python transaction
// adapter using the same Linux flock on the directory inode (no lock file).
// Callers must not take it again while already holding the exclusive lease.
func LockDirectory(ctx context.Context, path string, exclusive bool) (*os.File, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	mode := syscall.LOCK_SH
	if exclusive {
		mode = syscall.LOCK_EX
	}
	for {
		err = syscall.Flock(int(file.Fd()), mode|syscall.LOCK_NB)
		if err == nil {
			return file, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.EINTR) {
			file.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			file.Close()
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}
