package dashboard

import (
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// The one human-need rule (human_need.go): each reason the board reads is
// classified once, and the transient ones never count as human work while the
// genuine ones stay.

func TestClassifyHumanNeed(t *testing.T) {
	cases := []struct {
		name  string
		facts HumanNeedFacts
		want  HumanNeed
	}{
		// Transient machine waits (rule 1). These never set needs_human.
		{"check-pending", HumanNeedFacts{Reason: "check-pending"}, HumanNeedTransient},
		{"required-check-pending", HumanNeedFacts{Reason: "required-check-pending:build"}, HumanNeedTransient},
		{"status-pending", HumanNeedFacts{Reason: "status-pending"}, HumanNeedTransient},
		{"review-gate awaiting approval", HumanNeedFacts{Reason: "review-gate:awaiting-review-approval"}, HumanNeedTransient},
		{"review-gate no bundle", HumanNeedFacts{Reason: "review-gate:no-review-bundle"}, HumanNeedTransient},
		{"check-failing with a fixer lane", HumanNeedFacts{Reason: "check-failing:native-queue-policy", FixerLane: true}, HumanNeedTransient},
		{"contributor-lane changes-requested by our relay", HumanNeedFacts{Reason: "contributor-lane:changes-requested", SelfAuthored: true}, HumanNeedTransient},
		{"reviewer verdict changes_requested by our relay", HumanNeedFacts{Reason: "reviewer-verdict:changes_requested", SelfAuthored: true}, HumanNeedTransient},

		// The same reasons without the fact that makes them mechanical stay
		// a person's: nothing else moves them.
		{"check-failing without a fixer lane", HumanNeedFacts{Reason: "check-failing:native-queue-policy"}, HumanNeedPerson},
		{"contributor-lane changes-requested on a person's PR", HumanNeedFacts{Reason: "contributor-lane:changes-requested"}, HumanNeedPerson},

		// Genuine human needs (rule 2).
		{"decision", HumanNeedFacts{Reason: "decision"}, HumanNeedPerson},
		{"needs-decision", HumanNeedFacts{Reason: "needs-decision"}, HumanNeedPerson},
		{"linked-issue needs-decision needs-human", HumanNeedFacts{Reason: "linked-issue:needs-decision:#148:needs-human"}, HumanNeedPerson},
		{"linked-issue needs-decision without the human suffix", HumanNeedFacts{Reason: "linked-issue:needs-decision:#148"}, HumanNeedNone},
		{"sentinel", HumanNeedFacts{Reason: "sentinel"}, HumanNeedPerson},
		{"sentinel-alert", HumanNeedFacts{Reason: "sentinel-alert"}, HumanNeedPerson},
		{"needs-rebase", HumanNeedFacts{Reason: "needs-rebase"}, HumanNeedPerson},
		{"author-permission-missing until the fallback fires", HumanNeedFacts{Reason: "author-permission-missing"}, HumanNeedPerson},
		{"author-permission-missing after the fallback fires", HumanNeedFacts{Reason: "author-permission-missing", FallbackReady: true}, HumanNeedTransient},
		{"fork push refusal the hive cannot supersede", HumanNeedFacts{Reason: "fork-non-member"}, HumanNeedPerson},
		{"fork push refusal the hive can push", HumanNeedFacts{Reason: "fork-non-member", CanSupersedePush: true}, HumanNeedTransient},
		{"workflow push refusal the hive cannot supersede", HumanNeedFacts{Reason: "workflow-permission"}, HumanNeedPerson},

		// The human-approved suffix the merge lanes append is not part of
		// the classification.
		{"human-approved check-pending", HumanNeedFacts{Reason: "check-pending:human-approved@alice"}, HumanNeedTransient},

		{"no reason", HumanNeedFacts{}, HumanNeedNone},
		{"unrecognised reason", HumanNeedFacts{Reason: "something-else"}, HumanNeedNone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyHumanNeed(tc.facts); got != tc.want {
				t.Fatalf("ClassifyHumanNeed(%+v) = %s, want %s", tc.facts, got, tc.want)
			}
		})
	}
}

// A your-turn decision driven by the pipeline keeps its reason code and text
// when the item is in a transient wait: the row still says why it waits, it
// is just not the operator's work.
func TestTransientWaitDecisionKeepsReason(t *testing.T) {
	o := yourTurn(OwnershipReasonHandMerge, "Hive will not merge this PR: check-pending")
	got := transientWaitDecision(o, HumanNeedFacts{Reason: "check-pending"})
	if got.YourTurn {
		t.Fatalf("transient wait is still your turn: %+v", got)
	}
	if !got.WaitingElsewhere {
		t.Fatalf("transient wait is not reported as waiting elsewhere: %+v", got)
	}
	if got.ReasonCode != o.ReasonCode || got.Reason != o.Reason {
		t.Fatalf("reason changed: got %s/%q, want %s/%q", got.ReasonCode, got.Reason, o.ReasonCode, o.Reason)
	}
	// A reason the rule says a person owns is never downgraded by the
	// decision code (or by a label): a decision is a decision.
	person := yourTurn(OwnershipReasonParkedNeedsDecision, "Decide this")
	if kept := transientWaitDecision(person, HumanNeedFacts{Reason: "decision"}); !kept.YourTurn {
		t.Fatalf("a decision was downgraded by a machine wait: %+v", kept)
	}
	// A decision that names a person from a fact the reason cannot carry (a
	// required check GitHub never closes out) is kept even though its token
	// is check-pending.
	stalled := yourTurn(OwnershipReasonCIReportingStalled, "Re-run the job")
	if kept := transientWaitDecision(stalled, HumanNeedFacts{Reason: "check-pending"}); !kept.YourTurn {
		t.Fatalf("a CI reporting stall was downgraded by its reason token: %+v", kept)
	}
	// A held PR's ask (review it, then release the hold) is never
	// downgraded by the stage reason frozen from before the hold.
	for _, code := range []string{OwnershipReasonLevelGateHold, OwnershipReasonOutreachHold, OwnershipReasonPolicyHold, OwnershipReasonHoldSourceUnknown} {
		held := yourTurn(code, "Held - review it")
		if kept := transientWaitDecision(held, HumanNeedFacts{Reason: "review-gate:awaiting-review-approval"}); !kept.YourTurn {
			t.Fatalf("hold decision %s was downgraded by a frozen transient reason: %+v", code, kept)
		}
	}
}

// MaintainerCanModify is the fork author's checkbox, not a fallback that has
// fired: a permission or push refusal on such a PR stays the operator's.
func TestHumanNeedFactsForPRMaintainerCanModifyIsNoFallback(t *testing.T) {
	for _, reason := range []string{"author-permission-missing", "fork-non-member", "workflow-permission"} {
		env := ownershipEnv{stageReason: func(github.PullRequest) string { return reason }}
		facts := env.humanNeedFactsForPR(github.PullRequest{Number: 7, MaintainerCanModify: true})
		if facts.FallbackReady || facts.CanSupersedePush {
			t.Fatalf("%s: MaintainerCanModify read as a recorded fallback: %+v", reason, facts)
		}
		if got := ClassifyHumanNeed(facts); got != HumanNeedPerson {
			t.Fatalf("%s on a maintainer-editable PR = %s, want person", reason, got)
		}
	}
}

// A row with a stored decision can still be a transient wait: the stage
// tracker applies the same rule, keeps its stage, caption and reason, and
// only withholds the Needs human flag.
func TestStageTrackerTransientWaitIsNotNeedsHuman(t *testing.T) {
	o := transientWaitDecision(
		yourTurn(OwnershipReasonHandMerge, "Hive will not merge this PR: review-gate:awaiting-review-approval"),
		HumanNeedFacts{Reason: "review-gate:awaiting-review-approval"})
	it := StageTrackerItem{
		Kind: "pr", Number: 25728, Stage: 80, Caption: "Queued for merge", Reason: "review-gate:awaiting-review-approval",
	}
	stageTrackerSetFinisher(&it, map[string]Ownership{ownershipKey(ownershipKindPR, it.Number): o}, false)
	items := []StageTrackerItem{it}
	if needs, _, _ := stageTrackerHumanCounts(items); needs != 0 {
		t.Fatalf("transient wait counted as needs human: %d", needs)
	}
	got := items[0]
	if got.NeedsHuman || got.NeedsHumanWhy != nil {
		t.Fatalf("transient wait carries a human need: %+v", got)
	}
	if got.Stage != it.Stage || got.Caption != it.Caption || got.Reason != it.Reason {
		t.Fatalf("transient wait lost its stage, caption or reason: %+v", got)
	}
	if got.Finisher != finisherElsewhere {
		t.Fatalf("transient wait does not read as waiting elsewhere: %q", got.Finisher)
	}

	// A needs-human label does not make a running check a person's wait:
	// the label stays on the row, the wait does not count.
	labelledTurn := yourTurn(OwnershipReasonPersonPRNeedsHuman, "Needs human review")
	labelled := it
	labelled.Number, labelled.Modifiers, labelled.Ownership = 25688, []string{modNeedsHuman}, &labelledTurn
	labelledItems := []StageTrackerItem{labelled}
	if needs, _, _ := stageTrackerHumanCounts(labelledItems); needs != 0 {
		t.Fatalf("a running check on a labelled row counted as human: %d", needs)
	}

	// The same rule applies to a row with no stored decision: an 085 row
	// whose reason is a running check is moving, not parked on a person.
	noDecision := []StageTrackerItem{{Kind: "pr", Number: 3, Stage: 85, Reason: "check-pending"}}
	if needs, _, _ := stageTrackerHumanCounts(noDecision); needs != 0 {
		t.Fatalf("a decision-less transient row counted as human: %d", needs)
	}
	noDecision[0].Reason = "needs-decision"
	if needs, _, _ := stageTrackerHumanCounts(noDecision); needs != 1 {
		t.Fatalf("a decision-less decision row was suppressed: %d", needs)
	}

	// A row whose reason is a decision is a person's whatever gate it wears.
	gateTurn := yourTurn(OwnershipReasonParkedNeedsDecision, "Decide this")
	gate := it
	gate.Number, gate.Modifiers, gate.Reason, gate.Ownership = 25756, []string{modNeedsHuman}, "needs-decision", &gateTurn
	gateItems := []StageTrackerItem{gate}
	if needs, _, _ := stageTrackerHumanCounts(gateItems); needs != 1 {
		t.Fatalf("a decision row was suppressed: %d", needs)
	}
}

// The inbox, the status payload and the stage tracker answer the same
// question for the same item: that disagreement is what made the operator's
// needs-human figure drift.
func TestHumanNeedSurfacesAgree(t *testing.T) {
	prOne := github.PullRequest{Repo: "hivecommons/hive", Number: 1, Title: "transient", HeadSHA: "a"}
	prTwo := github.PullRequest{Repo: "hivecommons/hive", Number: 2, Title: "decision", HeadSHA: "b"}
	repo := FrontendRepo{Name: "hive", Full: "hivecommons/hive", OpenPrs: []any{prOne, prTwo}}
	repo.Ownership = map[string]Ownership{
		ownershipKey(ownershipKindPR, 1): transientWaitDecision(
			yourTurn(OwnershipReasonReviewDecision, "Waiting on a person's review: review-gate:awaiting-review-approval"),
			HumanNeedFacts{Reason: "review-gate:awaiting-review-approval"}),
		ownershipKey(ownershipKindPR, 2): yourTurn(OwnershipReasonParkedNeedsDecision, "Decide this"),
	}
	repos := []FrontendRepo{repo}

	// The inbox: every stored your-turn decision.
	inbox := map[int]bool{}
	for _, o := range repo.Ownership {
		if o.YourTurn {
			inbox[2] = true
		}
	}
	// The status payload: the same decisions through computeCriticalPath.
	computeCriticalPath(repos)
	status := map[int]bool{}
	for _, ref := range repos[0].YourTurn.Order {
		status[ref.Number] = true
	}
	// The stage tracker: rows carrying the same decisions.
	items := []StageTrackerItem{
		{Kind: "pr", Number: 1, Stage: 80, Reason: "review-gate:awaiting-review-approval"},
		{Kind: "pr", Number: 2, Stage: 85, Reason: "needs-decision"},
	}
	for i := range items {
		o := repo.Ownership[ownershipKey(items[i].Kind, items[i].Number)]
		items[i].Ownership = &o
	}
	if needs, _, _ := stageTrackerHumanCounts(items); needs != 1 {
		t.Fatalf("stage tracker needs human = %d, want 1", needs)
	}
	tracker := map[int]bool{}
	for _, it := range items {
		if it.NeedsHuman {
			tracker[it.Number] = true
		}
	}
	for surface, got := range map[string]map[int]bool{"inbox": inbox, "status": status, "tracker": tracker} {
		if len(got) != len(inbox) || got[2] != true || got[1] {
			t.Fatalf("%s disagrees with the inbox: %v", surface, got)
		}
	}
}
