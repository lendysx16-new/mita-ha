package mieru

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readTransactionState(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]string
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	return value["state"]
}

func TestPersistAndReloadRollback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	req := transaction{Path: path, Updated: json.RawMessage("{\"state\":\"new\"}"), Previous: json.RawMessage("{\"state\":\"old\"}")}
	calls := 0
	_, err := PersistAndReload(req, func() (outcome, error) {
		calls++
		if calls == 1 {
			if readTransactionState(t, path) != "new" {
				t.Fatal("new state not written before reload")
			}
			return outcome{Output: "reload rejected"}, nil
		}
		if readTransactionState(t, path) != "old" {
			t.Fatal("old state not restored before rollback reload")
		}
		return outcome{OK: true}, nil
	})
	if calls != 2 || err == nil || !strings.Contains(err.Error(), "reload rejected") || readTransactionState(t, path) != "old" {
		t.Fatalf("rollback failed: %v, calls=%d", err, calls)
	}
}

func TestPersistAndReloadSuccess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	req := transaction{Path: path, Updated: json.RawMessage("{\"state\":\"new\"}"), Previous: json.RawMessage("{\"state\":\"old\"}")}
	output, err := PersistAndReload(req, func() (outcome, error) {
		return outcome{OK: true, Output: "reloaded"}, nil
	})
	if err != nil || output != "reloaded" || readTransactionState(t, path) != "new" {
		t.Fatalf("commit failed: %v", err)
	}
	if _, err := PersistAndReload(req, func() (outcome, error) {
		return outcome{}, errors.New("unavailable")
	}); err == nil || !strings.Contains(err.Error(), "previous Mieru config reload also failed") {
		t.Fatal("rollback failure was not reported")
	}
}

func TestTransactionDisconnected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	req := transaction{Path: path, Updated: json.RawMessage("{\"state\":\"new\"}"), Previous: json.RawMessage("{\"state\":\"old\"}")}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := ServeTransaction(bytes.NewReader(raw), &output); err != nil {
		t.Fatal(err)
	}
	if readTransactionState(t, path) != "old" || !strings.Contains(output.String(), "\"phase\":\"done\"") {
		t.Fatal("disconnect did not restore persisted state")
	}
}
