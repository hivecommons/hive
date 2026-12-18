package planning

import "testing"

// TestFleetReadyReturnsOnlyApprovedAgentSuitableChildren covers the view `bd
// ready` uses to offer architect-store plan children to the rest of the fleet
// (hivecommons/hive#24362).
func TestFleetReadyReturnsOnlyApprovedAgentSuitableChildren(t *testing.T) {
	store := newStore(t)
	epic := mustEpic(t, store, "Build the widget subsystem")
	res, err := DecomposeFromOutput(store, epic, samplePlan, Options{})
	if err != nil {
		t.Fatalf("DecomposeFromOutput: %v", err)
	}
	if got := FleetReady(store, ""); len(got) != 0 {
		t.Fatalf("FleetReady on a draft plan = %d beads; want 0", len(got))
	}
	if err := ApprovePlan(store, epic.ID); err != nil {
		t.Fatalf("ApprovePlan: %v", err)
	}
	got := FleetReady(store, "")
	// samplePlan: T1 agent_suitable (ready), T2 human_required, T3/T4 blocked on T1.
	if len(got) != 1 || got[0].ID != res.Children[0].ID {
		ids := make([]string, len(got))
		for i, b := range got {
			ids[i] = b.ID
		}
		t.Fatalf("FleetReady = %v; want only %s", ids, res.Children[0].ID)
	}
	if FleetReady(nil, "") != nil {
		t.Error("FleetReady(nil) != nil")
	}
}

// TestFleetWritableAndClaimable: only approved agent_suitable children are
// writable, and only the currently ready ones claimable.
func TestFleetWritableAndClaimable(t *testing.T) {
	store := newStore(t)
	epic := mustEpic(t, store, "Build the widget subsystem")
	res, err := DecomposeFromOutput(store, epic, samplePlan, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t1, t2, t3 := res.Children[0].ID, res.Children[1].ID, res.Children[2].ID
	if FleetWritable(store, t1) || FleetClaimable(store, t1) {
		t.Error("draft plan child is writable/claimable")
	}
	if err := ApprovePlan(store, epic.ID); err != nil {
		t.Fatal(err)
	}
	if !FleetWritable(store, t1) || !FleetClaimable(store, t1) {
		t.Error("approved agent_suitable child not writable/claimable")
	}
	if FleetWritable(store, t2) || FleetClaimable(store, t2) {
		t.Error("human_required child is writable/claimable")
	}
	if FleetClaimable(store, t3) {
		t.Error("dependency-blocked child is claimable")
	}
	if FleetWritable(nil, t1) || FleetWritable(store, "nope") {
		t.Error("FleetWritable true for nil store or unknown id")
	}
}
