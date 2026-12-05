package betty

import (
	"testing"
	"time"
)

func TestRetrievalCacheTTL(t *testing.T) {
	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	c := newRetrievalCache(90*time.Second, 2)
	hits := []Snippet{{Source: "knowledge", Title: "t", Text: "x"}}
	c.put("open issues", hits, now)
	if got, ok := c.get("open issues", now.Add(89*time.Second)); !ok || len(got) != 1 {
		t.Fatalf("fresh entry: %+v %v", got, ok)
	}
	if _, ok := c.get("open issues", now.Add(90*time.Second)); ok {
		t.Fatal("expired entry served")
	}
	if _, ok := c.get("", now); ok {
		t.Fatal("empty key served")
	}
}

func TestRetrievalCacheBounds(t *testing.T) {
	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	c := newRetrievalCache(time.Minute, 2)
	c.put("a", []Snippet{{Title: "a"}}, now)
	c.put("b", []Snippet{{Title: "b"}}, now.Add(time.Second))
	c.put("c", []Snippet{{Title: "c"}}, now.Add(2*time.Second))
	if _, ok := c.get("a", now.Add(3*time.Second)); ok {
		t.Fatal("oldest entry not evicted")
	}
	if _, ok := c.get("c", now.Add(3*time.Second)); !ok {
		t.Fatal("newest entry missing")
	}
	if len(c.at) > 2 {
		t.Fatalf("%d entries kept", len(c.at))
	}
}

func TestCacheKeyNormalises(t *testing.T) {
	if cacheKey("How many open issues are there?") != cacheKey("how many open issues are there") {
		t.Fatalf("equivalent questions got different keys: %q vs %q",
			cacheKey("How many open issues are there?"), cacheKey("how many open issues are there"))
	}
}
