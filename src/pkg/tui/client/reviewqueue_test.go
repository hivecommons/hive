package client

import "testing"

func TestReviewQueueItemActionPrefersTheMostUrgentSignal(t *testing.T) {
	cases := []struct {
		name string
		item ReviewQueueItem
		want string
	}{
		{"superseded", ReviewQueueItem{Superseded: &ReviewQueueSuperseded{}, Held: true}, "Decide: close as superseded or keep open"},
		{"held", ReviewQueueItem{Held: true}, "Resolve the hold"},
		{"hive held", ReviewQueueItem{Stage: &ReviewQueueStage{WaitingOnHive: true, PastDwell: true}}, "Check the reviewer lane: the hive is holding this PR"},
		{"fixes main", ReviewQueueItem{FixesMain: true}, "Review first: fixes the red default branch"},
		{"unreviewed", ReviewQueueItem{}, "Review: no verdict yet"},
		{"reviewed", ReviewQueueItem{Reviewed: true}, "Review the verdict and merge or send back"},
	}
	for _, c := range cases {
		if got := c.item.Action(); got != c.want {
			t.Errorf("%s: Action() = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestReviewQueueItemWhyFallsBackWhenNoReasons(t *testing.T) {
	if got := (ReviewQueueItem{Reasons: []string{" a ", "", "b"}}).Why(); got != "a; b" {
		t.Errorf("Why() = %q", got)
	}
	if got := (ReviewQueueItem{}).Why(); got != "no ranking reasons recorded" {
		t.Errorf("Why() = %q", got)
	}
}
