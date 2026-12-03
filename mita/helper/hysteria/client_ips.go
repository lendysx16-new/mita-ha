package hysteria

import (
	"crypto/sha256"
	"time"

	"mita/helper/clientip"
)

type authAddress struct {
	IP         string
	Credential [32]byte
	Seen       time.Time
}

func (s *Service) rememberClientIP(account, password, endpoint string) {
	ip := clientip.ParseEndpoint(endpoint)
	if account == "" || ip == "" {
		return
	}
	s.ipMu.Lock()
	defer s.ipMu.Unlock()
	if s.clientIPs == nil {
		s.clientIPs = map[string]authAddress{}
	}
	s.clientIPs[account] = authAddress{IP: ip, Credential: sha256.Sum256([]byte(password)), Seen: time.Now()}
	if len(s.clientIPs) > 4096 {
		var oldest string
		var seen time.Time
		for name, entry := range s.clientIPs {
			if oldest == "" || entry.Seen.Before(seen) {
				oldest, seen = name, entry.Seen
			}
		}
		delete(s.clientIPs, oldest)
	}
}

func (s *Service) ClientIPs(accounts map[string]string, enabled bool) map[string]string {
	s.ipMu.Lock()
	defer s.ipMu.Unlock()
	result := map[string]string{}
	for name, entry := range s.clientIPs {
		password, exists := accounts[name]
		if !enabled || !exists || entry.Credential != sha256.Sum256([]byte(password)) {
			continue
		}
		result[name] = entry.IP
	}
	return result
}

func (s *Service) pruneClientIPs(accounts map[string]Account, enabled bool) {
	s.ipMu.Lock()
	defer s.ipMu.Unlock()
	for name, entry := range s.clientIPs {
		account, exists := accounts[name]
		if !enabled || !exists || entry.Credential != sha256.Sum256([]byte(account.Password)) {
			delete(s.clientIPs, name)
		}
	}
}
