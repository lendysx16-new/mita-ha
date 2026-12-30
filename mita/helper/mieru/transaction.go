package mieru

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"

	"mita/helper/store"
)

type transaction struct {
	Path     string
	Updated  json.RawMessage
	Previous json.RawMessage
}

type outcome struct {
	OK     bool   `json:"ok"`
	Output string `json:"output"`
}

type phase struct {
	Phase  string `json:"phase"`
	Output string `json:"output,omitempty"`
	Error  string `json:"error,omitempty"`
}

func PersistAndReload(req transaction, reload func() (outcome, error)) (string, error) {
	name := filepath.Base(req.Path)
	if name != "users.json" && name != "settings.json" {
		return "", errors.New("invalid Mieru transaction path")
	}
	if !json.Valid(req.Updated) || !json.Valid(req.Previous) {
		return "", errors.New("invalid Mieru transaction state")
	}
	if err := store.Write(req.Path, req.Updated); err != nil {
		return "", fmt.Errorf("unable to save %s: %w", name, err)
	}
	result, reloadErr := reload()
	if reloadErr == nil && result.OK {
		return result.Output, nil
	}
	message := result.Output
	if reloadErr != nil {
		message = reloadErr.Error()
	}
	if message == "" {
		message = "mita reload failed"
	}
	if err := store.Write(req.Path, req.Previous); err != nil {
		return "", fmt.Errorf("%s; rollback of %s also failed: %w", message, name, err)
	}
	restored, err := reload()
	if err != nil {
		return "", fmt.Errorf("%s; previous Mieru config reload also failed: %w", message, err)
	}
	if !restored.OK {
		return "", fmt.Errorf("%s; previous Mieru config reload also failed: %s", message, restored.Output)
	}
	if reloadErr != nil {
		return "", reloadErr
	}
	return "", errors.New(message)
}

func ServeTransaction(input io.Reader, output io.Writer) error {
	decoder := json.NewDecoder(input)
	encoder := json.NewEncoder(output)
	var req transaction
	if err := decoder.Decode(&req); err != nil {
		return err
	}
	value, err := PersistAndReload(req, func() (outcome, error) {
		if err := encoder.Encode(phase{Phase: "reload"}); err != nil {
			return outcome{}, err
		}
		var result outcome
		if err := decoder.Decode(&result); err != nil {
			return outcome{}, err
		}
		return result, nil
	})
	reply := phase{Phase: "done", Output: value}
	if err != nil {
		reply.Error = err.Error()
	}
	return encoder.Encode(reply)
}
