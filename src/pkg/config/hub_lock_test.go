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

// TestRevertHubChangeKeepsAnotherWritersChange: a writer's save failed and
// its change is put back, while a change another writer published during
// that save stays.
func TestRevertHubChangeKeepsAnotherWritersChange(t *testing.T) {
	c := &Config{}
	c.UpdateHub(func(h *HubConfig) { h.URL = "https://before.example.test"; h.ClusterID = "c0" })

	u := c.BeginHubUpdate()
	u.Hub.URL = "https://mine.example.test"
	u.Hub.DashboardURL = "https://dash.example.test"
	u.Commit()
	// While the first writer's save is running, a second writer publishes a
	// change to another field, and overwrites one the first writer set.
	c.UpdateHub(func(h *HubConfig) { h.ClusterID = "c1"; h.DashboardURL = "https://theirs.example.test" })
	// The first writer's save fails.
	u.Rollback()

	got := c.HubView()
	if got.URL != "https://before.example.test" {
		t.Errorf("url = %q: the failed writer's own change was not put back", got.URL)
	}
	if got.ClusterID != "c1" {
		t.Errorf("cluster_id = %q: another writer's change was dropped", got.ClusterID)
	}
	if got.DashboardURL != "https://theirs.example.test" {
		t.Errorf("dashboard_url = %q: a field another writer changed since was reverted", got.DashboardURL)
	}
}

// TestRestoreKeepingHubLeavesTheHubBlock: a handler that restores the whole
// config after a failed save does not undo a hub write made meanwhile.
func TestRestoreKeepingHubLeavesTheHubBlock(t *testing.T) {
	c := &Config{HiveID: "before"}
	c.UpdateHub(func(h *HubConfig) { h.URL = "https://before.example.test" })
	snapshot := c.CopyForRollback()
	c.HiveID = "changed by the handler"
	c.UpdateHub(func(h *HubConfig) { h.URL = "https://written-meanwhile.example.test" })
	c.RestoreKeepingHub(snapshot)
	if c.HiveID != "before" {
		t.Errorf("hive id = %q: the handler's change was not restored", c.HiveID)
	}
	if got := c.HubView().URL; got != "https://written-meanwhile.example.test" {
		t.Errorf("hub url = %q: the restore undid a hub write", got)
	}
}
