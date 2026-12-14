package betty

import (
	"strings"
	"sync"
	"time"
)

// Retrieval caching (meetings latency program): the same normalized question
// asked twice in a meeting (a repeated request, a clarify round-trip, two
// people asking the same thing) reuses the first retrieval instead of paying
// for it again. The cache is small and bounded per meeting, and every entry
// expires: a hive-status or weather answer is only as fresh as its TTL.

const (
	// DefaultRetrievalCacheTTL is how long a retrieval result is reused.
	DefaultRetrievalCacheTTL = 90 * time.Second
	// DefaultRetrievalCacheSize bounds the entries one meeting keeps.
	DefaultRetrievalCacheSize = 32
)

// retrievalCache is a bounded TTL cache of retrieval results.
type retrievalCache struct {
	mu   sync.Mutex
	ttl  time.Duration
	max  int
	at   map[string]time.Time
	hits map[string][]Snippet
}

func newRetrievalCache(ttl time.Duration, size int) *retrievalCache {
	if ttl <= 0 {
		ttl = DefaultRetrievalCacheTTL
	}
	if size <= 0 {
		size = DefaultRetrievalCacheSize
	}
	return &retrievalCache{ttl: ttl, max: size, at: map[string]time.Time{}, hits: map[string][]Snippet{}}
}

// key normalises a question for the cache: its content words, sorted.
func cacheKey(query string) string {
	return strings.Join(TopicKey(query), " ")
}

// get returns a fresh entry. ok is false for a miss and for an expired
// entry, which is dropped.
func (c *retrievalCache) get(key string, now time.Time) ([]Snippet, bool) {
	if c == nil || key == "" {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	at, ok := c.at[key]
	if !ok {
		return nil, false
	}
	if now.Sub(at) >= c.ttl {
		delete(c.at, key)
		delete(c.hits, key)
		return nil, false
	}
	return c.hits[key], true
}

// put stores one result, evicting expired entries and then the oldest.
func (c *retrievalCache) put(key string, snips []Snippet, now time.Time) {
	if c == nil || key == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, at := range c.at {
		if now.Sub(at) >= c.ttl {
			delete(c.at, k)
			delete(c.hits, k)
		}
	}
	if _, ok := c.at[key]; !ok && len(c.at) >= c.max {
		var oldest string
		var at time.Time
		for k, t := range c.at {
			if oldest == "" || t.Before(at) {
				oldest, at = k, t
			}
		}
		delete(c.at, oldest)
		delete(c.hits, oldest)
	}
	c.at[key] = now
	c.hits[key] = snips
}
