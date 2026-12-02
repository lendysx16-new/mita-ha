package adminapi

import (
	"encoding/json"
	"net/http"
	"path/filepath"

	"mita/helper/database"
	"mita/helper/py"
	"mita/helper/store"
)

func (s *Server) databaseStatus(w http.ResponseWriter, route string) {
	name := "logs.json"
	var defaults any = database.LogStatus{}
	if route == "get_backup" {
		name, defaults = "backup.json", database.BackupStatus{}
	}
	raw := py.Marshal(defaults)
	if s.DBStatusDir != "" {
		var err error
		raw, err = store.Read(filepath.Join(s.DBStatusDir, name), raw, false)
		if err != nil {
			fail(w, 503, "database status unavailable")
			return
		}
	}
	var status object
	if json.Unmarshal(raw, &status) != nil || status == nil {
		fail(w, 503, "database status unavailable")
		return
	}
	reply(w, 200, map[string]any{"status": status})
}
