package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestReadWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	fallback := json.RawMessage("{}")
	got, err := Read(path, fallback, true)
	if err != nil || string(got) != "{}" {
		t.Fatalf("missing file: %s %v", got, err)
	}
	if err := Write(path, json.RawMessage(`{"z":1,"a":"Привет","nested":[true,null]}`)); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	want := "{\n  \"z\": 1,\n  \"a\": \"Привет\",\n  \"nested\": [\n    true,\n    null\n  ]\n}\n"
	if err != nil || string(data) != want {
		t.Fatalf("incompatible state format: %s %v", data, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("state permissions: %v %v", info, err)
	}
	if err := Write(path, json.RawMessage("{")); err == nil {
		t.Fatal("invalid JSON accepted")
	}
	after, _ := os.ReadFile(path)
	if string(after) != want {
		t.Fatal("invalid write damaged previous state")
	}
	if err := os.WriteFile(path, []byte{0xff}, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(path, fallback, true); err == nil {
		t.Fatal("strict read accepted corrupt state")
	}
	got, err = Read(path, fallback, false)
	if err != nil || string(got) != "{}" {
		t.Fatalf("non-strict read: %s %v", got, err)
	}
}
