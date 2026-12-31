package github

import (
	"strconv"
	"testing"
	"time"
)

func TestDeliveryReplayCache(t *testing.T) {
	var c DeliveryReplayCache
	now := time.Now()
	const ttl, limit = time.Minute, 3
	if !c.FirstSeen("a", now, ttl, limit) || c.FirstSeen("a", now.Add(ttl-time.Second), ttl, limit) {
		t.Fatal("a key must be new once and seen again inside the TTL")
	}
	if !c.FirstSeen("b", now, ttl, limit) {
		t.Fatal("a different key must be new")
	}
	if !c.FirstSeen("a", now.Add(ttl), ttl, limit) {
		t.Fatal("a key older than the TTL must be new again")
	}
	for i := 0; i < 10; i++ {
		c.FirstSeen(strconv.Itoa(i), now.Add(ttl+time.Duration(i)*time.Millisecond), ttl, limit)
	}
	if n := c.Len(); n > limit {
		t.Fatalf("cache holds %d keys, want at most %d", n, limit)
	}
}
