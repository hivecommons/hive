package planning

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/beads"
)

// Tests for the plan-child routing primitives (hivecommons/hive#24362): an
// approved plan's agent_suitable child must become claimable in the target
// agent's own store, be idempotent, and re-gate when its plan is rejected.

func findChildByRef(t *testing.T, store *beads.Store, epicID, ref string) *beads.Bead {
	t.Helper()
	for _, b := range store.List(beads.ListFilter{}) {
		if b.Meta(MetaParentEpic) == epicID && b.Meta(MetaPlanRef) == ref {
			return b
		}
	}
	t.Fatalf("no child with ref %s under epic %s", ref, epicID)
	return nil
}

func TestRoutePlanChild_MakesChildClaimableInTargetStore(t *testing.T) {
	origin := newStore(t)
	target := newStore(t)
	epic, _ := decomposeEpic(t, origin, "approved epic", Options{})
	if err := ApprovePlan(origin, epic.ID); err != nil {
		t.Fatalf("ApprovePlan: %v", err)
	}
	child := findChildByRef(t, origin, epic.ID, "T1")

	now := time.Now().UTC()
	copyBead, err := RoutePlanChild(origin, epic.ID, child, target, "quality", "architect", now)
	if err != nil {
		t.Fatalf("RoutePlanChild: %v", err)
	}

	// The copy lives in the target store with the routing link.
	got, err := target.Get(copyBead.ID)
	if err != nil {
		t.Fatalf("target.Get(copy): %v", err)
	}
	if got.Meta(MetaOriginBead) != child.ID || got.Meta(MetaPlanRoute) != PlanStatusApproved {
		t.Fatalf("copy missing routing metadata: %+v", got.Metadata)
	}
	if got.Meta(MetaParentEpic) != epic.ID {
		t.Fatalf("copy parent_epic = %q, want %q", got.Meta(MetaParentEpic), epic.ID)
	}
	if got.Actor != "quality" {
		t.Fatalf("copy actor = %q, want quality", got.Actor)
	}

	// A target-scoped Ready — exactly what `bd ready --actor quality` calls —
	// must return the copy without any local epic.
	ready := target.Ready("quality")
	if !inSlice(ready, copyBead.ID) {
		t.Fatal("routed copy not ready in target store (bd ready --actor quality would miss it)")
	}

	// The origin child is marked routed so it is never routed twice.
	originChild, _ := origin.Get(child.ID)
	if originChild.Meta(MetaRoutedTo) != "quality" || originChild.Meta(MetaRoutedBead) != copyBead.ID {
		t.Fatalf("origin child not marked routed: %+v", originChild.Metadata)
	}
}

func TestRoutePlanChild_RefusesDraftPlan(t *testing.T) {
	origin := newStore(t)
	target := newStore(t)
	epic, _ := decomposeEpic(t, origin, "draft epic", Options{}) // draft by default
	child := findChildByRef(t, origin, epic.ID, "T1")

	if _, err := RoutePlanChild(origin, epic.ID, child, target, "quality", "architect", time.Now()); err == nil {
		t.Fatal("routing a draft plan child must fail: draft plans never release work")
	}
	if target.Count() != 0 {
		t.Fatalf("target store must stay empty, got %d beads", target.Count())
	}
}

func TestRoutePlanChild_Idempotent(t *testing.T) {
	origin := newStore(t)
	target := newStore(t)
	epic, _ := decomposeEpic(t, origin, "approved epic", Options{})
	if err := ApprovePlan(origin, epic.ID); err != nil {
		t.Fatalf("ApprovePlan: %v", err)
	}
	child := findChildByRef(t, origin, epic.ID, "T1")

	first, err := RoutePlanChild(origin, epic.ID, child, target, "quality", "architect", time.Now())
	if err != nil {
		t.Fatalf("first route: %v", err)
	}
	second, err := RoutePlanChild(origin, epic.ID, child, target, "quality", "architect", time.Now())
	if err != nil {
		t.Fatalf("second route should return the existing copy, got error: %v", err)
	}
	if second.ID != first.ID {
		t.Fatalf("re-route created a second copy: %s vs %s", first.ID, second.ID)
	}
	if target.Count() != 1 {
		t.Fatalf("target store should hold exactly one copy, got %d", target.Count())
	}
}

func TestRoutePlanChild_DependenciesRespected(t *testing.T) {
	origin := newStore(t)
	target := newStore(t)
	epic, _ := decomposeEpic(t, origin, "approved epic", Options{})
	if err := ApprovePlan(origin, epic.ID); err != nil {
		t.Fatalf("ApprovePlan: %v", err)
	}

	// T3 depends on T1, which is still open: it is not Ready, so the sweep
	// (which draws from Ready("")) never offers it for routing.
	for _, b := range origin.Ready("") {
		if b.Meta(MetaPlanRef) == "T3" {
			t.Fatal("T3 must not be ready while T1 is open")
		}
	}

	t1 := findChildByRef(t, origin, epic.ID, "T1")
	if err := origin.Close(t1.ID); err != nil {
		t.Fatalf("Close T1: %v", err)
	}
	var readyT3 *beads.Bead
	for _, b := range origin.Ready("") {
		if b.Meta(MetaPlanRef) == "T3" {
			readyT3 = b
		}
	}
	if readyT3 == nil {
		t.Fatal("T3 must become ready once T1 closes")
	}
	if _, err := RoutePlanChild(origin, epic.ID, readyT3, target, "quality", "architect", time.Now()); err != nil {
		t.Fatalf("route T3 after dependency closed: %v", err)
	}
}

func TestRevokeRoutedChild_RegatesCopy(t *testing.T) {
	origin := newStore(t)
	target := newStore(t)
	epic, _ := decomposeEpic(t, origin, "approved epic", Options{})
	if err := ApprovePlan(origin, epic.ID); err != nil {
		t.Fatalf("ApprovePlan: %v", err)
	}
	child := findChildByRef(t, origin, epic.ID, "T1")
	copyBead, err := RoutePlanChild(origin, epic.ID, child, target, "quality", "architect", time.Now())
	if err != nil {
		t.Fatalf("RoutePlanChild: %v", err)
	}
	if !inSlice(target.Ready("quality"), copyBead.ID) {
		t.Fatal("precondition: copy should be ready")
	}

	revoked, err := RevokeRoutedChild(target, copyBead.ID)
	if err != nil {
		t.Fatalf("RevokeRoutedChild: %v", err)
	}
	if !revoked {
		t.Fatal("RevokeRoutedChild should report a change")
	}
	if inSlice(target.Ready("quality"), copyBead.ID) {
		t.Fatal("revoked copy must no longer be ready")
	}
	revoked, err = RevokeRoutedChild(target, copyBead.ID)
	if err != nil || revoked {
		t.Fatalf("second revoke must be a no-op, got revoked=%v err=%v", revoked, err)
	}
}

func TestListPlans_AggregatesRoutedChildrenWithoutDoubleCounting(t *testing.T) {
	origin := newStore(t)
	target := newStore(t)
	epic, res := decomposeEpic(t, origin, "cross-store plan", Options{})
	if err := ApprovePlan(origin, epic.ID); err != nil {
		t.Fatalf("ApprovePlan: %v", err)
	}
	child := findChildByRef(t, origin, epic.ID, "T1")
	copyBead, err := RoutePlanChild(origin, epic.ID, child, target, "quality", "architect", time.Now())
	if err != nil {
		t.Fatalf("RoutePlanChild: %v", err)
	}

	stores := map[string]*beads.Store{"architect": origin, "quality": target}
	plans := ListPlans(stores)
	if len(plans) != 1 {
		t.Fatalf("want exactly 1 plan (the copy must not look like a plan), got %d: %+v", len(plans), plans)
	}
	p := plans[0]
	if p.ChildrenTotal != len(res.Children) {
		t.Fatalf("total = %d, want %d (routed copy double-counted?)", p.ChildrenTotal, len(res.Children))
	}
	if p.ChildrenOpen != len(res.Children) {
		t.Fatalf("open = %d, want %d (copy still open)", p.ChildrenOpen, len(res.Children))
	}

	// Closing the routed copy must move the plan's progress: the origin child
	// stays open, so this is only visible via the cross-store link.
	if err := target.Close(copyBead.ID); err != nil {
		t.Fatalf("Close copy: %v", err)
	}
	plans = ListPlans(stores)
	if plans[0].ChildrenTotal != len(res.Children) {
		t.Fatalf("total changed after close: %d", plans[0].ChildrenTotal)
	}
	if plans[0].ChildrenOpen != len(res.Children)-1 {
		t.Fatalf("open = %d, want %d after routed copy closed", plans[0].ChildrenOpen, len(res.Children)-1)
	}
}

func inSlice(list []*beads.Bead, id string) bool {
	for _, b := range list {
		if b.ID == id {
			return true
		}
	}
	return false
}

// TestRoutePlanChild_ReRoutesAfterRejectionAndReapproval pins the reject path:
// the sweep revokes and closes an open copy and clears the origin markers, so a
// plan that is rejected and later re-approved routes again rather than staying
// permanently unclaimable.
func TestRoutePlanChild_ReRoutesAfterRejectionAndReapproval(t *testing.T) {
	origin := newStore(t)
	target := newStore(t)
	epic, _ := decomposeEpic(t, origin, "approved epic", Options{})
	if err := ApprovePlan(origin, epic.ID); err != nil {
		t.Fatalf("ApprovePlan: %v", err)
	}
	child := findChildByRef(t, origin, epic.ID, "T1")
	first, err := RoutePlanChild(origin, epic.ID, child, target, "quality", "architect", time.Now())
	if err != nil {
		t.Fatalf("first route: %v", err)
	}

	// What the sweep does on rejection: re-gate, close the open copy, clear the
	// origin markers.
	if err := RejectPlan(origin, epic.ID); err != nil {
		t.Fatalf("RejectPlan: %v", err)
	}
	if _, err := RevokeRoutedChild(target, first.ID); err != nil {
		t.Fatalf("RevokeRoutedChild: %v", err)
	}
	if err := target.Close(first.ID); err != nil {
		t.Fatalf("Close copy: %v", err)
	}
	if err := ClearOriginRouting(origin, child.ID); err != nil {
		t.Fatalf("ClearOriginRouting: %v", err)
	}

	// Re-approval must make the child routable again.
	if err := ApprovePlan(origin, epic.ID); err != nil {
		t.Fatalf("re-ApprovePlan: %v", err)
	}
	second, err := RoutePlanChild(origin, epic.ID, child, target, "quality", "architect", time.Now())
	if err != nil {
		t.Fatalf("re-route after re-approval: %v", err)
	}
	if second.ID == first.ID {
		t.Fatal("re-route reused the revoked copy")
	}
	if !inSlice(target.Ready("quality"), second.ID) {
		t.Fatal("re-routed copy must be claimable")
	}
}

func TestGetPlanTreeAcross_ShowsRoutedCopyProgress(t *testing.T) {
	origin := newStore(t)
	target := newStore(t)
	epic, _ := decomposeEpic(t, origin, "approved epic", Options{})
	if err := ApprovePlan(origin, epic.ID); err != nil {
		t.Fatalf("ApprovePlan: %v", err)
	}
	child := findChildByRef(t, origin, epic.ID, "T1")
	copyBead, err := RoutePlanChild(origin, epic.ID, child, target, "quality", "architect", time.Now())
	if err != nil {
		t.Fatalf("RoutePlanChild: %v", err)
	}

	stores := map[string]*beads.Store{"architect": origin, "quality": target}
	tree, err := GetPlanTreeAcross(stores, epic.ID)
	if err != nil {
		t.Fatalf("GetPlanTreeAcross: %v", err)
	}
	var routed *PlanChild
	for i := range tree.Children {
		if tree.Children[i].ID == child.ID {
			routed = &tree.Children[i]
		}
	}
	if routed == nil {
		t.Fatal("origin child missing from plan tree")
	}
	if routed.RoutedTo != "quality" || routed.RoutedStatus != beads.StatusOpen {
		t.Fatalf("routed view = %+v, want quality/open", routed)
	}

	if err := target.Close(copyBead.ID); err != nil {
		t.Fatalf("Close copy: %v", err)
	}
	tree, err = GetPlanTreeAcross(stores, epic.ID)
	if err != nil {
		t.Fatalf("GetPlanTreeAcross after close: %v", err)
	}
	for i := range tree.Children {
		if tree.Children[i].ID == child.ID && tree.Children[i].RoutedStatus != beads.StatusClosed {
			t.Fatalf("RoutedStatus = %q, want closed", tree.Children[i].RoutedStatus)
		}
	}
}
