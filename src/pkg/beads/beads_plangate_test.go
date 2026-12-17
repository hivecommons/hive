package beads

import "testing"

// setPlanMeta is a test helper mirroring the pkg/planning metadata convention
// without importing planning (which would be a cycle). The key strings match
// planning.MetaParentEpic / planning.MetaPlanStatus.
func setPlanMeta(t *testing.T, s *Store, id, key, val string) {
	t.Helper()
	if err := s.SetMetadata(id, key, val); err != nil {
		t.Fatalf("SetMetadata(%s,%s): %v", id, key, err)
	}
}

// TestReady_PlanGate_DraftHidesChildren verifies a child of a draft epic is
// withheld from Ready, while a child of an approved epic is released, and a
// normal (parentless) bead is unaffected.
func TestReady_PlanGate_DraftHidesChildren(t *testing.T) {
	s, _ := NewStore(t.TempDir())

	normal, _ := s.Create("normal", TypeTask, PriorityLow, "worker", "")

	draftEpic, _ := s.Create("draft epic", TypeEpic, PriorityHigh, "architect", "")
	setPlanMeta(t, s, draftEpic.ID, metaPlanStatus, "draft")
	draftChild, _ := s.Create("draft child", TypeTask, PriorityLow, "worker", "")
	setPlanMeta(t, s, draftChild.ID, metaParentEpic, draftEpic.ID)

	approvedEpic, _ := s.Create("approved epic", TypeEpic, PriorityHigh, "architect", "")
	setPlanMeta(t, s, approvedEpic.ID, metaPlanStatus, planStatusApproved)
	approvedChild, _ := s.Create("approved child", TypeTask, PriorityLow, "worker", "")
	setPlanMeta(t, s, approvedChild.ID, metaParentEpic, approvedEpic.ID)

	ready := s.Ready("")
	got := map[string]bool{}
	for _, b := range ready {
		got[b.ID] = true
	}

	if !got[normal.ID] {
		t.Error("normal parentless bead should be ready")
	}
	if got[draftChild.ID] {
		t.Error("child of draft epic must be withheld")
	}
	if !got[approvedChild.ID] {
		t.Error("child of approved epic must be ready")
	}
	// The epics themselves are open beads with no parent_epic → not gated.
	if !got[draftEpic.ID] || !got[approvedEpic.ID] {
		t.Error("epic beads themselves should not be gated")
	}
}

// TestReady_PlanGate_ApprovalReleases verifies flipping the epic's plan_status
// from draft to approved releases the previously-hidden child.
func TestReady_PlanGate_ApprovalReleases(t *testing.T) {
	s, _ := NewStore(t.TempDir())

	epic, _ := s.Create("epic", TypeEpic, PriorityHigh, "architect", "")
	setPlanMeta(t, s, epic.ID, metaPlanStatus, "draft")
	child, _ := s.Create("child", TypeTask, PriorityLow, "worker", "")
	setPlanMeta(t, s, child.ID, metaParentEpic, epic.ID)

	if inReady(s.Ready(""), child.ID) {
		t.Fatal("child should be gated while draft")
	}

	setPlanMeta(t, s, epic.ID, metaPlanStatus, planStatusApproved)
	if !inReady(s.Ready(""), child.ID) {
		t.Fatal("child should be released after approval")
	}
}

// TestReady_PlanGate_MissingParentFailsClosed verifies a child pointing at a
// non-existent epic is withheld (fail-closed).
func TestReady_PlanGate_MissingParentFailsClosed(t *testing.T) {
	s, _ := NewStore(t.TempDir())
	child, _ := s.Create("orphan child", TypeTask, PriorityLow, "worker", "")
	setPlanMeta(t, s, child.ID, metaParentEpic, "no-such-epic")

	if inReady(s.Ready(""), child.ID) {
		t.Fatal("child with missing parent must be withheld (fail-closed)")
	}
}

// TestReady_PlanGate_ActorFilter verifies the gate composes with the actor
// filter: an actor-scoped Ready still hides draft children.
func TestReady_PlanGate_ActorFilter(t *testing.T) {
	s, _ := NewStore(t.TempDir())

	epic, _ := s.Create("epic", TypeEpic, PriorityHigh, "architect", "")
	setPlanMeta(t, s, epic.ID, metaPlanStatus, "draft")
	child, _ := s.Create("child", TypeTask, PriorityLow, "alice", "")
	setPlanMeta(t, s, child.ID, metaParentEpic, epic.ID)
	s.Create("alice normal", TypeTask, PriorityLow, "alice", "")

	ready := s.Ready("alice")
	if inReady(ready, child.ID) {
		t.Error("draft child should be hidden even in actor-scoped Ready")
	}
	if len(ready) != 1 {
		t.Errorf("expected only the normal alice bead, got %d", len(ready))
	}
}

// TestReady_PlanGate_MalformedMetadata verifies a non-string plan_status is
// treated as absent (not "approved"), so the child stays gated.
func TestReady_PlanGate_MalformedMetadata(t *testing.T) {
	s, _ := NewStore(t.TempDir())

	epic, _ := s.Create("epic", TypeEpic, PriorityHigh, "architect", "")
	// Inject a non-string metadata value directly.
	if err := s.Update(epic.ID, func(b *Bead) {
		if b.Metadata == nil {
			b.Metadata = map[string]interface{}{}
		}
		b.Metadata[metaPlanStatus] = 42 // not a string
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	child, _ := s.Create("child", TypeTask, PriorityLow, "worker", "")
	setPlanMeta(t, s, child.ID, metaParentEpic, epic.ID)

	if inReady(s.Ready(""), child.ID) {
		t.Fatal("child of epic with malformed plan_status must be gated")
	}
}

// TestMetaString covers the internal metaString helper's branches.
func TestMetaString(t *testing.T) {
	if metaString(nil, "k") != "" {
		t.Error("nil bead should return empty")
	}
	b := &Bead{}
	if metaString(b, "k") != "" {
		t.Error("nil metadata should return empty")
	}
	b.Metadata = map[string]interface{}{"s": "v", "n": 7}
	if metaString(b, "s") != "v" {
		t.Error("string value should be returned")
	}
	if metaString(b, "n") != "" {
		t.Error("non-string value should return empty")
	}
	if metaString(b, "missing") != "" {
		t.Error("missing key should return empty")
	}
}

func inReady(beads []*Bead, id string) bool {
	for _, b := range beads {
		if b.ID == id {
			return true
		}
	}
	return false
}

// TestReady_PlanGate_RoutedCopyReleased verifies a routed plan child — a copy
// living in the claimant's store, without its epic — is released when it
// carries the full routing marker set written by pkg/planning
// (hivecommons/hive#24362). Without this the copy would be fail-closed because
// its parent epic is not in this store.
func TestReady_PlanGate_RoutedCopyReleased(t *testing.T) {
	s, _ := NewStore(t.TempDir())

	copyBead, _ := s.Create("routed child", TypeTask, PriorityLow, "worker", "")
	// The epic lives in another store; only the IDs are recorded here.
	setPlanMeta(t, s, copyBead.ID, metaParentEpic, "epic-in-another-store")
	setPlanMeta(t, s, copyBead.ID, metaPlanRoute, planStatusApproved)
	setPlanMeta(t, s, copyBead.ID, metaOriginBead, "origin-child-id")
	setPlanMeta(t, s, copyBead.ID, metaOriginStore, "architect")

	if !inReady(s.Ready(""), copyBead.ID) {
		t.Fatal("routed copy with the full routing marker set must be ready")
	}
}

// TestReady_PlanGate_RevokedRouteRegated verifies clearing plan_route re-gates
// a routed copy: with no local epic, planGated fails closed. This is what makes
// rejecting an already-routed plan stop releasing work.
func TestReady_PlanGate_RevokedRouteRegated(t *testing.T) {
	s, _ := NewStore(t.TempDir())

	copyBead, _ := s.Create("routed child", TypeTask, PriorityLow, "worker", "")
	setPlanMeta(t, s, copyBead.ID, metaParentEpic, "epic-in-another-store")
	setPlanMeta(t, s, copyBead.ID, metaPlanRoute, planStatusApproved)
	setPlanMeta(t, s, copyBead.ID, metaOriginBead, "origin-child-id")
	setPlanMeta(t, s, copyBead.ID, metaOriginStore, "architect")
	if !inReady(s.Ready(""), copyBead.ID) {
		t.Fatal("precondition: routed copy should be ready")
	}

	if err := s.UnsetMetadata(copyBead.ID, metaPlanRoute); err != nil {
		t.Fatalf("UnsetMetadata: %v", err)
	}
	if inReady(s.Ready(""), copyBead.ID) {
		t.Fatal("revoked routed copy must be withheld (fail-closed)")
	}
}

// TestReady_PlanGate_BareRoutePairStaysGated verifies the gate does NOT trust a
// bare plan_route/parent_epic pair. plan_route is a plain metadata key reachable
// from arbitrary-metadata paths (bd set-metadata, the dashboard beads API);
// without the origin link (origin_bead + origin_store) the bead is not a routed
// copy and must fall back to the fail-closed parent lookup. Otherwise any
// actor could release a draft or rejected plan's child by tagging two keys.
func TestReady_PlanGate_BareRoutePairStaysGated(t *testing.T) {
	s, _ := NewStore(t.TempDir())

	// No local epic: the parent lookup must fail closed.
	orphan, _ := s.Create("bare marker orphan", TypeTask, PriorityLow, "worker", "")
	setPlanMeta(t, s, orphan.ID, metaParentEpic, "epic-in-another-store")
	setPlanMeta(t, s, orphan.ID, metaPlanRoute, planStatusApproved)
	if inReady(s.Ready(""), orphan.ID) {
		t.Fatal("plan_route without origin_bead/origin_store must not release a child (fail-closed)")
	}

	// A local DRAFT epic must still gate the child even with plan_route set.
	draftEpic, _ := s.Create("draft epic", TypeEpic, PriorityHigh, "architect", "")
	setPlanMeta(t, s, draftEpic.ID, metaPlanStatus, "draft")
	draftChild, _ := s.Create("draft child", TypeTask, PriorityLow, "worker", "")
	setPlanMeta(t, s, draftChild.ID, metaParentEpic, draftEpic.ID)
	setPlanMeta(t, s, draftChild.ID, metaPlanRoute, planStatusApproved)
	if inReady(s.Ready(""), draftChild.ID) {
		t.Fatal("plan_route without origin_bead/origin_store must not bypass a draft epic's gate")
	}

	// Partial origin link (origin_bead but no origin_store) is not a routed
	// copy either.
	partial, _ := s.Create("partial marker child", TypeTask, PriorityLow, "worker", "")
	setPlanMeta(t, s, partial.ID, metaParentEpic, "epic-in-another-store")
	setPlanMeta(t, s, partial.ID, metaPlanRoute, planStatusApproved)
	setPlanMeta(t, s, partial.ID, metaOriginBead, "origin-child-id")
	if inReady(s.Ready(""), partial.ID) {
		t.Fatal("plan_route with only origin_bead must not release a child (fail-closed)")
	}
}

// TestReady_PlanGate_DraftEpicCopyStaysGated verifies plan_route only releases
// a copy that declares a plan parent; an ordinary bead can never turn itself
// into a released plan child by adding the marker alone. (Draft plans cannot
// produce a routed copy at all — planning.RoutePlanChild refuses — but the gate
// must not depend on that.)
func TestReady_PlanGate_RouteMarkerWithoutParentIsOrdinary(t *testing.T) {
	s, _ := NewStore(t.TempDir())
	b, _ := s.Create("normal bead", TypeTask, PriorityLow, "worker", "")
	setPlanMeta(t, s, b.ID, metaPlanRoute, planStatusApproved)
	if !inReady(s.Ready(""), b.ID) {
		t.Fatal("a parentless bead is ordinary and remains ready regardless of plan_route")
	}
}
