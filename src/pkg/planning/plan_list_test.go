package planning

import (
	"testing"

	"github.com/hivecommons/hive/pkg/beads"
)

// ListPlans is the reader behind GET /api/plans (the dashboard plan view's
// listing, #7537). These tests pin its selection (epics with a plan_status,
// across stores), its ordering (drafts first, queued second, approved last,
// ties by title), and its child counts.

func TestListPlans_SelectionAndCounts(t *testing.T) {
	store := newStore(t)

	// An epic never decomposed (no plan_status) must not appear.
	mustEpic(t, store, "undecomposed epic")
	// A plain task must not appear.
	mustTask(t, store, "not an epic")

	epic, res := decomposeEpic(t, store, "decomposed epic", Options{})
	if len(res.Children) == 0 {
		t.Fatal("decompose produced no children")
	}

	plans := ListPlans(map[string]*beads.Store{"architect": store})
	if len(plans) != 1 {
		t.Fatalf("want 1 plan, got %d: %+v", len(plans), plans)
	}
	p := plans[0]
	if p.EpicID != epic.ID || p.Agent != "architect" || p.PlanStatus != PlanStatusDraft {
		t.Fatalf("unexpected summary: %+v", p)
	}
	if p.ChildrenTotal != len(res.Children) || p.ChildrenOpen != len(res.Children) {
		t.Fatalf("want %d/%d children, got %d/%d", len(res.Children), len(res.Children), p.ChildrenOpen, p.ChildrenTotal)
	}
}

func TestListPlans_OrderingDraftsFirst(t *testing.T) {
	store := newStore(t)

	approved, _ := decomposeEpic(t, store, "b approved epic", Options{})
	if err := ApprovePlan(store, approved.ID); err != nil {
		t.Fatalf("ApprovePlan: %v", err)
	}
	draftB, _ := decomposeEpic(t, store, "b draft epic", Options{})
	draftA, _ := decomposeEpic(t, store, "a draft epic", Options{})

	plans := ListPlans(map[string]*beads.Store{"architect": store})
	if len(plans) != 3 {
		t.Fatalf("want 3 plans, got %d", len(plans))
	}
	// Drafts first (title-sorted within the group), approved last.
	if plans[0].EpicID != draftA.ID || plans[1].EpicID != draftB.ID || plans[2].EpicID != approved.ID {
		t.Fatalf("wrong order: %s, %s, %s", plans[0].EpicTitle, plans[1].EpicTitle, plans[2].EpicTitle)
	}
}

func TestListPlans_NilAndEmptyStores(t *testing.T) {
	if got := ListPlans(nil); len(got) != 0 {
		t.Fatalf("nil stores: want empty, got %+v", got)
	}
	if got := ListPlans(map[string]*beads.Store{"a": nil}); len(got) != 0 {
		t.Fatalf("nil store value: want empty, got %+v", got)
	}
}

func TestPlanStateOf_Buckets(t *testing.T) {
	cases := []struct {
		name string
		p    PlanSummary
		want string
	}{
		{"design revisions exhausted", PlanSummary{DesignStatus: DesignStatusNeedsHuman}, PlanStateDesignStuck},
		{"design awaiting human", PlanSummary{DesignStatus: DesignStatusRequested}, PlanStateDesignReview},
		{"design queued", PlanSummary{DesignStatus: DesignStatusQueued}, PlanStateDesign},
		{"decompose stuck", PlanSummary{DecomposeFailed: true}, PlanStateStuck},
		{"queued for architect", PlanSummary{PendingDecompose: true}, PlanStateQueued},
		{"draft awaiting review", PlanSummary{PlanStatus: PlanStatusDraft}, PlanStateReview},
		{"approved with open children", PlanSummary{PlanStatus: PlanStatusApproved, ChildrenOpen: 2}, PlanStateExecuting},
		{"approved with no open children", PlanSummary{PlanStatus: PlanStatusApproved}, PlanStateDone},
		{"bare epic falls back to queued", PlanSummary{}, PlanStateQueued},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := PlanStateOf(tc.p); got != tc.want {
				t.Fatalf("PlanStateOf(%+v) = %q, want %q", tc.p, got, tc.want)
			}
		})
	}
}

func TestListOrder_Ranks(t *testing.T) {
	cases := []struct {
		name string
		p    PlanSummary
		want int
	}{
		{"design stuck first", PlanSummary{State: PlanStateDesignStuck}, 0},
		{"design review first", PlanSummary{State: PlanStateDesignReview}, 0},
		{"decompose stuck first", PlanSummary{DecomposeFailed: true}, 0},
		{"draft awaiting review first", PlanSummary{PlanStatus: PlanStatusDraft}, 0},
		{"draft still pending decompose is queued", PlanSummary{PlanStatus: PlanStatusDraft, PendingDecompose: true}, 1},
		{"queued for architect second", PlanSummary{PendingDecompose: true}, 1},
		{"approved last", PlanSummary{PlanStatus: PlanStatusApproved}, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := listOrder(tc.p); got != tc.want {
				t.Fatalf("listOrder(%+v) = %d, want %d", tc.p, got, tc.want)
			}
		})
	}
}
