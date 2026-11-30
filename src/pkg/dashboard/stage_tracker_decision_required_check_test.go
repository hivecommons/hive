package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// requiredCheckRefusedReason is a PR whose merge queue enqueue GitHub
// refused because the required check Smoke failed on the head.
const requiredCheckRefusedReason = "merge-refused:required-check-failing:Smoke"

// A PR at 085 because GitHub refused its merge queue enqueue for a failing
// required check waits on a person to re-run the check or push a fix: the
// hive's App cannot re-run it. The popover names the check and says so, and
// Approve is off, since approving does not re-run anything. On the old code
// the reason had no words and read "A person must decide".
func TestDecisionForPRRequiredCheckRefused(t *testing.T) {
	it := StageTrackerItem{Repo: "acme/widgets", Number: 1303, Kind: "pr", Stage: trackerNumberNeedsDecision, Head: "0123456789ab", Reason: requiredCheckRefusedReason}
	d := decisionForPR(it, nil, "", false)
	if d == nil {
		t.Fatal("no decision for a refused enqueue at 085")
	}
	for _, want := range []string{"GitHub will not queue this PR", "`Smoke`", "Re-run it or push a fix"} {
		if !strings.Contains(d.Question, want) {
			t.Fatalf("question %q does not say %q", d.Question, want)
		}
	}
	if !strings.Contains(d.Blocker, "`Smoke` failed on this head") || !strings.Contains(d.Blocker, "every 30 minutes") {
		t.Fatalf("blocker = %q", d.Blocker)
	}
	for _, o := range d.Options {
		if o.Action == decisionActionApprove && (o.Enabled || !strings.Contains(o.ReasonIfDisabled, "does not re-run the check")) {
			t.Fatalf("approve option = %+v, want it off: approving does not re-run the check", o)
		}
	}
	caption := humanizeStageReason(requiredCheckRefusedReason)
	if !strings.Contains(caption, "required check Smoke failed on this head") || !strings.Contains(caption, "re-run it or push a fix") {
		t.Fatalf("caption = %q", caption)
	}
	if caption := humanizeStageReason("merge-refused:required-check-failing"); !strings.Contains(caption, "a required check failed") {
		t.Fatalf("caption with no check named = %q", caption)
	}
}

// Routed to 085, the refused PR is a decision on the Overview card (Decide,
// in Needs a person), never Will merge: the label the stage pass writes is
// 085, not 100. It does not read as a missing approval either.
func TestRequiredCheckRefusedAt085ReadsDecide(t *testing.T) {
	got := decidePROwnershipGated(refusalPR(config.PRNeedsDecisionStageLabel), nil, false, config.DashboardIssueBandsConfig{}, refusalEnv(requiredCheckRefusedReason))
	checkOwnership11565(t, got, parkedNeedsDecisionRefusal)
	if band := refusalCardBand(t, got); band != cardBandDecide {
		t.Fatalf("card band = %q, want %q", band, cardBandDecide)
	}
	row := cardPRRow{repoFull: cardTestRepo, pr: cardPR(1, "alice", "stage/085-needs-decision"), ownership: &got}
	if band := decidePRCard(row, cardTestInputs(nil)); band.Key == cardBandWillMerge || band.Key != cardBandDecide {
		t.Fatalf("card = %+v, want Decide and never will-merge", band)
	}
}
