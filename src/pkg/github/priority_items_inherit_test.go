package github

import (
	"reflect"
	"testing"
)

// hivecommons/hive#26447: a pull request takes the priority reasons of the
// open issues it closes. The classifier is handed those reasons as an index
// keyed by PriorityItemKey and adds them to the pull request's own.

func TestPriorityItemsMergeReasonsKeepsWireOrder(t *testing.T) {
	got := MergePriorityReasons([]string{PriorityReasonHighPriority}, []string{PriorityReasonHighPriority, PriorityReasonStarred})
	if want := []string{PriorityReasonStarred, PriorityReasonHighPriority}; !reflect.DeepEqual(got, want) {
		t.Fatalf("MergePriorityReasons = %v, want %v", got, want)
	}
	if got, want := MergePriorityReasons(nil, []string{PriorityReasonEndUser}), []string{PriorityReasonEndUser}; !reflect.DeepEqual(got, want) {
		t.Fatalf("one side empty: MergePriorityReasons = %v, want %v", got, want)
	}
	if got := MergePriorityReasons(nil, nil); got != nil {
		t.Fatalf("no reason on either side must stay nil, got %v", got)
	}
	if got := MergePriorityReasons([]string{"not-a-reason"}, nil); got != nil {
		t.Fatalf("a name that is not a reason must be dropped, got %v", got)
	}
}

func TestPriorityItemsInheritedReasonsJoinThePullRequestsOwn(t *testing.T) {
	base := NewPriorityItemClassifier(priorityItemsAllOn(), []string{"myorg/repo#30"})
	index := map[string][]string{
		"myorg/repo#30": {PriorityReasonEndUser},
		"myorg/repo#31": {PriorityReasonHighPriority, PriorityReasonStarred},
	}
	c := base.WithInherited(index)

	// #30 is starred itself and closes an end-user issue: both, in wire order.
	if got, want := c.Reasons(30, nil, false, "repo", "myorg/repo"), []string{PriorityReasonStarred, PriorityReasonEndUser}; !reflect.DeepEqual(got, want) {
		t.Fatalf("own and inherited reasons = %v, want %v", got, want)
	}
	// #31 has no mark of its own; the repository is matched without regard to case.
	if got, want := c.Reasons(31, []string{"kind/bug"}, false, "MyOrg/Repo"), []string{PriorityReasonStarred, PriorityReasonHighPriority}; !reflect.DeepEqual(got, want) {
		t.Fatalf("inherited reasons = %v, want %v", got, want)
	}
	if got := c.Reasons(32, nil, false, "myorg/repo"); got != nil {
		t.Fatalf("a pull request the index does not name must have no reason, got %v", got)
	}
	if got := c.Reasons(31, nil, false, "third/repo"); got != nil {
		t.Fatalf("the same number in another repository must not inherit, got %v", got)
	}
	if got := base.Reasons(31, nil, false, "myorg/repo"); got != nil {
		t.Fatalf("WithInherited must not change the classifier it was called on, got %v", got)
	}

	var none *PriorityItemClassifier
	if got := none.WithInherited(index); got != nil {
		t.Fatalf("a nil classifier must stay nil, got %v", got)
	}
	off := priorityItemsAllOn()
	off.Enabled = false
	if got := NewPriorityItemClassifier(off, nil).WithInherited(index).Reasons(31, nil, false, "myorg/repo"); got != nil {
		t.Fatalf("a disabled policy must mark nothing, got %v", got)
	}
}
