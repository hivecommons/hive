package dashboard

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

// Close waits out an activity save addActivity still has in flight. The save
// writes into the hub's data directory (MkdirAll plus a temp file), and one
// still running when the hub goes away races whatever removes that directory
// right afterwards — in CI, TestRepoItemReleaseQueueOfferableToAnotherLane
// failed t.TempDir()'s RemoveAll with "directory not empty" the moment a
// dispatch appended a "picked up" row, because nothing joined the save
// goroutine before the test's cleanups tore the directory out.
func TestContributeHubCloseWaitsForInFlightActivitySave(t *testing.T) {
	hub := newContributeWSHub(slog.Default(), nil)
	hub.activityFilePath = filepath.Join(t.TempDir(), "activity.json")
	// Close blocks on doneCh, whose only writer is cleanupLoop's deferred
	// close — and newContributeWSHub spawns no goroutines, start() does. A hub
	// that never started would hang Close forever before it ever reached the
	// activitySaves.Wait() this test exists to exercise, so start the loops
	// (after the field assignments above, per start()'s contract) exactly the
	// way NewContributeWSHub does for every production hub.
	hub.start()
	// asyncActivitySave keeps its production default (true), so the row below
	// persists on a fresh goroutine that Close must wait for; a synchronous
	// save would land before Close regardless and prove nothing.
	hub.addActivity("bee2", "picked up", "", "", "", "", "", "testorg/testrepo#8")
	hub.Close()
	data, err := os.ReadFile(hub.activityPath())
	if err != nil {
		t.Fatalf("the in-flight activity save did not land before Close returned: %v", err)
	}
	var entries []ActivityEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatalf("activity feed after Close is not valid JSON: %s (%v)", data, err)
	}
	if len(entries) != 1 || entries[0].Username != "bee2" || entries[0].Action != "picked up" {
		t.Fatalf("activity feed after Close = %+v", entries)
	}
}
