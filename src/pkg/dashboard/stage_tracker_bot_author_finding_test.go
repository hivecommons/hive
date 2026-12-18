package dashboard

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Another bot's PR parked at 085 with the reviewer's finding: the popover
// asks where the fix lands, and Give direction (which goes to a fixer that
// never pushes there) and Approve (which does not clear the change request)
// are disabled with the reason.
func TestDecisionForPRBotAuthorFinding(t *testing.T) {
	it := StageTrackerItem{Repo: "acme/widget", Number: 679, Kind: "pr", Stage: trackerNumberNeedsDecision, Head: "e9e24fdabcdef", Reason: stagelabels.LaneReasonBotAuthorFinding}
	d := decisionForPR(it, &review.Aggregate{HumanSummaries: []string{"the build workflow drops the arm64 job"}}, "", false)
	if d == nil || d.AskedBy != decisionAskedByReviewer ||
		!strings.Contains(d.Question, "another bot opened and regenerates") ||
		!strings.Contains(d.Question, "the build workflow drops the arm64 job") ||
		!strings.HasSuffix(d.Question, "Fix it on the base branch, merge it as is, or close it?") {
		t.Fatalf("decision = %+v", d)
	}
	if !strings.Contains(d.Blocker, "no fix is pushed here") {
		t.Fatalf("blocker = %q", d.Blocker)
	}
	for _, o := range d.Options {
		switch o.Action {
		case decisionActionDirection:
			if o.Enabled || o.ReasonIfDisabled != decisionWhyBotAuthorBranch {
				t.Fatalf("direction option = %+v, want disabled", o)
			}
		case decisionActionApprove:
			if o.Enabled {
				t.Fatalf("approve option = %+v, want disabled", o)
			}
		}
	}

	caption, actor := stageTrackerCaption(stagelabels.NeedsDecision, stagelabels.LaneReasonBotAuthorFinding, "github-actions[bot]", "", false, stagelabels.Record{}, false, 0, "e9e24fd")
	if !strings.HasPrefix(caption, "Reviewer finding on another bot's PR") || actor != "maintainer" {
		t.Fatalf("caption = %q actor = %q", caption, actor)
	}
}

// Another bot's PR parked at 085 because only a non-required check is red:
// the popover names the check and the options, and Give direction (no fixer
// pushes there) and Approve (it does not clear the red check) are disabled
// with the reason.
func TestDecisionForPRBotAuthorOptionalRed(t *testing.T) {
	reason := stagelabels.BotAuthorOptionalRedReason([]string{"e2e (utah)"})
	it := StageTrackerItem{Repo: "acme/widget", Number: 417, Kind: "pr", Stage: trackerNumberNeedsDecision, Head: "4754002babcdef", Reason: reason}
	d := decisionForPR(it, nil, "", false)
	if d == nil || !strings.Contains(d.Question, "`e2e (utah)`") || !strings.HasSuffix(d.Question, "Merge it by hand, re-run or fix the check, or close it?") {
		t.Fatalf("decision = %+v", d)
	}
	if !strings.Contains(d.Blocker, "the merge-request relay refuses a PR with any failed check") || !strings.Contains(d.Blocker, "no fix is pushed here") {
		t.Fatalf("blocker = %q", d.Blocker)
	}
	for _, o := range d.Options {
		switch o.Action {
		case decisionActionDirection:
			if o.Enabled || o.ReasonIfDisabled != decisionWhyBotAuthorBranch {
				t.Fatalf("direction option = %+v, want disabled", o)
			}
		case decisionActionApprove:
			if o.Enabled {
				t.Fatalf("approve option = %+v, want disabled", o)
			}
		}
	}

	caption, actor := stageTrackerCaption(stagelabels.NeedsDecision, reason, "mergeraptor[bot]", "", false, stagelabels.Record{}, false, 0, "4754002")
	if !strings.HasPrefix(caption, "Only the non-required check `e2e (utah)` is red on another bot's PR") || actor != "maintainer" {
		t.Fatalf("caption = %q actor = %q", caption, actor)
	}
	// The row asks for a decision; it no longer claims the hive is fixing it.
	if g := stageTrackerHumanGateFor(it, time.Now()); g == nil || g.WaitingOn != nil || !slices.Contains(g.Reasons, gateReasonDecision) {
		t.Fatalf("human gate = %+v, want a decision and no waiting_on", g)
	}
}
