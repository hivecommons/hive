package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Fleet work contributor rows carry the task's start time, as hive rows do.
func TestFleetWorkContributorRowsCarryStartedAt(t *testing.T) {
	hub, srv, store := reworkHub(t)
	srv.deps.Config.Contribute.MaxParallelFixes = 4
	captureFixDispatch(hub)
	now := time.Now()
	c := fixConn(hub, "bob", &ContributorCapabilities{RelayCapabilities: []string{capFixPRInterrupt, capParallelSessions}, MaxParallelFixes: 2}, now)

	assigned := now.Add(-90 * time.Minute).UTC().Truncate(time.Second)
	store.Observe(stagelabels.Key("org/r", 100), stagelabels.Claimed, "")
	c.mu.Lock()
	c.currentTask = &WSTaskAssign{TaskID: "t-issue", Kind: "issue", Repo: "org/r", Number: 100, Title: "add thing"}
	c.taskAssignedAt = assigned
	c.mu.Unlock()
	spawnFixFor(t, hub, store, "bob", 7)

	snap := hub.FleetSnapshot()
	primary := fleetWorkRowsFor(snap, "org/r", 100)
	fix := fleetWorkRowsFor(snap, "org/r", 7)
	if len(primary) != 1 || len(fix) != 1 {
		t.Fatalf("want one primary and one repair row, got %+v", snap.Work)
	}
	if primary[0].StartedAt == "" {
		t.Fatalf("contributor primary row has no started_at")
	}
	if want := assigned.Format(time.RFC3339); primary[0].StartedAt != want {
		t.Fatalf("primary started_at = %q, want %q", primary[0].StartedAt, want)
	}

	c.mu.Lock()
	dispatched := c.fixTasksAt[fix[0].TaskID]
	c.mu.Unlock()
	if dispatched.IsZero() {
		t.Fatalf("repair %q has no dispatch time on the connection", fix[0].TaskID)
	}
	if fix[0].StartedAt == "" {
		t.Fatalf("contributor repair row has no started_at")
	}
	if want := dispatched.UTC().Format(time.RFC3339); fix[0].StartedAt != want {
		t.Fatalf("repair started_at = %q, want %q", fix[0].StartedAt, want)
	}
}
