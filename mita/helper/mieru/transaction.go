package mieru

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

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
	result, err := reload()
	if err == nil && result.OK {
		return result.Output, nil
	}
	message := result.Output
	if err != nil {
		message = err.Error()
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

func Reload(ctx context.Context, binary string) (outcome, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "reload")
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return outcome{Output: "mita reload timed out"}, nil
	}
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return outcome{}, err
		}
	}
	return outcome{OK: err == nil, Output: strings.TrimSpace(string(output))}, nil
}

func init() {
	Commands["mieru-reload"] = func(raw json.RawMessage) (any, error) {
		var req struct{}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return Reload(context.Background(), "/usr/bin/mita")
	}
}
