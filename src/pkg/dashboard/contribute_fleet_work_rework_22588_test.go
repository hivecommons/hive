package dashboard

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#22588: a spawned fix-pr repair the relay is running was on
// clankers[].in_flight[] but never became a Fleet work row, so with no primary
// task the card read "No work items in flight" while a PR was being repaired.

func fleetWorkRowsFor(snap FleetSnapshot, repo string, number int) []FleetWorkItem {
	var out []FleetWorkItem
	for _, w := range snap.Work {
		if w.Repo == repo && w.Number == number {
			out = append(out, w)
		}
	}
	return out
}

func spawnFixFor(t *testing.T, hub *ContributeWSHub, store *stagelabels.Store, user string, n int) {
	t.Helper()
	nd := fixNudge("r", n, "lint")
	nd.Author = user
	store.Observe(stagelabels.Key("org/r", n), stagelabels.ReturnedToContributor, nd.Reason)
	store.NoteAuthor(stagelabels.Key("org/r", n), user)
	hub.Nudge(context.Background(), nd)
}

func TestFleetWorkListsSpawnedFixWithoutPrimaryTask(t *testing.T) {
	hub, srv, store := reworkHub(t)
	srv.deps.Config.Contribute.MaxParallelFixes = 4
	got := captureFixDispatch(hub)
	fixConn(hub, "bob", &ContributorCapabilities{RelayCapabilities: []string{capFixPRInterrupt, capParallelSessions}, MaxParallelFixes: 2}, time.Now())

	spawnFixFor(t, hub, store, "bob", 1974)
	if len(*got) != 1 {
		t.Fatalf("expected 1 fix dispatch, got %d", len(*got))
	}

	snap := hub.FleetSnapshot()
	rows := fleetWorkRowsFor(snap, "org/r", 1974)
	if len(rows) != 1 {
		t.Fatalf("spawned fix-pr must be exactly one Fleet work row, got %d: %+v", len(rows), snap.Work)
	}
	w := rows[0]
	if w.Status != "in-progress" || w.Kind != taskKindFixPR || w.WorkKind != FleetWorkKindRework || w.GitHubUsername != "bob" || w.Mode == "" || w.TaskID == "" {
		t.Fatalf("spawned fix row: %+v", w)
	}
	if w.PrimaryRef != "" {
		t.Fatalf("repair without a primary task has primary_ref %q", w.PrimaryRef)
	}
	if len(snap.Work) != 1 {
		t.Fatalf("only the repair is in flight: %+v", snap.Work)
	}
}

func TestFleetWorkListsPrimaryAndSpawnedFix(t *testing.T) {
	hub, srv, store := reworkHub(t)
	srv.deps.Config.Contribute.MaxParallelFixes = 4
	captureFixDispatch(hub)
	now := time.Now()
	c := fixConn(hub, "bob", &ContributorCapabilities{RelayCapabilities: []string{capFixPRInterrupt, capParallelSessions}, MaxParallelFixes: 2}, now)

	store.Observe(stagelabels.Key("org/r", 100), stagelabels.Claimed, "")
	c.mu.Lock()
	c.currentTask = &WSTaskAssign{TaskID: "t-issue", Kind: "issue", Repo: "org/r", Number: 100, Title: "add thing"}
	c.taskAssignedAt = now.Add(-time.Minute)
	c.mu.Unlock()
	spawnFixFor(t, hub, store, "bob", 7)

	snap := hub.FleetSnapshot()
	if len(snap.Work) != 2 {
		t.Fatalf("want primary + spawned fix rows, got %+v", snap.Work)
	}
	primary := fleetWorkRowsFor(snap, "org/r", 100)
	fix := fleetWorkRowsFor(snap, "org/r", 7)
	if len(primary) != 1 || primary[0].TaskID != "t-issue" || primary[0].WorkKind != FleetWorkKindNew || primary[0].Status != "in-progress" {
		t.Fatalf("primary row: %+v", primary)
	}
	if len(fix) != 1 || fix[0].WorkKind != FleetWorkKindRework || fix[0].Status != "in-progress" {
		t.Fatalf("fix row: %+v", fix)
	}
	if fix[0].PrimaryRef != "org/r#100" || primary[0].PrimaryRef != "" {
		t.Fatalf("want primary_ref only on the repair row, got repair %q, primary %q", fix[0].PrimaryRef, primary[0].PrimaryRef)
	}
}

func TestFleetWorkOmitsQueuedUndispatchedFix(t *testing.T) {
	hub, _, store := reworkHub(t)
	// Offline-capable relay that has not been handed the fix yet.
	fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	store.Observe(stagelabels.Key("org/r", 2), stagelabels.ReturnedToContributor, "check-failing:build")
	store.NoteAuthor(stagelabels.Key("org/r", 2), "alice")
	hub.fixQueue().Enqueue("alice", fixqueue.Item{Repo: "org/r", Number: 2, Title: "queued"})

	snap := hub.FleetSnapshot()
	if rows := fleetWorkRowsFor(snap, "org/r", 2); len(rows) != 0 {
		t.Fatalf("a queued but undispatched repair is not in-flight work: %+v", rows)
	}
}
