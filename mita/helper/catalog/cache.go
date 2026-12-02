package catalog

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"mita/helper/errs"
)

type target struct {
	repo    string
	pattern string
}

type cacheEntry struct {
	at     time.Time
	assets []Asset
}

// Resolver owns the release cache for the lifetime of the Go HTTP server.
type Resolver struct {
	mu      sync.Mutex
	targets map[string]map[string]target
	cache   map[string]cacheEntry
	client  *http.Client
	origin  string
	now     func() time.Time
}

func NewResolver(data []byte, client *http.Client, origin string) (*Resolver, error) {
	var document struct{ Clients []object }
	if err := json.Unmarshal(data, &document); err != nil {
		return nil, err
	}
	if err := Validate(document.Clients); err != nil {
		return nil, err
	}
	resolver := &Resolver{
		targets: map[string]map[string]target{},
		cache:   map[string]cacheEntry{},
		client:  client,
		origin:  origin,
		now:     time.Now,
	}
	for _, entry := range document.Clients {
		repo := str(entry["repo"])
		if repo == "" {
			continue
		}
		targets := map[string]target{}
		entries, _ := downloads(entry)
		for _, item := range entries {
			if pattern, ok := item["asset"]; ok {
				targets[str(item["target"])] = target{repo: repo, pattern: str(pattern)}
			}
		}
		resolver.targets[str(entry["id"])] = targets
	}
	return resolver, nil
}

func (r *Resolver) Resolve(clientID, targetID string) (string, error) {
	targets, ok := r.targets[clientID]
	if !ok {
		return "", errs.Invalidf("unknown client")
	}
	entry, ok := targets[targetID]
	if !ok {
		return "", errs.Invalidf("unknown download target")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	cached, ok := r.cache[entry.repo]
	if !ok || now.Sub(cached.at) >= 15*time.Minute {
		assets, err := Fetch(entry.repo, r.client, r.origin)
		if err != nil {
			return "", err
		}
		cached = cacheEntry{at: now, assets: assets}
		r.cache[entry.repo] = cached
	}
	return Match(entry.pattern, cached.assets)
}
