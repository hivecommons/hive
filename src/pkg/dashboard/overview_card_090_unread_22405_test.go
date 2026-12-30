package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#22405: while GitHub reads fail (a secondary rate limit, a
// restart's cold cache) a stage-090 PR's mergeability and merge verdict come
// out unknown. No rule handled that, so the card put the PR in No rule
// matched (unexplained:stage_090_not_your_turn) until a later refresh read
// it: projectbluefin/server PRs in a repo whose auto-merge is off, normally
// Merge by hand, and a utah-packages fork PR whose required Canary check is
// red, normally Author to update the PR.

const cardTest22405UnknownReason = "mergeability not yet computed by GitHub — re-checked next tick"

func cardTest22405Env() ownershipEnv {
	env := ownershipEnv11565(6)
	env.now = cardTestNow
	env.mergeLaneTakesAuthor = func(string, string) bool { return false }
	return env
}

// cardTest22405Card decides the PR's ownership the way the snapshot does and
// then its card band.
func cardTest22405Card(t *testing.T, pr github.PullRequest, verdict *github.MergeVerdict) (Ownership, OverviewCardBand) {
	t.Helper()
	o := decidePROwnershipGated(pr, verdict, false, config.DashboardIssueBandsConfig{}, cardTest22405Env())
	return o, decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: pr, verdict: verdict, ownership: &o}, cardTestInputs(nil))
}

// A stage-090 PR in a repo whose auto-merge is off, read while GitHub refused
// the mergeability fetch and the check-run listing.
func cardTest22405ServerPR() github.PullRequest {
	pr := cardPR(763, "alice", "stage/090-ready-for-human-merge")
	pr.Mergeable, pr.MergeableState, pr.CIStatus = github.MergeableUnknown, "", "pending"
	return pr
}

func TestDecidePRCard090UnknownVerdictAutoMergeOff22405(t *testing.T) {
	pr := cardTest22405ServerPR()

	// The verdict the classifier wrote before the fix: unknown, and no hand
	// merge although the repo's auto-merge is off. Even so, the card names
	// the unread state rather than No rule matched.
	unread := &github.MergeVerdict{State: github.MergeVerdictUnknown, Reason: cardTest22405UnknownReason + "; CI pending"}
	o, got := cardTest22405Card(t, pr, unread)
	if o.YourTurn || o.WaitingElsewhere {
		t.Fatalf("ownership %+v; without a hand merge no ownership rule claims the PR", o)
	}
	if got.Key == cardBandUnexplained {
		t.Fatalf("unknown verdict: band %q code %q, want a named state, not No rule matched", got.Key, got.ReasonCode)
	}
	if got.Key != cardBandTurnOther || got.ReasonCode != "stage:090:merge_state_unread" || got.Group != cardGroupYourTurn {
		t.Errorf("unknown verdict: band %+v, want %q stage:090:merge_state_unread", got, cardBandTurnOther)
	}

	// The verdict the classifier writes now (handMergeVerdict marks an
	// unknown verdict in an off repo): it stays your turn as a hand merge
	// through the read failure.
	hand := &github.MergeVerdict{State: github.MergeVerdictUnknown, HandMerge: true,
		Reason: cardTest22405UnknownReason + "; CI pending; auto-merge is off for this repo (its auto-merge setting, or the repo's level in force is below ACMM L6) — a person merges it"}
	o, got = cardTest22405Card(t, pr, hand)
	if !o.YourTurn || o.ReasonCode != OwnershipReasonHandMerge {
		t.Fatalf("hand-merge verdict: ownership %+v, want your turn as %s", o, OwnershipReasonHandMerge)
	}
	if got.Key != cardBandHandMerge || got.ReasonCode != "ownership:"+OwnershipReasonHandMerge {
		t.Errorf("hand-merge verdict: band %q code %q, want %q ownership:%s", got.Key, got.ReasonCode, cardBandHandMerge, OwnershipReasonHandMerge)
	}
}

func TestDecidePRCard090ForkRedRequiredMergeableUnknown22405(t *testing.T) {
	// The fork PR of #21753 read while the PR detail and the base's
	// required-check set could not be fetched: the red Canary run is listed,
	// but nothing says Canary is required.
	pr := cardPR(1304, "newcomer", "stage/090-ready-for-human-merge")
	pr.FromFork = true
	pr.Mergeable, pr.MergeableState, pr.CIStatus = github.MergeableUnknown, "", "failure"
	pr.FailingChecks = []string{"Canary"}
	verdict := &github.MergeVerdict{State: github.MergeVerdictUnknown, Reason: cardTest22405UnknownReason + "; CI failing: Canary"}

	o, got := cardTest22405Card(t, pr, verdict)
	if o.YourTurn || o.WaitingElsewhere {
		t.Fatalf("ownership %+v; the card rule under test is for a PR no ownership rule claims", o)
	}
	if got.Key == cardBandUnexplained {
		t.Fatalf("band %q code %q, want a named state, not No rule matched", got.Key, got.ReasonCode)
	}
	if got.Key != cardBandTurnOther || got.ReasonCode != "stage:090:merge_state_unread" {
		t.Errorf("band %+v, want %q stage:090:merge_state_unread", got, cardBandTurnOther)
	}
	if !strings.Contains(got.Reason, "not read") {
		t.Errorf("reason %q does not say the merge state was not read", got.Reason)
	}

	// When the snapshot does name the red required check, the author's
	// update still leads, whatever GitHub's mergeability.
	pr.Protection = &github.ProtectionFacts{RequiredChecksKnown: true, FailingRequiredChecks: []string{"Canary"}}
	if _, got = cardTest22405Card(t, pr, verdict); got.Key != cardBandAuthorUpdate || got.ReasonCode != "stage:090:not_mergeable" {
		t.Errorf("named red required check: band %q code %q, want %q stage:090:not_mergeable", got.Key, got.ReasonCode, cardBandAuthorUpdate)
	}
}

// A 090 row with no verdict at all (the merge pass did not record one) is not
// read either; one whose merge state was read keeps the No rule matched
// fallback, so a real gap still shows.
func TestDecidePRCard090MergeStateReadKeepsFallback22405(t *testing.T) {
	pr := cardTest22405ServerPR()
	if got := decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: pr}, cardTestInputs(nil)); got.ReasonCode != "stage:090:merge_state_unread" {
		t.Errorf("no verdict: code %q, want stage:090:merge_state_unread", got.ReasonCode)
	}

	pr.Mergeable = github.MergeableYes
	read := &github.MergeVerdict{State: github.MergeVerdictOutstanding, Reason: "contributor-lane policy refuses the merge relay: contributor-lane:soaking(remaining=12m0s)"}
	if got := decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: pr, verdict: read}, cardTestInputs(nil)); got.Key != cardBandUnexplained || got.ReasonCode != "unexplained:stage_090_not_your_turn" {
		t.Errorf("read merge state: band %q code %q, want the No rule matched fallback", got.Key, got.ReasonCode)
	}
}
