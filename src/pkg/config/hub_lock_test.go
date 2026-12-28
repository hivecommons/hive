package config

import (
	"sync"
	"testing"
)

// TestHubUpdatesDoNotLoseEachOther: many writers each change their own field
// of the hub block through UpdateHub. With a copy-then-publish and no
// writers' lock, one writer's publish would undo another's.
func TestHubUpdatesDoNotLoseEachOther(t *testing.T) {
	c := &Config{}
	const rounds = 200
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < rounds; i++ {
			c.UpdateHub(func(h *HubConfig) { h.URL = "https://hub.example.test" })
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < rounds; i++ {
			u := c.BeginHubUpdate()
			u.Hub.ClusterID = "cluster-1"
			u.Commit()
		}
	}()
	// A reader runs alongside: under the race detector this fails if a
	// writer touches the block outside the lock.
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			default:
				_ = c.HubView().URL
			}
		}
	}()
	wg.Wait()
	close(done)
	if got := c.HubView(); got.URL != "https://hub.example.test" || got.ClusterID != "cluster-1" {
		t.Errorf("after both writers: url=%q cluster_id=%q, one change was lost", got.URL, got.ClusterID)
	}
}

// TestHubUpdateAbortPublishesNothing: a multi-step update that is dropped
// leaves the block as it was, and the lock free for the next writer.
func TestHubUpdateAbortPublishesNothing(t *testing.T) {
	c := &Config{}
	c.UpdateHub(func(h *HubConfig) { h.URL = "https://before.example.test" })
	u := c.BeginHubUpdate()
	u.Hub.URL = "https://never.example.test"
	if got := c.HubView().URL; got != "https://before.example.test" {
		t.Errorf("a reader saw the unpublished block: %q", got)
	}
	u.Abort()
	u.Abort() // a second call, and one after Commit, is a no-op
	if got := c.HubView().URL; got != "https://before.example.test" {
		t.Errorf("an aborted update changed the block: %q", got)
	}
	u2 := c.BeginHubUpdate()
	if u2.Previous.URL != "https://before.example.test" {
		t.Errorf("Previous = %q", u2.Previous.URL)
	}
	u2.Hub.URL = "https://after.example.test"
	u2.Commit()
	u2.Abort()
	if got := c.HubView().URL; got != "https://after.example.test" {
		t.Errorf("a committed update did not publish: %q", got)
	}
}
