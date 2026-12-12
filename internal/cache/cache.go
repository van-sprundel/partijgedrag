package cache

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type CachePolicy int

const (
	PolicyDynamic   CachePolicy = iota // public, max-age=300, stale-while-revalidate=3600
	PolicyImmutable                    // public, max-age=31536000, immutable
	PolicyNoStore                      // no-store, no-cache
)

const (
	maxEntries         = 256
	generationLifetime = 15 * time.Minute
)

type entry struct {
	key   string
	value any
}

type Cache struct {
	mu           sync.RWMutex
	items        map[string]*list.Element
	recent       list.List
	expiresAt    time.Time
	lastChange   time.Time
	syncVersion  uint64
	lastSyncedAt time.Time
	appVersion   string
	startedAt    time.Time
}

var globalCache = New()

func Global() *Cache {
	return globalCache
}

func New() *Cache {
	now := time.Now().UTC()
	return &Cache{
		items:        make(map[string]*list.Element),
		expiresAt:    now.Add(generationLifetime),
		syncVersion:  1,
		lastSyncedAt: now,
		appVersion:   strconv.FormatInt(now.UnixNano(), 36),
		startedAt:    now,
	}
}

// Refresh picks up changes committed by other processes, including the systemd
// sync timer. No-op runs must not evict popular analyses.
func (c *Cache) Refresh(ctx context.Context, pool *pgxpool.Pool) error {
	var changed *time.Time
	err := pool.QueryRow(ctx, `
		SELECT max(finished_at) FROM ingestion_runs
		WHERE finished_at IS NOT NULL AND records_changed > 0
	`).Scan(&changed)
	if err != nil || changed == nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if changed.After(c.lastChange) {
		c.lastChange = *changed
		c.invalidateLocked(time.Now().UTC())
	}
	return nil
}

func (c *Cache) Watch(ctx context.Context, pool *pgxpool.Pool) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			check, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := c.Refresh(check, pool)
			cancel()
			if err != nil && ctx.Err() == nil {
				log.Printf("cache refresh: %v", err)
			}
		}
	}
}

func (c *Cache) Invalidate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.invalidateLocked(time.Now().UTC())
}

func (c *Cache) invalidateLocked(now time.Time) {
	clear(c.items)
	c.recent.Init()
	c.syncVersion++
	c.lastSyncedAt = now
	c.expiresAt = now.Add(generationLifetime)
}

// Expire entries and HTTP validators together. This bounds staleness even for
// maintenance jobs without ingestion runs or an unavailable change feed.
func (c *Cache) expireLocked() {
	if now := time.Now().UTC(); !now.Before(c.expiresAt) {
		c.invalidateLocked(now)
	}
}

func (c *Cache) Get(key string) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expireLocked()
	e := c.items[key]
	if e == nil {
		return nil, false
	}
	c.recent.MoveToFront(e)
	return e.Value.(entry).value, true
}

func (c *Cache) Set(key string, value any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expireLocked()
	if e := c.items[key]; e != nil {
		e.Value = entry{key, value}
		c.recent.MoveToFront(e)
		return
	}
	if len(c.items) >= maxEntries {
		oldest := c.recent.Back()
		delete(c.items, oldest.Value.(entry).key)
		c.recent.Remove(oldest)
	}
	c.items[key] = c.recent.PushFront(entry{key, value})
}

func (c *Cache) GetSyncVersion() uint64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.syncVersion
}

func (c *Cache) GetLastSyncedAt() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.lastSyncedAt
}

// GenerateETag computes an ETag string based on route, params, sync version, last synced time, and app version.
func (c *Cache) GenerateETag(route string) string {
	c.mu.Lock()
	c.expireLocked()
	ver := c.syncVersion
	ts := c.lastSyncedAt.Unix()
	appVer := c.appVersion
	c.mu.Unlock()

	data := fmt.Sprintf("%s:v%d:%d:app%s", route, ver, ts, appVer)
	hash := sha256.Sum256([]byte(data))
	return fmt.Sprintf(`W/"%s"`, hex.EncodeToString(hash[:8]))
}

// Middleware wraps an http.HandlerFunc with Cache-Control headers and ETag / 304 Not Modified validation.
func (c *Cache) Middleware(policy CachePolicy, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if policy == PolicyNoStore {
				w.Header().Set("Cache-Control", "no-store, no-cache")
			}
			next(w, r)
			return
		}

		switch policy {
		case PolicyNoStore:
			w.Header().Set("Cache-Control", "no-store, no-cache")
			next(w, r)
			return
		case PolicyImmutable:
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		case PolicyDynamic:
			w.Header().Set("Cache-Control", "public, max-age=300, stale-while-revalidate=3600")
		}

		routeKey := r.URL.RequestURI()
		etag := c.GenerateETag(routeKey)
		lastMod := c.GetLastSyncedAt()
		if c.startedAt.After(lastMod) {
			lastMod = c.startedAt
		}
		lastMod = lastMod.Truncate(time.Second)

		w.Header().Set("ETag", etag)
		w.Header().Set("Last-Modified", lastMod.Format(http.TimeFormat))

		// Check If-None-Match
		ifIfNoneMatch := r.Header.Get("If-None-Match")
		if ifIfNoneMatch != "" && (ifIfNoneMatch == etag || ifIfNoneMatch == "*") {
			w.WriteHeader(http.StatusNotModified)
			return
		}

		// Check If-Modified-Since
		ifIfModSince := r.Header.Get("If-Modified-Since")
		if ifIfNoneMatch == "" && ifIfModSince != "" {
			parsedTime, err := time.Parse(http.TimeFormat, ifIfModSince)
			if err == nil && !lastMod.After(parsedTime) {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}

		next(w, r)
	}
}
