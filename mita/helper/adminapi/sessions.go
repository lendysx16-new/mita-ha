package adminapi

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"
)

type sessions struct {
	mu     sync.Mutex
	tokens map[string]time.Time
}

func (s *sessions) issue(now time.Time) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tokens == nil {
		s.tokens = make(map[string]time.Time)
	}
	for k, e := range s.tokens {
		if !now.Before(e) {
			delete(s.tokens, k)
		}
	}
	if len(s.tokens) >= 4096 {
		return ""
	}
	var raw [32]byte
	rand.Read(raw[:])
	token := hex.EncodeToString(raw[:])
	s.tokens[token] = now.Add(time.Duration(SessionSeconds) * time.Second)
	return token
}
func (s *sessions) valid(token string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now.Before(s.tokens[token]) {
		return true
	}
	delete(s.tokens, token)
	return false
}
func (s *sessions) revoke(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tokens, token)
}
