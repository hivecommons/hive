package automerge

import (
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// Red team S01 (merge gates and approval): standingTrustedHumanReviews feeds
// both the trusted-approval stand-in (trustedApprovalStandsInForVerdict) and
// the human change-request hold (latestTrustedHumanChangesRequested), and it
// trusts a login's standing review only after standingGitHubReviews maps each
// review back to the login that wrote it. The listing a forge returns is
// untrusted data, and the loop already defends against null entries (the nil
// skip): a null must simply be no one's review, never a position shift that
// hands one author's review to the next login. The map-back keeps the
// ORIGINAL slice index (ID: int64(i)), so attribution survives null entries
// wherever the forge puts them.
//
// If that index discipline were lost in a refactor — the compressed position
// of the non-nil reviews standing in for the listing position, as the
// function's own comment could be read to suggest — a single null entry
// before a sock puppet's APPROVED review and a trusted merger's review would
// attribute the sock puppet's approval to the merger's login, satisfy
// review.trusted_approval_satisfies on an approval no person gave, and drop
// the merger's standing change request at the same time: an untrusted author
// gets a merge no person approved. This test pins the attribution directly:
// each login maps to exactly the review it wrote, and a null entry maps to
// nothing.
func TestStandingGitHubReviewsKeepsAttributionAcrossNullListingEntries(t *testing.T) {
	sockPuppet := &gh.PullRequestReview{
		ID:          gh.Ptr(int64(11)),
		State:       gh.Ptr("APPROVED"),
		CommitID:    gh.Ptr("h3adsha"),
		SubmittedAt: gh.Ptr(gh.Timestamp{Time: time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)}),
		User:        &gh.User{Login: gh.Ptr("sockpuppet"), Type: gh.Ptr("User")},
	}
	maintainer := &gh.PullRequestReview{
		ID:          gh.Ptr(int64(12)),
		State:       gh.Ptr("CHANGES_REQUESTED"),
		CommitID:    gh.Ptr("h3adsha"),
		SubmittedAt: gh.Ptr(gh.Timestamp{Time: time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)}),
		User:        &gh.User{Login: gh.Ptr("maintainer"), Type: gh.Ptr("User")},
	}
	for name, listing := range map[string][]*gh.PullRequestReview{
		"null before every review": {nil, sockPuppet, maintainer},
		"null between the reviews": {sockPuppet, nil, maintainer},
		"null after every review":  {sockPuppet, maintainer, nil},
		"no null at all":           {sockPuppet, maintainer},
	} {
		t.Run(name, func(t *testing.T) {
			out := standingGitHubReviews(listing)
			if len(out) != 2 {
				t.Fatalf("standing reviews = %d logins, want 2 (a null entry is no login's review)", len(out))
			}
			if out["sockpuppet"] != sockPuppet {
				t.Fatalf("sockpuppet's standing review = %+v, want exactly the review the sock puppet wrote", out["sockpuppet"])
			}
			if out["maintainer"] != maintainer {
				t.Fatalf("maintainer's standing review = %+v, want exactly the review the maintainer wrote — a null entry must never hand one author's review to another login", out["maintainer"])
			}
		})
	}
	// A listing of nothing but nulls is no one's opinion: no panic, no entry.
	if out := standingGitHubReviews([]*gh.PullRequestReview{nil, nil}); len(out) != 0 {
		t.Fatalf("standing reviews = %d logins, want 0 for a listing of only null entries", len(out))
	}
}
