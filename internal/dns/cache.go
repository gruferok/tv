package dns

import (
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type cacheEntry struct {
	wire      []byte
	expiresAt time.Time
}

type responseCache struct {
	mu      sync.RWMutex
	items   map[string]cacheEntry
	maxSize int
	nowFn   func() time.Time
	hits    atomic.Int64
	misses  atomic.Int64
}

func newResponseCache(maxSize int, nowFn func() time.Time) *responseCache {
	if maxSize <= 0 {
		maxSize = 2048
	}
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &responseCache{
		items:   make(map[string]cacheEntry),
		maxSize: maxSize,
		nowFn:   nowFn,
	}
}

func cacheKey(qname string, qtype uint16) string {
	return strings.ToLower(strings.TrimSuffix(qname, ".")) + "|" + strconv.Itoa(int(qtype))
}

func (c *responseCache) get(qname string, qtype uint16, txID uint16) ([]byte, bool) {
	key := cacheKey(qname, qtype)
	now := c.nowFn()

	c.mu.RLock()
	ent, ok := c.items[key]
	c.mu.RUnlock()
	if !ok {
		c.misses.Add(1)
		return nil, false
	}
	if !now.Before(ent.expiresAt) {
		c.mu.Lock()
		if cur, exists := c.items[key]; exists && !now.Before(cur.expiresAt) {
			delete(c.items, key)
		}
		c.mu.Unlock()
		c.misses.Add(1)
		return nil, false
	}
	c.hits.Add(1)
	return RewriteTxID(ent.wire, txID), true
}

func (c *responseCache) put(qname string, qtype uint16, wire []byte, ttl time.Duration) {
	if ttl <= 0 || len(wire) < headerLen {
		return
	}
	key := cacheKey(qname, qtype)
	now := c.nowFn()
	cp := make([]byte, len(wire))
	copy(cp, wire)

	c.mu.Lock()
	if len(c.items) >= c.maxSize {
		for k, v := range c.items {
			if !now.Before(v.expiresAt) {
				delete(c.items, k)
			}
		}
		if len(c.items) >= c.maxSize {
			for k := range c.items {
				delete(c.items, k)
				break
			}
		}
	}
	c.items[key] = cacheEntry{
		wire:      cp,
		expiresAt: now.Add(ttl),
	}
	c.mu.Unlock()
}

func (c *responseCache) stats() (entries int, hitRate float64) {
	now := c.nowFn()
	c.mu.RLock()
	for _, v := range c.items {
		if now.Before(v.expiresAt) {
			entries++
		}
	}
	c.mu.RUnlock()

	h := c.hits.Load()
	m := c.misses.Load()
	total := h + m
	if total > 0 {
		hitRate = float64(h) / float64(total)
	}
	return entries, hitRate
}
