package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestArchiveRoundTrip(t *testing.T) {
	root := t.TempDir()
	for name, data := range map[string]string{"users.json": "[{\"username\":\"first\"}]", "settings.json": "{\"postgres_dsn\":\"old\",\"contact_email\":\"support@example.com\"}", "mita.log": "private log"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var output bytes.Buffer
	snapshot, err := Build(root, &output, maxBytes)
	if err != nil || len(snapshot.Names) != 2 {
		t.Fatalf("snapshot: %+v %v", snapshot, err)
	}
	digest := sha256.Sum256(output.Bytes())
	if snapshot.Digest != hex.EncodeToString(digest[:]) {
		t.Fatal("checksum mismatch")
	}
	destination := t.TempDir()
	dsn := "postgresql://new-host/mita"
	if err := Install(destination, bytes.NewReader(output.Bytes()), &dsn, maxBytes); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(destination, "settings.json"))
	var settings map[string]string
	if err != nil || json.Unmarshal(data, &settings) != nil || settings["postgres_dsn"] != dsn || settings["contact_email"] != "support@example.com" {
		t.Fatal("settings not preserved")
	}
	if _, err := os.Stat(filepath.Join(destination, "mita.log")); !os.IsNotExist(err) {
		t.Fatal("log was included")
	}
	if _, err := Build(root, &bytes.Buffer{}, 1); err == nil || !strings.Contains(err.Error(), "maximum uncompressed size") {
		t.Fatal("oversized snapshot accepted")
	}
}

func TestUnsafeRestorePath(t *testing.T) {
	var output bytes.Buffer
	gz := gzip.NewWriter(&output)
	archive := tar.NewWriter(gz)
	if err := archive.WriteHeader(&tar.Header{Name: "mita-state/../../escape", Mode: 0600, Typeflag: tar.TypeReg, Size: 1}); err != nil {
		t.Fatal(err)
	}
	_, _ = archive.Write([]byte("x"))
	_ = archive.Close()
	_ = gz.Close()
	root := t.TempDir()
	if err := Install(root, bytes.NewReader(output.Bytes()), nil, maxBytes); err == nil {
		t.Fatal("unsafe archive accepted")
	}
	if _, err := os.Stat(filepath.Join(root, "escape")); !os.IsNotExist(err) {
		t.Fatal("unsafe path created")
	}
}
