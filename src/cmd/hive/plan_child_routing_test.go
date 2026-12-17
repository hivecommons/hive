package main

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/agentparse"
	cruxconfig "github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/planning"
)

// Tests for the plan-child governor sweep's pure selection seams
// (hivecommons/hive#24362): eligibility (paused / busy / role), origin
// exclusion, capacity, and that only approved, dependency-ready,
// agent-suitable, un-routed children are candidates.

func newRoutingStore(t *testing.T) *beads.Store {
	t.Helper()
	s, err := beads.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	return s
}

func routingEpic(t *testing.T, s *beads.Store, status string) *beads.Bead {
	t.Helper()
	epic, err := s.Create("epic", beads.TypeEpic, beads.PriorityHigh, "architect", "")
	if err != nil {
		t.Fatalf("create epic: %v", err)
	}
	if status != "" {
		if err := s.SetMetadata(epic.ID, planning.MetaPlanStatus, status); err != nil {
			t.Fatalf("set plan_status: %v", err)
		}
	}
	return epic
}

func routingChild(t *testing.T, s *beads.Store, epicID, execution string) *beads.Bead {
	t.Helper()
	child, err := s.Create("child", beads.TypeTask, beads.PriorityMedium, "architect", "")
	if err != nil {
		t.Fatalf("create child: %v", err)
	}
	if err := s.SetMetadata(child.ID, planning.MetaParentEpic, epicID); err != nil {
		t.Fatalf("set parent_epic: %v", err)
	}
	if execution != "" {
		if err := s.SetMetadata(child.ID, planning.MetaExecution, execution); err != nil {
			t.Fatalf("set execution: %v", err)
		}
	}
	return child
}

func TestCountRoutableCandidates_GatesAndDependencies(t *testing.T) {
	t.Run("approved agent-suitable child is routable", func(t *testing.T) {
		s := newRoutingStore(t)
		epic := routingEpic(t, s, planning.PlanStatusApproved)
		routingChild(t, s, epic.ID, agentparse.ExecutionAgentSuitable)
		if got := countRoutableCandidates(map[string]*beads.Store{"architect": s}); got != 1 {
			t.Fatalf("count = %d, want 1", got)
		}
	})

	t.Run("draft plan releases nothing", func(t *testing.T) {
		s := newRoutingStore(t)
		epic := routingEpic(t, s, planning.PlanStatusDraft)
		routingChild(t, s, epic.ID, agentparse.ExecutionAgentSuitable)
		if got := countRoutableCandidates(map[string]*beads.Store{"architect": s}); got != 0 {
			t.Fatalf("draft plan child must not be routable, count = %d", got)
		}
	})

	t.Run("human-required child is not routed", func(t *testing.T) {
		s := newRoutingStore(t)
		epic := routingEpic(t, s, planning.PlanStatusApproved)
		routingChild(t, s, epic.ID, agentparse.ExecutionHumanRequired)
		if got := countRoutableCandidates(map[string]*beads.Store{"architect": s}); got != 0 {
			t.Fatalf("human_required child must not be routed, count = %d", got)
		}
	})

	t.Run("unmet dependency blocks routing", func(t *testing.T) {
		s := newRoutingStore(t)
		epic := routingEpic(t, s, planning.PlanStatusApproved)
		blocker := routingChild(t, s, epic.ID, agentparse.ExecutionHumanRequired)
		dependent := routingChild(t, s, epic.ID, agentparse.ExecutionAgentSuitable)
		if err := s.AddDependency(dependent.ID, blocker.ID); err != nil {
			t.Fatalf("AddDependency: %v", err)
		}
		// Only the blocker is agent-ineligible; the dependent is withheld.
		if got := countRoutableCandidates(map[string]*beads.Store{"architect": s}); got != 0 {
			t.Fatalf("dependency-blocked child must not be routable, count = %d", got)
		}
	})

	t.Run("already routed child is not re-routed", func(t *testing.T) {
		s := newRoutingStore(t)
		epic := routingEpic(t, s, planning.PlanStatusApproved)
		child := routingChild(t, s, epic.ID, agentparse.ExecutionAgentSuitable)
		if err := s.SetMetadata(child.ID, planning.MetaRoutedTo, "quality"); err != nil {
			t.Fatalf("set routed_to: %v", err)
		}
		if got := countRoutableCandidates(map[string]*beads.Store{"architect": s}); got != 0 {
			t.Fatalf("routed child must not be re-routed, count = %d", got)
		}
	})
}

func workerStatus() *crux.Process {
	return &crux.Process{Config: cruxconfig.AgentConfig{BeadRole: "worker"}}
}

func TestPlanRoutingTargets_Eligibility(t *testing.T) {
	stores := map[string]*beads.Store{
		"quality":    newRoutingStore(t),
		"telemetry":  newRoutingStore(t),
		"supervisor": newRoutingStore(t),
		"paused":     newRoutingStore(t),
		"busy":       newRoutingStore(t),
		"nostore":    nil,
	}
	now := time.Now()
	busy := workerStatus()
	busy.State = crux.StateRunning
	busy.LastKick = &now // TurnInFlight: a delivered kick whose turn has not settled
	paused := workerStatus()
	paused.Paused = true
	stopped := workerStatus()
	stopped.OperatorStopped = true
	supervisor := &crux.Process{Config: cruxconfig.AgentConfig{BeadRole: "supervisor"}}

	statuses := map[string]*crux.Process{
		"quality":    workerStatus(),
		"telemetry":  workerStatus(),
		"architect":  workerStatus(), // always excluded (origin store)
		"supervisor": supervisor,
		"paused":     paused,
		"stopped":    stopped,
		"busy":       busy,
		"nostore":    workerStatus(),
	}

	targets := planRoutingTargets(stores, statuses)
	got := map[string]bool{}
	for _, tgt := range targets {
		got[tgt.Agent] = true
	}
	for _, want := range []string{"quality", "telemetry"} {
		if !got[want] {
			t.Errorf("eligible worker %q missing from targets %v", want, got)
		}
	}
	for _, bad := range []string{"architect", "supervisor", "paused", "stopped", "busy", "nostore"} {
		if got[bad] {
			t.Errorf("ineligible agent %q must not be a route target", bad)
		}
	}
}

func TestChooseRoutingTarget_LeastLoadedAndCapacity(t *testing.T) {
	stores := map[string]*beads.Store{"a": newRoutingStore(t), "b": newRoutingStore(t), "origin": newRoutingStore(t)}
	targets := []planRoutingTarget{
		{Agent: "a", Store: stores["a"], Load: 0},
		{Agent: "b", Store: stores["b"], Load: 0},
		{Agent: "origin", Store: stores["origin"], Load: 0},
	}
	// Deterministic tie-break by name, origin excluded.
	if got := chooseRoutingTarget(targets, "origin"); got == nil || got.Agent != "a" {
		t.Fatalf("pick = %v, want a", got)
	}

	// A loaded target loses to an idle one.
	targets[0].Load = 1
	if got := chooseRoutingTarget(targets, "origin"); got == nil || got.Agent != "b" {
		t.Fatalf("pick = %v, want b", got)
	}

	// Every target at capacity -> no route, child stays open.
	targets[1].Load = maxOpenRoutedPerTarget
	if got := chooseRoutingTarget(targets, "origin"); got != nil {
		t.Fatalf("pick = %v, want nil when all targets are at capacity", got)
	}
}

func TestPlanChildRoutingEnvDisabled(t *testing.T) {
	env := func(v string) func(string) string {
		return func(string) string { return v }
	}
	for _, v := range []string{"0", "false", "OFF", " no "} {
		if !planChildRoutingEnvDisabled(env(v)) {
			t.Errorf("%q should disable routing", v)
		}
	}
	for _, v := range []string{"", "1", "true", "on"} {
		if planChildRoutingEnvDisabled(env(v)) {
			t.Errorf("%q should not disable routing", v)
		}
	}
}

// TestPlanRoutingTargets_PausedThenResumedDoesNotReroute covers the resume
// path: a paused target is skipped, a resumed target is eligible again, and the
// already-routed child is never routed a second time — the existing copy is
// simply claimable.
func TestPlanRoutingTargets_PausedThenResumedDoesNotReroute(t *testing.T) {
	origin := newRoutingStore(t)
	quality := newRoutingStore(t)
	epic := routingEpic(t, origin, planning.PlanStatusApproved)
	child := routingChild(t, origin, epic.ID, agentparse.ExecutionAgentSuitable)
	copyBead, err := planning.RoutePlanChild(origin, epic.ID, child, quality, "quality", "architect", time.Now())
	if err != nil {
		t.Fatalf("RoutePlanChild: %v", err)
	}

	stores := map[string]*beads.Store{"architect": origin, "quality": quality}
	paused := workerStatus()
	paused.Paused = true
	if targets := planRoutingTargets(stores, map[string]*crux.Process{"quality": paused}); len(targets) != 0 {
		t.Fatalf("paused target must be skipped, got %v", targets)
	}

	resumed := workerStatus()
	targets := planRoutingTargets(stores, map[string]*crux.Process{"quality": resumed})
	if len(targets) != 1 || targets[0].Agent != "quality" {
		t.Fatalf("resumed worker should be eligible, got %v", targets)
	}
	// No re-route: the origin child is already marked routed.
	if got := countRoutableCandidates(stores); got != 0 {
		t.Fatalf("routed child must not be re-routed, candidates = %d", got)
	}
	// The existing copy is claimable after resume.
	if !containsBead(quality.Ready("quality"), copyBead.ID) {
		t.Fatal("routed copy should still be claimable after the target resumes")
	}
}

func containsBead(list []*beads.Bead, id string) bool {
	for _, b := range list {
		if b.ID == id {
			return true
		}
	}
	return false
}

// quietLogger (shared with the githubauth tests) keeps sweep-pass tests silent.

// TestPropagateRoutedCompletion_ClosesOriginAndUnblocksDependents pins the
// completion pass: a routed copy that finishes in its target store must close
// the ORIGIN child, because dependent steps block on the origin child in the
// origin store — dependencyBlocked never sees the target store. Without the
// pass, the plan stalls after its first wave.
func TestPropagateRoutedCompletion_ClosesOriginAndUnblocksDependents(t *testing.T) {
	origin := newRoutingStore(t)
	quality := newRoutingStore(t)
	epic := routingEpic(t, origin, planning.PlanStatusApproved)
	first := routingChild(t, origin, epic.ID, agentparse.ExecutionAgentSuitable)
	dependent := routingChild(t, origin, epic.ID, agentparse.ExecutionAgentSuitable)
	if err := origin.AddDependency(dependent.ID, first.ID); err != nil {
		t.Fatalf("AddDependency: %v", err)
	}

	copyBead, err := planning.RoutePlanChild(origin, epic.ID, first, quality, "quality", "architect", time.Now())
	if err != nil {
		t.Fatalf("RoutePlanChild: %v", err)
	}

	// While the copy is unfinished, the dependent stays blocked.
	if containsBead(origin.Ready(""), dependent.ID) {
		t.Fatal("dependent must stay blocked while the routed copy is unfinished")
	}

	// The worker finishes the copy in its own store.
	if err := quality.Close(copyBead.ID); err != nil {
		t.Fatalf("Close copy: %v", err)
	}

	stores := map[string]*beads.Store{"architect": origin, "quality": quality}
	propagateRoutedCompletion(stores, nil, quietLogger())

	// The origin child is closed ...
	originChild, err := origin.Get(first.ID)
	if err != nil {
		t.Fatalf("origin.Get: %v", err)
	}
	if originChild.Status != beads.StatusClosed {
		t.Fatalf("origin child status = %q, want closed", originChild.Status)
	}
	// ... its routing markers are kept (a closed child can never be re-routed,
	// and the plan tree reads them to show the routed step's outcome).
	if originChild.Meta(planning.MetaRoutedTo) != "quality" || originChild.Meta(planning.MetaRoutedBead) != copyBead.ID {
		t.Fatalf("origin child must keep its routing markers, got %+v", originChild.Metadata)
	}
	// ... so the dependent step unblocks.
	if !containsBead(origin.Ready(""), dependent.ID) {
		t.Fatal("dependent must become ready once the routed copy's completion is propagated")
	}

	// Idempotent: a second pass changes nothing.
	propagateRoutedCompletion(stores, nil, quietLogger())
	originChild, _ = origin.Get(first.ID)
	if originChild.Status != beads.StatusClosed {
		t.Fatalf("origin child status after second pass = %q, want closed", originChild.Status)
	}
}

// TestRevokeRoutedPlanChildren_ClosesInProgressCopyAndClearsOrigin pins the
// revoke pass: a rejected plan stops work outright — an in-progress copy is
// closed, not left to finish — and once it can no longer be claimed the
// origin's routing markers come off, so a later re-approval can route the step
// again instead of leaving it permanently unclaimable.
func TestRevokeRoutedPlanChildren_ClosesInProgressCopyAndClearsOrigin(t *testing.T) {
	origin := newRoutingStore(t)
	quality := newRoutingStore(t)
	epic := routingEpic(t, origin, planning.PlanStatusApproved)
	child := routingChild(t, origin, epic.ID, agentparse.ExecutionAgentSuitable)
	copyBead, err := planning.RoutePlanChild(origin, epic.ID, child, quality, "quality", "architect", time.Now())
	if err != nil {
		t.Fatalf("RoutePlanChild: %v", err)
	}

	// The worker claims the copy, then the plan is rejected mid-turn.
	if err := quality.Claim(copyBead.ID); err != nil {
		t.Fatalf("Claim copy: %v", err)
	}
	if err := origin.SetMetadata(epic.ID, planning.MetaPlanStatus, planning.PlanStatusDraft); err != nil {
		t.Fatalf("reject plan: %v", err)
	}

	stores := map[string]*beads.Store{"architect": origin, "quality": quality}
	revokeRoutedPlanChildren(stores, nil, quietLogger())

	got, err := quality.Get(copyBead.ID)
	if err != nil {
		t.Fatalf("quality.Get: %v", err)
	}
	if got.Status != beads.StatusClosed {
		t.Fatalf("in-progress copy status = %q, want closed after rejection", got.Status)
	}
	if got.Meta(planning.MetaPlanRoute) != "" {
		t.Fatal("plan_route must be cleared on the revoked copy")
	}
	originChild, err := origin.Get(child.ID)
	if err != nil {
		t.Fatalf("origin.Get: %v", err)
	}
	if originChild.Meta(planning.MetaRoutedTo) != "" || originChild.Meta(planning.MetaRoutedBead) != "" {
		t.Fatalf("origin routing markers must be cleared once the copy is closed, got %+v", originChild.Metadata)
	}

	// A second pass is a harmless no-op (retry safety).
	revokeRoutedPlanChildren(stores, nil, quietLogger())

	// Re-approval makes the step routable again.
	if err := origin.SetMetadata(epic.ID, planning.MetaPlanStatus, planning.PlanStatusApproved); err != nil {
		t.Fatalf("re-approve plan: %v", err)
	}
	if n := countRoutableCandidates(stores); n != 1 {
		t.Fatalf("re-approved step must be routable again, candidates = %d", n)
	}
}

// TestRevokeRoutedPlanChildren_RetriesOpenRevokedCopy pins the selector
// regression: the pass must select routed copies by origin_bead, not by
// plan_route. A copy that was already revoked in an earlier cycle but could not
// be closed (Close failed, or the sweep ran while it was mid-turn) has no
// plan_route left; a plan_route-only selector would skip it forever and the
// origin markers would never come off.
func TestRevokeRoutedPlanChildren_RetriesOpenRevokedCopy(t *testing.T) {
	origin := newRoutingStore(t)
	quality := newRoutingStore(t)
	epic := routingEpic(t, origin, planning.PlanStatusApproved)
	child := routingChild(t, origin, epic.ID, agentparse.ExecutionAgentSuitable)
	copyBead, err := planning.RoutePlanChild(origin, epic.ID, child, quality, "quality", "architect", time.Now())
	if err != nil {
		t.Fatalf("RoutePlanChild: %v", err)
	}

	// An earlier cycle revoked the copy (plan_route gone) but its Close never
	// happened: it is still open, and the origin markers are still set.
	if _, err := planning.RevokeRoutedChild(quality, copyBead.ID); err != nil {
		t.Fatalf("RevokeRoutedChild: %v", err)
	}
	if err := origin.SetMetadata(epic.ID, planning.MetaPlanStatus, planning.PlanStatusDraft); err != nil {
		t.Fatalf("reject plan: %v", err)
	}

	stores := map[string]*beads.Store{"architect": origin, "quality": quality}
	revokeRoutedPlanChildren(stores, nil, quietLogger())

	got, err := quality.Get(copyBead.ID)
	if err != nil {
		t.Fatalf("quality.Get: %v", err)
	}
	if got.Status != beads.StatusClosed {
		t.Fatalf("revoked-but-open copy status = %q, want closed after the retry pass", got.Status)
	}
	originChild, err := origin.Get(child.ID)
	if err != nil {
		t.Fatalf("origin.Get: %v", err)
	}
	if originChild.Meta(planning.MetaRoutedTo) != "" {
		t.Fatal("origin routing markers must be cleared once the retry pass closes the copy")
	}
}

// TestRevokeRoutedPlanChildren_StaleCopyDoesNotUndoReRoute pins the copy-scoped
// marker clear: after a rejection is re-approved and the step re-routed, the OLD
// revoked copy still points at the same origin child, and the retry pass
// revisits it every cycle. An unscoped clear would wipe the NEW routing's
// markers, making the step routable again — and re-routed forever.
func TestRevokeRoutedPlanChildren_StaleCopyDoesNotUndoReRoute(t *testing.T) {
	origin := newRoutingStore(t)
	quality := newRoutingStore(t)
	epic := routingEpic(t, origin, planning.PlanStatusApproved)
	child := routingChild(t, origin, epic.ID, agentparse.ExecutionAgentSuitable)
	first, err := planning.RoutePlanChild(origin, epic.ID, child, quality, "quality", "architect", time.Now())
	if err != nil {
		t.Fatalf("first RoutePlanChild: %v", err)
	}

	// Reject: the pass revokes, closes and clears the origin markers.
	if err := origin.SetMetadata(epic.ID, planning.MetaPlanStatus, planning.PlanStatusDraft); err != nil {
		t.Fatalf("reject plan: %v", err)
	}
	stores := map[string]*beads.Store{"architect": origin, "quality": quality}
	revokeRoutedPlanChildren(stores, nil, quietLogger())
	stale, err := quality.Get(first.ID)
	if err != nil {
		t.Fatalf("quality.Get(first): %v", err)
	}
	if stale.Status != beads.StatusClosed || stale.Meta(planning.MetaPlanRoute) != "" {
		t.Fatalf("precondition: first copy must be revoked and closed, got status=%q plan_route=%q",
			stale.Status, stale.Meta(planning.MetaPlanRoute))
	}

	// Re-approve and route the step again, to a different target.
	if err := origin.SetMetadata(epic.ID, planning.MetaPlanStatus, planning.PlanStatusApproved); err != nil {
		t.Fatalf("re-approve plan: %v", err)
	}
	telemetry := newRoutingStore(t)
	stores["telemetry"] = telemetry
	second, err := planning.RoutePlanChild(origin, epic.ID, child, telemetry, "telemetry", "architect", time.Now())
	if err != nil {
		t.Fatalf("re-route after re-approval: %v", err)
	}

	// The retry pass revisits the old revoked copy in quality's store; it must
	// leave the new routing's markers alone.
	revokeRoutedPlanChildren(stores, nil, quietLogger())
	originChild, err := origin.Get(child.ID)
	if err != nil {
		t.Fatalf("origin.Get: %v", err)
	}
	if originChild.Meta(planning.MetaRoutedTo) != "telemetry" || originChild.Meta(planning.MetaRoutedBead) != second.ID {
		t.Fatalf("stale revoked copy must not clear the re-route's markers, got %+v", originChild.Metadata)
	}
	if n := countRoutableCandidates(stores); n != 0 {
		t.Fatalf("re-routed step must not be offered for routing again, candidates = %d", n)
	}
}
