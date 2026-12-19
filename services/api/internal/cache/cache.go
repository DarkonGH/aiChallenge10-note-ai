// Package cache provides a small in-memory TTL cache with bounded size.
// It is safe for concurrent use by HTTP handlers.
package cache

import (
	"sync"
	"time"
)

type entry[V any] struct {
	value   V
	expires time.Time
	seq     uint64
}

// Cache is a bounded in-memory key/value cache with per-entry TTL.
type Cache[V any] struct {
	mu    sync.Mutex
	items map[string]entry[V]
	max   int
	ttl   time.Duration
	now   func() time.Time
	seq   uint64
}

// New returns a cache that keeps at most max entries for ttl.
func New[V any](ttl time.Duration, max int) *Cache[V] {
	if ttl <= 0 {
		ttl = 30 * time.Minute
	}
	if max <= 0 {
		max = 512
	}
	return &Cache[V]{
		items: make(map[string]entry[V]),
		max:   max,
		ttl:   ttl,
		now:   time.Now,
	}
}

// Get returns a live cached value and refreshes nothing (fixed TTL).
func (c *Cache[V]) Get(key string) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	it, ok := c.items[key]
	if !ok {
		var zero V
		return zero, false
	}
	now := c.now()
	if !now.Before(it.expires) {
		delete(c.items, key)
		var zero V
		return zero, false
	}
	return it.value, true
}

// Set stores value under key, evicting expired and then the oldest entries
// when the cache is over capacity.
func (c *Cache[V]) Set(key string, value V) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if _, exists := c.items[key]; !exists && len(c.items) >= c.max {
		for k, it := range c.items {
			if !now.Before(it.expires) {
				delete(c.items, k)
			}
		}
	}
	for len(c.items) >= c.max {
		var oldestKey string
		var oldestSeq uint64
		first := true
		for k, it := range c.items {
			if first || it.seq < oldestSeq {
				oldestSeq = it.seq
				oldestKey = k
				first = false
			}
		}
		if first {
			break
		}
		delete(c.items, oldestKey)
	}
	c.seq++
	c.items[key] = entry[V]{value: value, expires: now.Add(c.ttl), seq: c.seq}
}

// Len returns the number of stored entries (including expired ones not yet
// evicted). Primarily useful for tests.
func (c *Cache[V]) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.items)
}
