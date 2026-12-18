package dashboard

import (
	"testing"

	"github.com/hivecommons/hive/pkg/claims"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The rule hivecommons/hive#24247 pins, rebuilt from the two timelines in the
// issue: a claim is released only by an explicit /unclaim, by the issue
// closing, or when every covering PR has merged and the issue is no longer
// hive/partially-addressed.
func TestClaimReleaseVerdict_24247Timelines(t *testing.T) {
	merged := ghpkg.IssueClaim{PRNumber: 24131, MergedPR: true, Reference: true, PRState: ghpkg.PRStateMerged}
	mergedClosing := ghpkg.IssueClaim{PRNumber: 24132, MergedPR: true, Closing: true, PRState: ghpkg.PRStateMerged}
	open := ghpkg.IssueClaim{PRNumber: 24201, PRState: ghpkg.PRStateOpen}
	closedUnmerged := ghpkg.IssueClaim{PRNumber: 24202, PRState: ghpkg.PRStateClosed}
	partial := []string{"bug", stagelabels.PartiallyAddressedLabel}

	cases := []struct {
		name      string
		prs       []ghpkg.IssueClaim
		issueOpen bool
		labels    []string
		want      bool
		wantHeld  claimReleaseHeldReason
	}{
		// hivecommons/hive#24114: #24131 merged at 17:02 and the sweep released
		// hanthor's 14:59 claim, but the issue still wore
		// hive/partially-addressed and the Governor half was missing.
		{"24114 partially-addressed issue keeps a live claim", []ghpkg.IssueClaim{merged}, true, partial, false, claimHoldPartiallyAddressed},
		{"a single merged covering PR with no remainder releases", []ghpkg.IssueClaim{mergedClosing}, true, []string{"bug"}, true, ""},
		{"every covering PR merged and no remainder releases", []ghpkg.IssueClaim{mergedClosing, merged}, true, []string{"stage/010-actionable"}, true, ""},
		{"one open covering PR keeps the claim", []ghpkg.IssueClaim{mergedClosing, open}, true, []string{"bug"}, false, claimHoldPRNotMerged},
		// hivecommons/hive#24200: the covering PR record was never merged, so
		// the old "closed or merged" reading released treyburn's claim four
		// minutes in.
		{"closed-unmerged covering PR keeps the claim", []ghpkg.IssueClaim{closedUnmerged}, true, []string{"bug"}, false, claimHoldPRNotMerged},
		{"no covering PR on record keeps the claim", nil, true, []string{"bug"}, false, claimHoldNoCoveringPR},
		{"a closed issue ends the claim", []ghpkg.IssueClaim{merged}, false, partial, true, ""},
		{"a closed issue ends the claim even with no PR on record", nil, false, nil, true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, held := claimReleaseVerdict(tc.prs, tc.issueOpen, tc.labels)
			if got != tc.want || held != tc.wantHeld {
				t.Fatalf("claimReleaseVerdict(%+v, open=%v, %v) = %v/%q, want %v/%q",
					tc.prs, tc.issueOpen, tc.labels, got, held, tc.want, tc.wantHeld)
			}
		})
	}
}

// The sweep end to end on the #24114 shape: a PR-held claim is kept while the
// issue wears hive/partially-addressed, and released once that label is gone.
func TestClaims_SweepKeepsClaimOnPartiallyAddressedIssue_24247(t *testing.T) {
	hub, s, l := claimsHub(t)
	const identity = "c-hanthor#a"
	pr := ghpkg.IssueClaim{Repo: "myorg/repo1", Issue: 24114, PRRepo: "myorg/repo1", PRNumber: 24131,
		PRURL: "https://github.com/myorg/repo1/pull/24131", PRAuthor: "hanthor", MergedPR: true, Reference: true, PRState: ghpkg.PRStateMerged}
	s.deps.IssueClaimed = func(repo string, number int) (ghpkg.IssueClaim, bool) {
		if repo == "myorg/repo1" && number == 24114 {
			return pr, true
		}
		return ghpkg.IssueClaim{}, false
	}
	labels := []string{"stage/010-actionable", stagelabels.PartiallyAddressedLabel}
	open := true
	s.deps.IssueStateLabels = func(repo string, number int) ([]string, bool, bool) {
		if repo == "myorg/repo1" && number == 24114 {
			return labels, open, true
		}
		return nil, false, false
	}
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 24114, Holder: "hanthor", HolderID: identity, Kind: claims.KindContributor, Session: "a"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.HoldForPR(identity, claims.Key("myorg/repo1", 24114), "myorg/repo1", 24131); !ok {
		t.Fatal("could not put the claim into the PR-held shape")
	}

	if n := hub.sweepPRHeldClaims(); n != 0 {
		t.Fatalf("sweep released %d claims on a partially-addressed issue, want 0", n)
	}
	if c, ok := l.Lookup("myorg/repo1", 24114); !ok || c.Holder != "hanthor" {
		t.Fatalf("claim after sweep = %+v ok=%v, want hanthor still holding", c, ok)
	}

	// The remainder shipped: same merged PR, issue no longer partial.
	labels = []string{"stage/010-actionable"}
	if n := hub.sweepPRHeldClaims(); n != 1 {
		t.Fatalf("sweep released %d claims once the remainder shipped, want 1", n)
	}
	if _, ok := l.Lookup("myorg/repo1", 24114); ok {
		t.Fatal("claim survived every covering PR merging with no remainder owed")
	}
}

// An unreadable issue state is not a verdict: the claim is kept (#24247).
func TestClaims_SweepKeepsClaimWhenIssueStateUnknown_24247(t *testing.T) {
	hub, s, l := claimsHub(t)
	const identity = "c-treyburn#a"
	s.deps.IssueClaimed = func(repo string, number int) (ghpkg.IssueClaim, bool) {
		return ghpkg.IssueClaim{Repo: repo, Issue: number, PRNumber: 9, MergedPR: true, PRState: ghpkg.PRStateMerged}, true
	}
	// No IssueStateLabels seam at all: the read is unknown.
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 24200, Holder: "treyburn", HolderID: identity, Kind: claims.KindContributor, Session: "a"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.HoldForPR(identity, claims.Key("myorg/repo1", 24200), "myorg/repo1", 9); !ok {
		t.Fatal("could not put the claim into the PR-held shape")
	}
	if n := hub.sweepPRHeldClaims(); n != 0 {
		t.Fatalf("sweep released %d claims with an unknown issue state, want 0", n)
	}
	if _, ok := l.Lookup("myorg/repo1", 24200); !ok {
		t.Fatal("claim released on an unknown issue state")
	}
}

// A no_work_needed completion is a guess and must not release the claim
// (hivecommons/hive#24200, four minutes after the claim was taken).
func TestClaims_NoWorkNeededCompletionKeepsClaim_24247(t *testing.T) {
	hub, s, l := claimsHub(t)
	const identity = "c-treyburn#a"
	s.deps.IssueClaimed = func(string, int) (ghpkg.IssueClaim, bool) { return ghpkg.IssueClaim{}, false }
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 24200, Holder: "treyburn", HolderID: identity, Kind: claims.KindContributor, Session: "a"}); err != nil {
		t.Fatal(err)
	}
	reason := completionReleaseReason(completionVerdictNoWorkNeeded)
	if reason != "task completed: no_work_needed" {
		t.Fatalf("completion reason = %q; the #24200 timeline's sanitized form is task_completed:_no_work_needed", reason)
	}
	hub.releaseClaimForLease(identity, claims.Key("myorg/repo1", 24200), reason)
	if c, ok := l.Lookup("myorg/repo1", 24200); !ok || c.Holder != "treyburn" {
		t.Fatalf("claim after no_work_needed completion = %+v ok=%v, want treyburn still holding", c, ok)
	}

	// An explicit /unclaim and an ordinary revocation still release.
	hub.releaseClaimForLease(identity, claims.Key("myorg/repo1", 24200), "unclaim")
	if _, ok := l.Lookup("myorg/repo1", 24200); ok {
		t.Fatal("explicit unclaim did not release the claim")
	}
}

// completionKeepsClaim names exactly the no_work_needed guess.
func TestCompletionKeepsClaim(t *testing.T) {
	cases := map[string]bool{
		"task completed: no_work_needed":   true,
		" task completed: no_work_needed ": true,
		"task completed: blocked":          false,
		"task completed: shipped":          false,
		"task completed without a PR":      false,
		"lease revoked":                    false,
		"unclaim":                          false,
	}
	for reason, want := range cases {
		if got := completionKeepsClaim(reason); got != want {
			t.Errorf("completionKeepsClaim(%q) = %v, want %v", reason, got, want)
		}
	}
}
