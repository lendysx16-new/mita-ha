package backend

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"mita/helper/backup"
	"mita/helper/database"
	"mita/helper/store"
)

const restoreMarker = ".restore-in-progress"
const restoreStage = ".restore-staging"

var restoreFiles = map[string]bool{
	"users.json": true, "settings.json": true, "mita-server.json": true, "options.json": true,
	"hysteria2-traffic.json": true, "mita-state": true, restoreStage: true, restoreMarker: true,
}

func cleanupRestore(root string) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !restoreFiles[entry.Name()] {
			return errors.New("interrupted restore contains unrelated files; use a new data volume")
		}
	}
	for _, entry := range entries {
		if entry.Name() != restoreMarker {
			if err := os.RemoveAll(filepath.Join(root, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

func restore(ctx context.Context, root, identifier string) error {
	dsn := strings.TrimSpace(os.Getenv("MITA_POSTGRES_DSN"))
	if dsn == "" {
		return errors.New("set MITA_POSTGRES_DSN to the database containing the backup")
	}
	var id *int64
	if identifier != "latest" {
		value, err := strconv.ParseInt(identifier, 10, 64)
		if err != nil || value < 1 {
			return errors.New("invalid backup ID")
		}
		id = &value
	}
	job, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	file, err := os.CreateTemp("", "mita-restore-*.tar.gz")
	if err != nil {
		return err
	}
	defer file.Close()
	defer os.Remove(file.Name())
	record, err := database.FetchBackup(job, dsn, id, file.Name())
	if err != nil {
		return err
	}
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return err
	}
	if hex.EncodeToString(digest.Sum(nil)) != record.Checksum {
		return errors.New("backup checksum mismatch")
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	lease, err := store.LockDirectory(job, root, true)
	if err != nil {
		return err
	}
	defer lease.Close()
	marker := filepath.Join(root, restoreMarker)
	if _, err := os.Lstat(marker); err == nil {
		if err := cleanupRestore(root); err != nil {
			return err
		}
	} else if errors.Is(err, os.ErrNotExist) {
		entries, err := os.ReadDir(root)
		if err != nil {
			return err
		}
		if len(entries) != 0 {
			return errors.New("restore requires an empty data directory")
		}
		handle, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		if err := handle.Close(); err != nil {
			return err
		}
		if err := lease.Sync(); err != nil {
			return err
		}
	} else {
		return err
	}
	if err := backup.Install(root, file, &dsn, 64*1024*1024); err != nil {
		if cleanupErr := cleanupRestore(root); cleanupErr != nil {
			return errors.Join(err, cleanupErr)
		}
		_ = os.Remove(marker)
		_ = lease.Sync()
		return err
	}
	if err := os.Remove(filepath.Join(root, restoreStage)); err != nil {
		return err
	}
	if err := lease.Sync(); err != nil {
		return err
	}
	if err := os.Remove(marker); err != nil {
		return err
	}
	if err := lease.Sync(); err != nil {
		return err
	}
	fmt.Printf("Restored PostgreSQL backup %d\n", record.ID)
	return nil
}
