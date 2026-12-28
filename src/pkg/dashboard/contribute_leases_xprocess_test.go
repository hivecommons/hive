package dashboard

import (
	"testing"
	"time"
)

// A rolling update runs two hubs over one task-leases.json: the new one reads
// it at boot, and the old one keeps handing out tasks until it is stopped.
// Observed 2026-12-28 on hivecommons/hive#27633 (hive v6).
func TestLeaseIssuedByTheOldPodAfterTheNewOneBootedIsResumable(t *testing.T) {
	oldPod, _ := covK2Hub(t)
	newPod := restartedHub(t)
	now := time.Now()
	if err := oldPod.recordLease("c-late", "ct-late", "myorg/repo1", 31, "contributor", 7, now); err != nil {
		t.Fatalf("setup: %v", err)
	}
	// The new hub saves its own registry over the same file.
	if err := newPod.recordLease("c-other", "ct-other", "myorg/repo1", 32, "contributor", 5, now); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if !newPod.leasedIssueKeys("c-someone-else", now)["myorg/repo1#31"] {
		t.Fatal("the new hub offers #31 to others while the old hub's worker is on it")
	}
	if newPod.lookupLease("c-late", "ct-late", "myorg/repo1", 31, 7, now) == nil {
		t.Fatal("the new hub refused to resume the task the old hub handed out")
	}
	if gen := newPod.taskGen.Load(); gen < 7 {
		t.Fatalf("task generation = %d, want at least the adopted lease's 7", gen)
	}
}

// The relay can come back before the new hub saves or selects anything.
func TestLeaseIssuedByTheOldPodIsFoundOnResume(t *testing.T) {
	oldPod, _ := covK2Hub(t)
	newPod := restartedHub(t)
	now := time.Now()
	if err := oldPod.recordLease("c-late", "ct-late", "myorg/repo1", 31, "contributor", 7, now); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if newPod.lookupLease("c-late", "ct-late", "myorg/repo1", 31, 7, now) == nil {
		t.Fatal("the new hub refused to resume the task the old hub handed out")
	}
}

// A task this hub released does not come back because the other hub still has
// it in memory and saves again.
func TestLeaseReleasedHereIsNotTakenBackFromTheOldPod(t *testing.T) {
	oldPod, _ := covK2Hub(t)
	now := time.Now()
	if err := oldPod.recordLease("c-done", "ct-done", "myorg/repo1", 33, "contributor", 7, now); err != nil {
		t.Fatalf("setup: %v", err)
	}
	newPod := restartedHub(t)
	newPod.revokeLease("c-done", "ct-done")
	if err := oldPod.renewLease("c-done", "ct-done", now.Add(time.Second)); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if newPod.lookupLease("c-done", "ct-done", "myorg/repo1", 33, 7, now) != nil {
		t.Fatal("a released task came back from the other hub's save")
	}
}
