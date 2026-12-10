package httpguard

import (
	"sync"
	"time"
)

type Window struct {
	mu    sync.Mutex
	until time.Time
	hits  map[string]int
}

func (g *Window) Allow(key string, limit int, charge bool) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	if !now.Before(g.until) {
		g.until = now.Add(time.Minute)
		g.hits = make(map[string]int)
	}
	n, known := g.hits[key]
	if n >= limit || (!known && len(g.hits) >= 4096) {
		return false
	}
	if charge {
		g.hits[key]++
	}
	return true
}
