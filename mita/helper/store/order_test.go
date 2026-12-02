package store

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteKeepsExistingKeyOrder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.json")
	if err := os.WriteFile(path, []byte(`[{"username": "a", "token": "t", "devices": [{"id": "d1", "hwid": "h", "mita_username": "m"}]}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	updated := `[{"devices": [{"hwid": "h", "id": "d1", "mita_username": "m"}, {"first_seen": "x", "hwid": "h2", "id": "d2", "mita_username": "m2"}], "token": "t2", "username": "a"}, {"token": "u", "username": "b"}]`
	if err := Write(path, []byte(updated)); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	want := `[
  {
    "username": "a",
    "token": "t2",
    "devices": [
      {
        "id": "d1",
        "hwid": "h",
        "mita_username": "m"
      },
      {
        "id": "d2",
        "hwid": "h2",
        "mita_username": "m2",
        "first_seen": "x"
      }
    ]
  },
  {
    "username": "b",
    "token": "u"
  }
]
`
	if string(got) != want {
		t.Fatalf("got\n%s", got)
	}
}
