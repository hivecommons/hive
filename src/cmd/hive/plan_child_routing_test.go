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
