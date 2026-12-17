package planning

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/beads"
)

// Guard-path tests for the plan-child routing primitives (hivecommons/hive#24362).
// The happy paths live in routing_test.go; these pin every refusal and no-op
// edge: a routing must never hand a worker store a copy of a child that is not
// an approved, open, agent-suitable step of its epic, and the revoke / complete
// / clear / lookup helpers must degrade to no-ops rather than errors when their
// target is gone or superseded.

// routedFixture decomposes and approves a plan, returning the origin store and
// its epic.
func routedFixture(t *testing.T) (*beads.Store, *beads.Bead) {
	t.Helper()
	origin := newStore(t)
	epic, _ := decomposeEpic(t, origin, "approved epic", Options{})
	if err := ApprovePlan(origin, epic.ID); err != nil {
		t.Fatalf("ApprovePlan: %v", err)
	}
	return origin, epic
}

func TestRoutePlanChild_ArgumentGuards(t *testing.T) {
	origin, epic := routedFixture(t)
	target := newStore(t)
	child := findChildByRef(t, origin, epic.ID, "T1")
	now := time.Now()

	cases := []struct {
		name   string
		origin *beads.Store
		epicID string
		child  *beads.Bead
		target *beads.Store
		want   string
	}{
		{"nil origin", nil, epic.ID, child, target, "non-nil origin"},
		{"nil target", origin, epic.ID, child, nil, "non-nil origin"},
		{"nil child", origin, epic.ID, nil, target, "child bead"},
		{"empty epic id", origin, "", child, target, "epic id"},
		{"missing epic", origin, "no-such-epic", child, target, "not found"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := RoutePlanChild(tc.origin, tc.epicID, tc.child, tc.target, "quality", "architect", now)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want error containing %q, got %v", tc.want, err)
			}
		})
	}
	if target.Count() != 0 {
		t.Fatalf("guard refusals must not create copies, target holds %d beads", target.Count())
	}
}

func TestRoutePlanChild_RefusesNonEpicOrigin(t *testing.T) {
	origin, epic := routedFixture(t)
	target := newStore(t)
	task := mustTask(t, origin, "not an epic")
	child := findChildByRef(t, origin, epic.ID, "T1")

	if _, err := RoutePlanChild(origin, task.ID, child, target, "quality", "architect", time.Now()); err == nil || !strings.Contains(err.Error(), "not an epic") {
		t.Fatalf("want non-epic error, got %v", err)
	}
	if target.Count() != 0 {
		t.Fatalf("refusal must not create a copy, target holds %d beads", target.Count())
	}
}

func TestRoutePlanChild_RefusesForeignChild(t *testing.T) {
	origin, epic := routedFixture(t)
	target := newStore(t)
	// A bead with no parent_epic: not a child of the epic, so it must not be
	// routable under it.
	stray := mustTask(t, origin, "stray task")

	if _, err := RoutePlanChild(origin, epic.ID, stray, target, "quality", "architect", time.Now()); err == nil || !strings.Contains(err.Error(), "not a child of epic") {
		t.Fatalf("want not-a-child error, got %v", err)
	}
	if target.Count() != 0 {
		t.Fatalf("refusal must not create a copy, target holds %d beads", target.Count())
	}
}

func TestRoutePlanChild_RefusesAlreadyRoutedWithoutReachableCopy(t *testing.T) {
	origin, epic := routedFixture(t)
	target := newStore(t)
	child := findChildByRef(t, origin, epic.ID, "T1")

	// Routed-to marker without a routed-bead marker: the retry cannot find the
	// existing copy, so it must refuse rather than double-route.
	if err := origin.SetMetadata(child.ID, MetaRoutedTo, "scanner"); err != nil {
		t.Fatalf("SetMetadata routed_to: %v", err)
	}
	if _, err := RoutePlanChild(origin, epic.ID, child, target, "quality", "architect", time.Now()); err == nil || !strings.Contains(err.Error(), "already routed") {
		t.Fatalf("want already-routed error, got %v", err)
	}

	// Routed-bead marker naming a copy that no longer exists in the target
	// store (it was culled): same refusal.
	if err := origin.SetMetadata(child.ID, MetaRoutedBead, "culled-copy"); err != nil {
		t.Fatalf("SetMetadata routed_bead: %v", err)
	}
	if _, err := RoutePlanChild(origin, epic.ID, child, target, "quality", "architect", time.Now()); err == nil || !strings.Contains(err.Error(), "already routed") {
		t.Fatalf("want already-routed error for missing copy, got %v", err)
	}
	if target.Count() != 0 {
		t.Fatalf("refusals must not create a copy, target holds %d beads", target.Count())
	}
}

func TestRoutePlanChild_RefusesClosedChild(t *testing.T) {
	origin, epic := routedFixture(t)
	target := newStore(t)
	child := findChildByRef(t, origin, epic.ID, "T1")
	if err := origin.Close(child.ID); err != nil {
		t.Fatalf("Close child: %v", err)
	}

	if _, err := RoutePlanChild(origin, epic.ID, child, target, "quality", "architect", time.Now()); err == nil || !strings.Contains(err.Error(), "not open") {
		t.Fatalf("want not-open error, got %v", err)
	}
	if target.Count() != 0 {
		t.Fatalf("refusal must not create a copy, target holds %d beads", target.Count())
	}
}

func TestRoutePlanChild_RefusesHumanRequiredChild(t *testing.T) {
	origin, epic := routedFixture(t)
	target := newStore(t)
	// T2 is human_required in the sample plan: the sweep only routes
	// agent_suitable children, so routing it must fail.
	human := findChildByRef(t, origin, epic.ID, "T2")

	if _, err := RoutePlanChild(origin, epic.ID, human, target, "quality", "architect", time.Now()); err == nil || !strings.Contains(err.Error(), "agent_suitable") {
		t.Fatalf("want execution error, got %v", err)
	}
	if target.Count() != 0 {
		t.Fatalf("refusal must not create a copy, target holds %d beads", target.Count())
	}
}

func TestRollbackRoutedCopy_ClosesPartialCopy(t *testing.T) {
	// Nil target and empty copy id must be survivable no-ops: rollback runs on
	// an error path whose own error is the one that matters.
	rollbackRoutedCopy(nil, "some-copy")
	rollbackRoutedCopy(newStore(t), "")

	store := newStore(t)
	b, err := store.Create("partial copy", beads.TypeTask, beads.PriorityMedium, "quality", "")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	rollbackRoutedCopy(store, b.ID)
	got, err := store.Get(b.ID)
	if err != nil {
		t.Fatalf("Get after rollback: %v", err)
	}
	if got.Status != beads.StatusClosed {
		t.Fatalf("rollback must close the partial copy so it can never be claimed, got %q", got.Status)
	}
}

func TestRevokeRoutedChild_Guards(t *testing.T) {
	if revoked, err := RevokeRoutedChild(nil, "some-copy"); revoked || err != nil {
		t.Fatalf("nil store must be a no-op, got revoked=%v err=%v", revoked, err)
	}
	if revoked, err := RevokeRoutedChild(newStore(t), ""); revoked || err != nil {
		t.Fatalf("empty copy id must be a no-op, got revoked=%v err=%v", revoked, err)
	}
	if _, err := RevokeRoutedChild(newStore(t), "no-such-copy"); err == nil {
		t.Fatal("want error for a copy that does not exist")
	}
}

func TestCompleteRoutedChild_Guards(t *testing.T) {
	origin, epic := routedFixture(t)
	child := findChildByRef(t, origin, epic.ID, "T1")

	if done, err := CompleteRoutedChild(nil, child.ID, "some-copy"); done || err != nil {
		t.Fatalf("nil origin must be a no-op, got done=%v err=%v", done, err)
	}
	if done, err := CompleteRoutedChild(origin, "", "some-copy"); done || err != nil {
		t.Fatalf("empty child id must be a no-op, got done=%v err=%v", done, err)
	}
	// The origin child is gone (the plan was re-decomposed): nothing to
	// propagate, and that is not an error.
	if done, err := CompleteRoutedChild(origin, "no-such-child", "some-copy"); done || err != nil {
		t.Fatalf("missing child must be a no-op, got done=%v err=%v", done, err)
	}

	// A stale copy's completion must not close a child that was re-routed to a
	// newer copy.
	if err := origin.SetMetadata(child.ID, MetaRoutedTo, "quality"); err != nil {
		t.Fatalf("SetMetadata routed_to: %v", err)
	}
	if err := origin.SetMetadata(child.ID, MetaRoutedBead, "newer-copy"); err != nil {
		t.Fatalf("SetMetadata routed_bead: %v", err)
	}
	if done, err := CompleteRoutedChild(origin, child.ID, "stale-copy"); done || err != nil {
		t.Fatalf("stale copy completion must be a no-op, got done=%v err=%v", done, err)
	}
	got, _ := origin.Get(child.ID)
	if got.Status != beads.StatusOpen {
		t.Fatalf("re-routed child must stay open, got %q", got.Status)
	}
}

func TestClearOriginRouting_GuardsAndIdempotence(t *testing.T) {
	origin, epic := routedFixture(t)
	child := findChildByRef(t, origin, epic.ID, "T1")

	if cleared, err := ClearOriginRouting(nil, child.ID, "some-copy"); cleared || err != nil {
		t.Fatalf("nil origin must be a no-op, got cleared=%v err=%v", cleared, err)
	}
	if cleared, err := ClearOriginRouting(origin, "", "some-copy"); cleared || err != nil {
		t.Fatalf("empty child id must be a no-op, got cleared=%v err=%v", cleared, err)
	}
	if cleared, err := ClearOriginRouting(origin, "no-such-child", "some-copy"); cleared || err != nil {
		t.Fatalf("missing child must be a no-op, got cleared=%v err=%v", cleared, err)
	}

	// A stale copy must not clear the markers of a newer routing.
	if err := origin.SetMetadata(child.ID, MetaRoutedTo, "quality"); err != nil {
		t.Fatalf("SetMetadata routed_to: %v", err)
	}
	if err := origin.SetMetadata(child.ID, MetaRoutedBead, "newer-copy"); err != nil {
		t.Fatalf("SetMetadata routed_bead: %v", err)
	}
	if cleared, err := ClearOriginRouting(origin, child.ID, "stale-copy"); cleared || err != nil {
		t.Fatalf("stale copy clear must be a no-op, got cleared=%v err=%v", cleared, err)
	}
	got, _ := origin.Get(child.ID)
	if got.Meta(MetaRoutedTo) != "quality" || got.Meta(MetaRoutedBead) != "newer-copy" {
		t.Fatalf("newer routing markers must survive a stale clear: %+v", got.Metadata)
	}

	// Clearing the live routing removes every marker and reports the change
	// once; a second clear is a no-op.
	cleared, err := ClearOriginRouting(origin, child.ID, "newer-copy")
	if err != nil || !cleared {
		t.Fatalf("live clear should change something, got cleared=%v err=%v", cleared, err)
	}
	got, _ = origin.Get(child.ID)
	for _, key := range []string{MetaRoutedTo, MetaRoutedBead, MetaRoutedAt} {
		if got.Meta(key) != "" {
			t.Fatalf("marker %s survived the clear: %+v", key, got.Metadata)
		}
	}
	if cleared, err := ClearOriginRouting(origin, child.ID, "newer-copy"); cleared || err != nil {
		t.Fatalf("second clear must be a no-op, got cleared=%v err=%v", cleared, err)
	}
}

func TestFindEpicStore(t *testing.T) {
	if s, name := FindEpicStore(map[string]*beads.Store{}, "some-epic"); s != nil || name != "" {
		t.Fatalf("empty store map: want (nil, \"\"), got (%v, %q)", s, name)
	}
	origin, epic := routedFixture(t)
	if s, name := FindEpicStore(map[string]*beads.Store{"a": origin}, ""); s != nil || name != "" {
		t.Fatalf("empty epic id: want (nil, \"\"), got (%v, %q)", s, name)
	}

	empty := newStore(t)
	// A nil store value is skipped; the epic is found in a later-sorted store.
	s, name := FindEpicStore(map[string]*beads.Store{"a": nil, "b": empty, "c": origin}, epic.ID)
	if s != origin || name != "c" {
		t.Fatalf("want (origin, %q), got (%v, %q)", "c", s, name)
	}
	// Not held by any store.
	if s, name := FindEpicStore(map[string]*beads.Store{"b": empty}, epic.ID); s != nil || name != "" {
		t.Fatalf("epic held nowhere: want (nil, \"\"), got (%v, %q)", s, name)
	}
	// A non-epic bead in a store is not a plan epic.
	task := mustTask(t, origin, "plain task")
	if s, name := FindEpicStore(map[string]*beads.Store{"c": origin}, task.ID); s != nil || name != "" {
		t.Fatalf("non-epic bead: want (nil, \"\"), got (%v, %q)", s, name)
	}
}

func TestSortStrings(t *testing.T) {
	got := []string{"quality", "architect", "scanner", "architect"}
	sortStrings(got)
	want := []string{"architect", "architect", "quality", "scanner"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("sorted = %v, want %v", got, want)
		}
	}
}

func TestGetPlanTreeAcross_Guards(t *testing.T) {
	origin, epic := routedFixture(t)

	if _, err := GetPlanTreeAcross(map[string]*beads.Store{}, epic.ID); err == nil {
		t.Fatal("want error when no store holds the epic")
	}
	// A nil store value is skipped while gathering routed-copy statuses.
	tree, err := GetPlanTreeAcross(map[string]*beads.Store{"architect": origin, "ghost": nil}, epic.ID)
	if err != nil {
		t.Fatalf("GetPlanTreeAcross with nil store value: %v", err)
	}
	if len(tree.Children) == 0 {
		t.Fatal("want the plan's children in the tree")
	}
}
