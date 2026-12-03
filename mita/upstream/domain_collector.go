package socks5

import (
	"encoding/json"
	"net"
	"os"
	"strings"
	"sync"
	"time"
)

type domainTrafficKey struct {
	Account string
	Domain  string
	Minute  int64
}

type domainTrafficRow struct {
	Account string `json:"account"`
	Domain  string `json:"domain"`
	Minute  int64  `json:"minute"`
	Down    int64  `json:"down"`
	Up      int64  `json:"up"`
}

var domainTrafficEnabled = os.Getenv("MITA_DOMAIN_STATS") == "true"
var domainTrafficOnce sync.Once
var domainTrafficMu sync.Mutex
var domainTrafficRows = map[domainTrafficKey]domainTrafficRow{}

func domainTrafficName(name string) string {
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	if len(name) == 0 || len(name) > 253 || net.ParseIP(name) != nil || !strings.Contains(name, ".") {
		return ""
	}
	for _, label := range strings.Split(name, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return ""
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return ""
			}
		}
	}
	return name
}

func recordDomainTraffic(account, domain string, down, up int64) {
	if down <= 0 && up <= 0 {
		return
	}
	domainTrafficOnce.Do(func() { go flushDomainTraffic() })
	key := domainTrafficKey{Account: account, Domain: domain, Minute: time.Now().Unix()/60*60}
	domainTrafficMu.Lock()
	defer domainTrafficMu.Unlock()
	row, ok := domainTrafficRows[key]
	if !ok && len(domainTrafficRows) >= 4096 {
		return
	}
	row.Account, row.Domain, row.Minute = key.Account, key.Domain, key.Minute
	row.Down += down
	row.Up += up
	domainTrafficRows[key] = row
}

func flushDomainTraffic() {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		domainTrafficMu.Lock()
		pending := domainTrafficRows
		domainTrafficRows = map[domainTrafficKey]domainTrafficRow{}
		domainTrafficMu.Unlock()
		if len(pending) == 0 {
			continue
		}
		rows := make([]domainTrafficRow, 0, len(pending))
		for _, row := range pending {
			rows = append(rows, row)
		}
		conn, err := net.DialTimeout("unix", "/run/mita-domain-stats/collector.sock", 250*time.Millisecond)
		if err != nil {
			continue
		}
		_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
		_ = json.NewEncoder(conn).Encode(rows)
		_ = conn.Close()
	}
}
