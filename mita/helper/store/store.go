// Package store provides JSON persistence shared by the helper and future server.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unicode/utf8"

	"mita/helper/errs"
	"mita/helper/py"
)

func Read(path string, fallback json.RawMessage, strict bool) (json.RawMessage, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return fallback, nil
	}
	if err != nil {
		return nil, errs.Delivery{Msg: err.Error()}
	}
	if !utf8.Valid(data) || !json.Valid(data) {
		if strict {
			return nil, errs.Invalidf("%s is corrupt (invalid JSON or UTF-8); restore it from a backup", filepath.Base(path))
		}
		return fallback, nil
	}
	return json.RawMessage(data), nil
}

// Write uses an exclusive temporary file in the same directory and an atomic
// rename. The caller still owns the cross-operation transaction lock.
func Write(path string, value json.RawMessage) error {
	parsed, err := py.ParseValue(value)
	if err != nil {
		return errs.Invalidf("invalid JSON state: %v", err)
	}
	data := py.DumpIndented(parsed)
	if !json.Valid(data) {
		return errs.Invalidf("invalid JSON state")
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

type request struct {
	Path    string
	Value   json.RawMessage
	Default json.RawMessage
	Strict  bool
}

var Commands = map[string]func(json.RawMessage) (any, error){
	"storage-read": func(raw json.RawMessage) (any, error) {
		var req request
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return Read(req.Path, req.Default, req.Strict)
	},
	"storage-write": func(raw json.RawMessage) (any, error) {
		var req request
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if err := Write(req.Path, req.Value); err != nil {
			var invalid errs.Invalid
			if errors.As(err, &invalid) {
				return nil, err
			}
			return nil, errs.Delivery{Msg: fmt.Sprintf("write state: %v", err)}
		}
		return nil, nil
	},
}
