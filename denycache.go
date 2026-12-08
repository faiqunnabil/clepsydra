// SPDX-License-Identifier: Apache-2.0

package clepsydra

import (
	"strings"
	"sync"
	"time"
)

// denyCache remembers keys that were denied until their RetryAfter
// elapses, so repeated requests skip the store. Times are nanoseconds
// since base on the monotonic clock.
type denyCache struct {
	base    time.Time
	maxKeys int

	mu      sync.Mutex
	entries map[string]int64
}

func newDenyCache(maxKeys int) *denyCache {
	return &denyCache{base: time.Now(), maxKeys: maxKeys, entries: make(map[string]int64)}
}

func (c *denyCache) now() int64 { return int64(time.Since(c.base)) }

// lookup returns how long key stays denied, or 0.
func (c *denyCache) lookup(key string) time.Duration {
	now := c.now()
	c.mu.Lock()
	until, ok := c.entries[key]
	if ok && until <= now {
		delete(c.entries, key)
		ok = false
	}
	c.mu.Unlock()
	if !ok {
		return 0
	}
	return time.Duration(until - now)
}

func (c *denyCache) add(key string, retryAfter time.Duration) {
	if retryAfter <= 0 {
		return
	}
	now := c.now()
	until := now + int64(retryAfter)
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, ok := c.entries[key]; ok {
		c.entries[key] = max(old, until)
		return
	}
	if len(c.entries) >= c.maxKeys {
		c.evict(now)
	}
	c.entries[strings.Clone(key)] = until
}

func (c *denyCache) remove(key string) {
	c.mu.Lock()
	delete(c.entries, key)
	c.mu.Unlock()
}

// evict drops expired entries from a random sample of 8, or the entry
// expiring soonest when none has expired.
func (c *denyCache) evict(now int64) {
	var victim string
	var soonest int64
	seen, removed, found := 0, false, false
	for k, until := range c.entries {
		if until <= now {
			delete(c.entries, k)
			removed = true
		} else if !found || until < soonest {
			victim, soonest, found = k, until, true
		}
		if seen++; seen == 8 {
			break
		}
	}
	if !removed && found {
		delete(c.entries, victim)
	}
}
