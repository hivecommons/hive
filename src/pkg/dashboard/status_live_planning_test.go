package dashboard

import (
	"testing"

	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/planning"
)

// TestLivePlanningReadsTheStoreNotTheSnapshot pins #24293: the architect
// writes child beads straight to its store (bd decompose), which does not
// rebuild the published status snapshot. /api/plan/{epicID} reads the store
// live, so /api/status must recompute the planning block from the same store
// instead of reporting "pending_decompose: 1, childrenTotal: 0" minutes after
// the plan was built.
func TestLivePlanningReadsTheStoreNotTheSnapshot(t *testing.T) {
	store, err := beads.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	epic, err := planning.EpicFromIssue(store, ghpkg.Issue{
		Repo:   "hivecommons/hive",
		Number: 24287,
		URL:    "https://github.com/hivecommons/hive/issues/24287",
		Title:  "RFC: make issue-fold events auditable",
	}, "")
	if err != nil {
		t.Fatalf("mint epic: %v", err)
	}
	if !planning.DecomposePending(mustBead(t, store, epic.ID)) {
		t.Fatal("a freshly minted epic should be pending decomposition")
	}

	level := 6
	srv := &Server{deps: &Dependencies{
		Config:     &config.Config{ACMMLevel: &level},
		BeadStores: map[string]*beads.Store{planning.ArchitectAgentName: store},
	}}

	// The snapshot was built while the epic was still queued.
	stale := FrontendPlanning{Available: true, ActivePlans: 1, AwaitingReview: 1, PendingDecompose: 1}
	got := srv.livePlanning(stale)
	if got.PendingDecompose != 1 {
		t.Fatalf("while still pending: PendingDecompose = %d, want 1", got.PendingDecompose)
	}

	// The architect hands the plan back: children materialize and the pending
	// marker clears. Nothing rebuilds the snapshot.
	if err := store.UnsetMetadata(epic.ID, planning.MetaDecomposePending); err != nil {
		t.Fatalf("clear pending: %v", err)
	}
	if err := store.SetMetadata(epic.ID, planning.MetaPlanStatus, planning.PlanStatusApproved); err != nil {
		t.Fatalf("approve: %v", err)
	}
	child, err := store.Create("write the audit helper", beads.TypeTask, 2, "architect", "")
	if err != nil {
		t.Fatalf("create child: %v", err)
	}
	if err := store.SetMetadata(child.ID, planning.MetaParentEpic, epic.ID); err != nil {
		t.Fatalf("link child: %v", err)
	}

	got = srv.livePlanning(stale)
	if got.PendingDecompose != 0 {
		t.Errorf("after decompose: PendingDecompose = %d, want 0 (the store cleared it)", got.PendingDecompose)
	}
	if got.ActivePlans != 1 || got.Decomposing != 1 {
		t.Errorf("after decompose: ActivePlans = %d, Decomposing = %d, want 1 and 1", got.ActivePlans, got.Decomposing)
	}
	if stale.PendingDecompose != 1 {
		t.Fatal("the test's premise changed: the stale snapshot no longer disagrees")
	}
}

func mustBead(t *testing.T, store *beads.Store, id string) *beads.Bead {
	t.Helper()
	b, err := store.Get(id)
	if err != nil {
		t.Fatalf("get %s: %v", id, err)
	}
	return b
}
