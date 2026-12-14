package requestaudit

import (
	"sync"
	"time"
)

const blockedTTL = 10 * time.Minute

const cacheTTL = time.Hour

type fingerprintCache struct {
	mu      sync.Mutex
	entries map[[32]byte]cacheEntry
	order   [][32]byte // 简单 FIFO 驱逐，上限 4096 条防内存膨胀
}

type cacheEntry struct {
	verdicts map[string]float64 // ruleID -> probability
	blocked  bool
	expires  time.Time
}

const cacheMaxEntries = 4096

func newFingerprintCache() *fingerprintCache {
	return &fingerprintCache{entries: map[[32]byte]cacheEntry{}}
}

func (c *fingerprintCache) get(key [32]byte, now time.Time) (map[string]float64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok || !now.Before(entry.expires) {
		return nil, false
	}
	out := make(map[string]float64, len(entry.verdicts))
	for k, v := range entry.verdicts {
		out[k] = v
	}
	return out, true
}

func (c *fingerprintCache) put(key [32]byte, verdicts map[string]float64, blocked bool, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.entries[key]; !ok {
		c.order = append(c.order, key)
		for len(c.order) > cacheMaxEntries {
			victim := c.order[0]
			c.order = c.order[1:]
			delete(c.entries, victim)
		}
	}
	cp := make(map[string]float64, len(verdicts))
	for k, v := range verdicts {
		cp[k] = v
	}
	ttl := cacheTTL
	if blocked {
		ttl = blockedTTL
	}
	c.entries[key] = cacheEntry{verdicts: cp, blocked: blocked, expires: now.Add(ttl)}
}

// PurgeBlockedVerdicts 保留放行缓存、放行凭证及其原有效期。
func (a *Auditor) PurgeBlockedVerdicts() int {
	c := a.cache
	c.mu.Lock()
	defer c.mu.Unlock()
	now := a.now()
	cleared := 0
	keep := c.order[:0]
	for _, key := range c.order {
		entry := c.entries[key]
		if !now.Before(entry.expires) || entry.blocked {
			if entry.blocked && now.Before(entry.expires) {
				cleared++
			}
			delete(c.entries, key)
		} else {
			keep = append(keep, key)
		}
	}
	c.order = keep
	return cleared
}
