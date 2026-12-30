package mieru

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"

	"mita/helper/py"
	"mita/helper/store"
)

func RecordApplied(root string) error {
	raw, err := store.Read(filepath.Join(root, "mita-server.json"), nil, true)
	if err != nil {
		return err
	}
	config := decodeObject(raw)
	if config == nil {
		return errors.New("invalid Mieru configuration")
	}
	egress := config["egress"]
	active := py.Truthy(egress)
	if !active {
		egress = json.RawMessage("{}")
	}
	value, err := py.ParseValue(egress)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(py.DumpsSorted(value))
	return store.Write(filepath.Join(root, "mita-applied-outbounds.json"), rawValue(map[string]any{
		"egress": hex.EncodeToString(digest[:]), "router": active,
	}))
}
