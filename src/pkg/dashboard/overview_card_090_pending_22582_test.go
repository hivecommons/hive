package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#22582: right after a restart the required checks on the
// head read as pending, so the merge classifier writes
// "blocked — CI pending" for a stage-090 PR that GitHub reports blocked with
// no conflict and no failing required check. No 090 rule handled that:
// it is not a conflict or a known red required check (#21753), not an
// unread merge state (#22405), and in an auto-merge-off repo it was not a
// hand merge. All four rows fell through to
// unexplained:stage_090_not_your_turn.

func cardTest22582PendingVerdict() *github.MergeVerdict {
	return &github.MergeVerdict{State: github.MergeVerdictBlocked, Reason: github.MergeReasonBlockedCIPending}
}

// cardTest22582ServerPR is a stage-090 PR in projectbluefin/server, a repo
// whose auto-merge is off: CI pending and GitHub blocked with no other
// cause named.
func cardTest22582ServerPR() github.PullRequest {
	pr := cardPR(763, "alice", "stage/090-ready-for-human-merge")
	pr.Mergeable, pr.MergeableState, pr.CIStatus = github.MergeableNo, "blocked", "pending"
	return pr
}

// (a) auto-merge-off repo: the classifier marks the blocked-on-pending-CI
// verdict a hand merge, so the card is Merge by hand, not No rule matched.
func TestDecidePRCard090BlockedCIPendingAutoMergeOff22582(t *testing.T) {
	pr := cardTest22582ServerPR()
	verdict := cardTest22582PendingVerdict()
	verdict.HandMerge = true
	verdict.Reason = github.MergeReasonBlockedCIPending + "; auto-merge is off for this repo (its auto-merge setting, or the repo's level in force is below ACMM L6) — a person merges it"

	o, got := cardTest22405Card(t, pr, verdict)
	if !o.YourTurn || o.ReasonCode != OwnershipReasonHandMerge {
		t.Fatalf("ownership %+v, want your turn as %s", o, OwnershipReasonHandMerge)
	}
	if got.Key != cardBandHandMerge || got.ReasonCode != "ownership:"+OwnershipReasonHandMerge || got.Group != cardGroupYourTurn {
		t.Fatalf("band %q code %q group %q, want %q ownership:%s", got.Key, got.ReasonCode, got.Group, cardBandHandMerge, OwnershipReasonHandMerge)
	}
	if !strings.Contains(got.Reason, "CI pending") {
		t.Errorf("reason %q does not say CI is pending", got.Reason)
	}
}

// (b) A known red required check still wins over pending CI: the #21753
// rule runs first, so the fork PR is Author to update, not pending.
func TestDecidePRCard090BlockedCIPendingRedRequiredStaysAuthor22582(t *testing.T) {
	pr := cardPR(1304, "newcomer", "stage/090-ready-for-human-merge")
	pr.FromFork = true
	pr.Mergeable, pr.MergeableState, pr.CIStatus = github.MergeableNo, "blocked", "failure"
	pr.FailingChecks = []string{"Canary"}
	pr.Protection = &github.ProtectionFacts{RequiredChecksKnown: true, FailingRequiredChecks: []string{"Canary"}}
	for _, verdict := range []*github.MergeVerdict{
		// The classifier's verdict when it sees the red required check.
		{State: github.MergeVerdictBlocked,
			Reason: "blocked — CI failing: Canary; GitHub also requires: required check \"Canary\" failing"},
		// The verdict observed on the snapshot: the red Canary run and the
		// pending others make the merge verdict read pending, but the
		// snapshot still names Canary as a failing required check.
		cardTest22582PendingVerdict(),
	} {
		o, got := cardTest22405Card(t, pr, verdict)
		if o.YourTurn || o.WaitingElsewhere {
			t.Fatalf("verdict %+v: ownership %+v; the card rule under test is for a PR no ownership rule claims", verdict, o)
		}
		if got.Key != cardBandAuthorUpdate || got.ReasonCode != "stage:090:not_mergeable" {
			t.Fatalf("verdict %+v: band %q code %q, want %q stage:090:not_mergeable", verdict, got.Key, got.ReasonCode, cardBandAuthorUpdate)
		}
		if !strings.Contains(got.Reason, "Canary") {
			t.Errorf("reason %q does not name the red required check", got.Reason)
		}
	}
}

// (c) Otherwise the pending state is a named band, never Unexplained, and
// the unread state stays distinct from it.
func TestDecidePRCard090BlockedCIPendingIsNotUnexplained22582(t *testing.T) {
	pr := cardTest22582ServerPR()

	o, got := cardTest22405Card(t, pr, cardTest22582PendingVerdict())
	if o.YourTurn || o.WaitingElsewhere {
		t.Fatalf("ownership %+v; the card rule under test is for a PR no ownership rule claims", o)
	}
	if got.Key == cardBandUnexplained {
		t.Fatalf("band %q code %q, want a named pending state, not No rule matched", got.Key, got.ReasonCode)
	}
	if got.Key != cardBandTurnOther || got.ReasonCode != "stage:090:ci_pending" || got.Group != cardGroupYourTurn {
		t.Errorf("band %q code %q group %q, want %q stage:090:ci_pending", got.Key, got.ReasonCode, got.Group, cardBandTurnOther)
	}
	if !strings.Contains(got.Reason, "CI is still pending") {
		t.Errorf("reason %q does not say CI is pending", got.Reason)
	}

	// The unread fallback is untouched: no verdict is not a pending verdict.
	if got := decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: pr}, cardTestInputs(nil)); got.ReasonCode != "stage:090:merge_state_unread" {
		t.Errorf("no verdict: code %q, want stage:090:merge_state_unread", got.ReasonCode)
	}
}

// The predicate itself: only the exact blocked-on-pending-CI verdict, not a
// blocked verdict naming a real rule, and not an unread merge state.
func TestMergeVerdictBlockedOnPendingCI22582(t *testing.T) {
	cases := []struct {
		name string
		v    github.MergeVerdict
		want bool
	}{
		{"blocked on pending CI", github.MergeVerdict{State: github.MergeVerdictBlocked, Reason: github.MergeReasonBlockedCIPending}, true},
		{"blocked on a failing required check", github.MergeVerdict{State: github.MergeVerdictBlocked, Reason: "blocked — CI failing: Canary"}, false},
		{"blocked on a missing review", github.MergeVerdict{State: github.MergeVerdictBlocked, Reason: "blocked — awaiting review approval"}, false},
		{"outstanding with pending CI", github.MergeVerdict{State: github.MergeVerdictOutstanding, Reason: "CI pending"}, false},
		{"unknown", github.MergeVerdict{State: github.MergeVerdictUnknown, Reason: "mergeability not yet computed by GitHub — re-checked next tick; CI pending"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.v.BlockedOnPendingCI(); got != tc.want {
				t.Errorf("BlockedOnPendingCI(%+v) = %v, want %v", tc.v, got, tc.want)
			}
		})
	}
}
