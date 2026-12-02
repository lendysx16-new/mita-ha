package backup

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"mita/helper/errs"
	"mita/helper/py"
)

const maxBytes int64 = 64 * 1024 * 1024

var snapshotFiles = []string{"users.json", "settings.json", "mita-server.json", "hysteria2-traffic.json"}
var jsonTypes = map[string]byte{"users.json": '[', "settings.json": '{', "mita-server.json": '{', "options.json": '{', "hysteria2-traffic.json": '{'}

type Snapshot struct {
	Names  []string `json:"names"`
	Digest string   `json:"digest"`
}

func collect(root string) ([]string, error) {
	names := []string{}
	for i, name := range snapshotFiles {
		info, err := os.Lstat(filepath.Join(root, name))
		if errors.Is(err, os.ErrNotExist) {
			if i < 2 {
				return nil, errs.Invalidf("backup required file missing: %s", name)
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, errs.Invalidf("unsafe backup path: %s", name)
		}
		names = append(names, name)
	}
	metrics := filepath.Join(root, "mita-state")
	info, err := os.Lstat(metrics)
	if errors.Is(err, os.ErrNotExist) {
		return names, nil
	}
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, errs.Invalidf("backup cannot include symlinked metrics")
	}
	if !info.IsDir() {
		return names, nil
	}
	paths := []string{}
	err = filepath.WalkDir(metrics, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return errs.Invalidf("backup cannot include symlinks")
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return errs.Invalidf("backup contains unsupported file")
		}
		name, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		paths = append(paths, filepath.ToSlash(name))
		return nil
	})
	sort.Strings(paths)
	return append(names, paths...), err
}

func Build(root string, output io.Writer, limit int64) (Snapshot, error) {
	if limit < 0 || limit > maxBytes {
		return Snapshot{}, errs.Invalidf("invalid backup size limit")
	}
	names, err := collect(root)
	if err != nil {
		return Snapshot{}, err
	}
	digest := sha256.New()
	gz := gzip.NewWriter(io.MultiWriter(output, digest))
	archive := tar.NewWriter(gz)
	defer gz.Close()
	defer archive.Close()
	remaining := limit
	for _, name := range names {
		path := filepath.Join(root, filepath.FromSlash(name))
		info, err := os.Lstat(path)
		if err != nil {
			return Snapshot{}, err
		}
		if !info.Mode().IsRegular() {
			return Snapshot{}, errs.Invalidf("backup contains unsupported file")
		}
		if info.Size() > remaining {
			return Snapshot{}, errs.Invalidf("backup exceeds maximum uncompressed size")
		}
		file, err := os.Open(path)
		if err != nil {
			return Snapshot{}, err
		}
		data, err := io.ReadAll(io.LimitReader(file, remaining+1))
		file.Close()
		if err != nil {
			return Snapshot{}, err
		}
		if int64(len(data)) > remaining {
			return Snapshot{}, errs.Invalidf("backup exceeds maximum uncompressed size")
		}
		remaining -= int64(len(data))
		if err := archive.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			return Snapshot{}, err
		}
		if _, err := archive.Write(data); err != nil {
			return Snapshot{}, err
		}
	}
	if err := archive.Close(); err != nil {
		return Snapshot{}, err
	}
	if err := gz.Close(); err != nil {
		return Snapshot{}, err
	}
	return Snapshot{Names: names, Digest: hex.EncodeToString(digest.Sum(nil))}, nil
}

func safeName(name string) bool {
	parts := strings.Split(name, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	if _, exists := jsonTypes[name]; exists {
		return true
	}
	return len(parts) > 1 && parts[0] == "mita-state"
}

func Install(root string, input io.Reader, dsn *string, limit int64) error {
	if limit < 0 || limit > maxBytes {
		return errs.Invalidf("invalid backup size limit")
	}
	stage := filepath.Join(root, ".restore-staging")
	if err := os.Mkdir(stage, 0700); err != nil {
		return err
	}
	gz, err := gzip.NewReader(input)
	if err != nil {
		return errs.Invalidf("backup archive is invalid")
	}
	defer gz.Close()
	archive := tar.NewReader(gz)
	seen := map[string]bool{}
	remaining := limit
	for {
		member, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return errs.Invalidf("backup archive is invalid")
		}
		name := member.Name
		if seen[name] || member.Typeflag != tar.TypeReg || !safeName(name) {
			return errs.Invalidf("backup contains an unsupported or duplicate path")
		}
		seen[name] = true
		if member.Size < 0 || member.Size > remaining {
			return errs.Invalidf("backup exceeds maximum uncompressed size")
		}
		remaining -= member.Size
		data, err := io.ReadAll(io.LimitReader(archive, member.Size+1))
		if err != nil || int64(len(data)) != member.Size {
			return errs.Invalidf("backup archive is invalid")
		}
		if kind, exists := jsonTypes[name]; exists {
			if !json.Valid(data) || py.Kind(data) != kind {
				return errs.Invalidf("backup contains invalid JSON state")
			}
			if name == "settings.json" && dsn != nil {
				value, err := py.ParseObject(data)
				if err != nil {
					return errs.Invalidf("backup contains invalid JSON state")
				}
				value.SetValue("postgres_dsn", *dsn)
				raw, err := value.MarshalJSON()
				if err != nil {
					return err
				}
				parsed, err := py.ParseValue(raw)
				if err != nil {
					return err
				}
				data = py.DumpIndented(parsed)
			}
		}
		path := filepath.Join(stage, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		_, writeErr := file.Write(data)
		syncErr := file.Sync()
		closeErr := file.Close()
		if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
			return err
		}
	}
	if !seen["users.json"] || !seen["settings.json"] {
		return errs.Invalidf("backup is missing required state")
	}
	files, err := os.ReadDir(stage)
	if err != nil {
		return err
	}
	for _, entry := range files {
		if err := os.Rename(filepath.Join(stage, entry.Name()), filepath.Join(root, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

var Commands = map[string]func(json.RawMessage) (any, error){
	"backup-build": func(raw json.RawMessage) (any, error) {
		var req struct {
			Root   string
			Output string
			Limit  int64
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		file, err := os.OpenFile(req.Output, os.O_WRONLY|os.O_TRUNC, 0600)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		return Build(req.Root, file, req.Limit)
	},
	"backup-install": func(raw json.RawMessage) (any, error) {
		var req struct {
			Root  string
			Input string
			DSN   *string
			Limit int64
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		file, err := os.Open(req.Input)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		return nil, Install(req.Root, file, req.DSN, req.Limit)
	},
}
