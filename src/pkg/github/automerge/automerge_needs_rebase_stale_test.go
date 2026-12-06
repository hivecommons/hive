package automerge

import (
	"testing"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// hivecommons/hive#21903: Prow's needs-rebase label is its verdict on an
// earlier head and lags a rebase push by seconds. A PR whose current head was
// pushed after the label was applied, and which GitHub now reads clean or
// has not computed yet (unknown), must not be returned to its author as
// label:needs-rebase. Unknown defers to the mergeable-unknown wait.
func TestStaleNeedsRebaseLabelOnRebasedHeadIsNotReturned(t *testing.T) {
	c := newPrefilterEngine(t)
	policy := defaultContributorLanePolicy()
	rebased := func(state string) *gh.PullRequest {
		return selfAuthoredListPR(func(pr *gh.PullRequest) {
			pr.User = &gh.User{Login: gh.Ptr("mallory")}
			pr.AuthorAssociation = gh.Ptr("CONTRIBUTOR")
			pr.Labels = append(pr.Labels, &gh.Label{Name: gh.Ptr("needs-rebase")})
			pr.MergeableState = gh.Ptr(state)
		})
	}
	for _, tc := range []struct {
		state        string
		wantConflict string
	}{
		{"clean", ""},
		{"unknown", prstage.StageReasonMergeableUnknown},
	} {
		pr := rebased(tc.state)
		if got := c.prefilterContributorLanePR(pr, policy); got != "" {
			t.Errorf("mergeable_state %s: prefilter = %q, want the stale label ignored", tc.state, got)
		}
		if got := contributorLaneConflictReason(pr); got != tc.wantConflict {
			t.Errorf("mergeable_state %s: conflict reason = %q, want %q", tc.state, got, tc.wantConflict)
		}
	}
	// A head GitHub still reads as conflicting keeps the label's verdict, and
	// so does a list payload, which carries no mergeable_state at all.
	for _, state := range []string{"dirty", ""} {
		pr := rebased(state)
		if got := c.prefilterContributorLanePR(pr, policy); got != "label:needs-rebase" {
			t.Errorf("mergeable_state %q: prefilter = %q, want label:needs-rebase", state, got)
		}
		if got := contributorLaneConflictReason(pr); got != "label:needs-rebase" {
			t.Errorf("mergeable_state %q: conflict reason = %q, want label:needs-rebase", state, got)
		}
	}
}

func TestConflictReasonHoldsAtDispatch(t *testing.T) {
	pr := func(head, state string, labels ...string) *gh.PullRequest {
		p := &gh.PullRequest{Head: &gh.PullRequestBranch{SHA: gh.Ptr(head)}, MergeableState: gh.Ptr(state)}
		for _, l := range labels {
			p.Labels = append(p.Labels, &gh.Label{Name: gh.Ptr(l)})
		}
		return p
	}
	for _, tc := range []struct {
		name    string
		reason  string
		pr      *gh.PullRequest
		holds   bool
		applies bool
	}{
		{"still conflicting", "conflicting", pr("aaa", "dirty"), true, true},
		{"label on a clean rebased head", "label:needs-rebase", pr("aaa", "clean", "needs-rebase"), false, true},
		{"label gone", "label:needs-rebase", pr("aaa", "clean"), false, true},
		{"not-mergeable still dirty", "not-mergeable", pr("aaa", "dirty"), true, true},
		{"not-mergeable still behind", "not-mergeable", pr("aaa", "behind"), true, true},
		{"not-mergeable state unknown", "not-mergeable", pr("aaa", "unknown"), true, true},
		{"not-mergeable cleared", "not-mergeable", pr("aaa", "clean"), false, true},
		{"conflicting state unknown", "conflicting", pr("aaa", "unknown"), true, true},
		{"head moved", "conflicting", pr("bbb", "dirty"), false, true},
		{"not a conflict reason", "check-failing:unit", pr("aaa", "clean"), false, false},
	} {
		holds, applies := ConflictReasonHolds(tc.reason, "aaa", tc.pr)
		if holds != tc.holds || applies != tc.applies {
			t.Errorf("%s: ConflictReasonHolds = (%v, %v), want (%v, %v)", tc.name, holds, applies, tc.holds, tc.applies)
		}
	}
}
