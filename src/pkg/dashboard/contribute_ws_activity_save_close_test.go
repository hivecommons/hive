package dashboard

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Close drains the activity feed's asynchronous saves: addActivity persists
// each appended entry on a fresh goroutine, and a save launched by the last
// append of a test used to still be writing into the contributors dir after
// Close returned — racing the framework's t.TempDir removal and failing the
// test with "TempDir RemoveAll cleanup: directory not empty" (the MkdirAll/
// CreateTemp inside saveActivity recreating the directory mid-removal).
//
// The race is made deterministic here by holding activitySaveMu across the
// append, which parks the spawned save exactly where a real save sits
// mid-write when teardown begins.
func TestCloseWaitsForInFlightActivitySave(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HIVE_CONTRIBUTORS_DIR", filepath.Join(root, "contributors"))
	hub := NewContributeWSHub(slog.Default(), nil)
	hub.asyncActivitySave = true
	hub.persistActivity = true

	hub.activitySaveMu.Lock()
	hub.addActivity("bee2", "picked up", "fix", "claude", "opus", "", "", "fix-pr testorg/testrepo#8 (task fix-1)")

	closed := make(chan struct{})
	go func() {
		hub.Close()
		close(closed)
	}()
	select {
	case <-closed:
		hub.activitySaveMu.Unlock()
		t.Fatal("Close returned while an activity save was still in flight")
	case <-time.After(100 * time.Millisecond):
		// Close is parked on the drain, as it must be.
	}
	hub.activitySaveMu.Unlock()
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not return after the in-flight activity save finished")
	}
	// The drained save committed to disk rather than being cut off by, or
	// outliving, the hub's teardown.
	if _, err := os.Stat(hub.activityPath()); err != nil {
		t.Fatalf("activity feed not persisted after Close: %v", err)
	}
}
