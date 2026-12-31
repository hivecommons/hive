package github

import (
	"sync"
	"time"
)

// DeliveryReplayCache remembers recently accepted webhook delivery keys so a
// captured delivery cannot be dispatched twice inside a window. It is the one
// implementation both ends of the hub→spoke webhook path use: the spoke keys
// it by the relay-signed delivery ID (pkg/dashboard webhook_relay.go,
// hivecommons/hive#17911) and the hub by the GitHub-signed body
// (pkg/hub webhook.go, hivecommons/hive#29272).
//
// Callers record a key only after the delivery authenticates, so
// unauthenticated traffic can neither fill nor evict it. It fails open: a key
// that was pruned or evicted is treated as new, never as a reason to reject
// everything. The zero value is ready to use.
type DeliveryReplayCache struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

// FirstSeen records key at now and reports whether it was new, that is not
// already accepted within ttl. Expired entries are pruned on the way in, and
// when limit keys are held the oldest is dropped to make room.
func (c *DeliveryReplayCache) FirstSeen(key string, now time.Time, ttl time.Duration, limit int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen == nil {
		c.seen = make(map[string]time.Time)
	}
	if at, ok := c.seen[key]; ok && now.Sub(at) < ttl {
		return false
	}
	for k, at := range c.seen {
		if now.Sub(at) >= ttl {
			delete(c.seen, k)
		}
	}
	if limit > 0 && len(c.seen) >= limit {
		oldestKey, oldestAt := "", now
		for k, at := range c.seen {
			if oldestKey == "" || at.Before(oldestAt) {
				oldestKey, oldestAt = k, at
			}
		}
		delete(c.seen, oldestKey)
	}
	c.seen[key] = now
	return true
}

// Len reports how many keys are remembered.
func (c *DeliveryReplayCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.seen)
}
