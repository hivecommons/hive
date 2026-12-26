package github

import (
	"context"
	"reflect"
	"testing"
)

// A suggestion that is already on the pull request, word for word, writes
// nothing. It must not be reported as a comment, and it must not use up the
// per-pass cap: with the cap spent on old suggestions, a new duplicate is
// never told.
func TestSweepDuplicatePRs_UnchangedCommentDoesNotUseTheCap(t *testing.T) {
	resetDupCache()
	prs := dupThreePRs()
	srv, rec := newDupSweepServer(t, "ublue-os", "utah-packages", prs)
	c := newTestClient(t, srv, "ublue-os", []string{"ublue-os/utah-packages"})
	if _, err := c.SweepDuplicatePRs(context.Background(), DuplicateSweepOptions{PostComments: true}); err != nil {
		t.Fatalf("first sweep: %v", err)
	}
	rec.mu.Lock()
	onFirst := rec.posted[114][0]
	rec.mu.Unlock()

	// Next pass: #114 still carries its suggestion, #121 has none yet.
	for i := range prs {
		if prs[i].Number == 114 {
			prs[i].Comments = []dupWireComment{{ID: 55, Body: onFirst, User: map[string]any{"login": "hive[bot]"}}}
		}
	}
	resetDupCache()
	srv2, rec2 := newDupSweepServer(t, "ublue-os", "utah-packages", prs)
	c2 := newTestClient(t, srv2, "ublue-os", []string{"ublue-os/utah-packages"})
	result, err := c2.SweepDuplicatePRs(context.Background(), DuplicateSweepOptions{PostComments: true, MaxComments: 1})
	if err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	rec2.mu.Lock()
	defer rec2.mu.Unlock()
	if got := len(rec2.posted[121]); got != 1 {
		t.Errorf("second sweep posted %d comments on #121, want 1: the unchanged comment on #114 used up the cap", got)
	}
	if got := result.Clusters[0].Commented; !reflect.DeepEqual(got, []int{121}) {
		t.Errorf("second sweep reported comments on %v, want [121]", got)
	}
}
