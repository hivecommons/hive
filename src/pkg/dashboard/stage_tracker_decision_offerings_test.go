package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The offerings state matrix (hivecommons/hive#24344). The activity monitor
// offered "Ask author to fix CI" on PR #24344 while every check was green
// (the head's required set was unknown, so CI read "no verdict", not red),
// and a conflicting PR could lead with a merge Tide cannot take. These tests
// pin, for every state a PR can be in as the tracker sees it, exactly which
// decision actions are present, which are enabled, and which must be absent,
// and run every offer through the same rule the production pipeline prunes
// with (decisionOfferRefusal).

// offeringsPR is a PR row in the given stage with the given modifiers.
func offeringsPR(stage stagelabels.Stage, mods ...string) StageTrackerItem {
	return StageTrackerItem{
		Repo: "acme/api", Number: 24344, Kind: "pr", Stage: stage.Number(),
		StageSlug: stage.Slug(), Head: "abc1234", AuthorKind: authorKindClanker,
		Modifiers: append([]string{}, mods...),
	}
}

// offeringsIssueWithLinkedPR creates an issue row with a linked PR at the
// given stage, with the given CI and review state. linkedPRMods can include
// the linked PR's State as the first element if it starts with "state:", e.g.,
// "state:merged" or "state:closed". Empty State means the PR is open.
func offeringsIssueWithLinkedPR(issueStage stagelabels.Stage, linkedPRStage stagelabels.Stage, ciState string, reviewState string, linkedPRMods ...string) StageTrackerItem {
	lpState := ""
	var mods []string
	for _, m := range linkedPRMods {
		if strings.HasPrefix(m, "state:") {
			lpState = strings.TrimPrefix(m, "state:")
		} else {
			mods = append(mods, m)
		}
	}
	lp := StageTrackerLinkedPR{
		Number:    24402,
		Stage:     linkedPRStage.Number(),
		Modifiers: mods,
		State:     lpState,
		CIActivity: &StageTrackerActivity{
			Head: "abc1234", State: ciState, ChecksPassed: 91, ChecksTotal: 91,
		},
		ReviewActivity: &StageTrackerActivity{
			Head: "abc1234", State: reviewState,
		},
	}
	return StageTrackerItem{
		Repo:       "acme/api",
		Number:     24395,
		Kind:       "issue",
		Stage:      issueStage.Number(),
		StageSlug:  issueStage.Slug(),
		LinkedPRs:  []StageTrackerLinkedPR{lp},
		AuthorKind: authorKindClanker,
	}
}

// offeringsCI is the head's CI activity with a verdict and a failing count.
func offeringsCI(head, state string, failed int) *StageTrackerActivity {
	return &StageTrackerActivity{Head: head, State: state, ChecksPassed: 91, ChecksTotal: 91 + failed, ChecksFailed: failed}
}

// offeringsEnabled is the set of option actions present and enabled.
func offeringsEnabled(d *StageTrackerDecision) map[string]bool {
	out := map[string]bool{}
	for _, o := range d.Options {
		if o.Enabled {
			out[o.Action] = true
		}
	}
	return out
}

// offeringsPresent is the set of option actions present at all.
func offeringsPresent(d *StageTrackerDecision) map[string]bool {
	out := map[string]bool{}
	for _, o := range d.Options {
		out[o.Action] = true
	}
	return out
}

func assertOfferSet(t *testing.T, name string, got map[string]bool, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: actions = %v, want %v", name, offeringKeys(got), want)
	}
	for _, a := range want {
		if !got[a] {
			t.Fatalf("%s: missing %s (have %v)", name, a, offeringKeys(got))
		}
	}
}

func offeringKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	return out
}

func TestDecisionOfferingsMatchState(t *testing.T) {
	now := time.Now()
	green := func(it StageTrackerItem) StageTrackerItem {
		it.CIActivity = offeringsCI(it.Head, "passing", 0)
		return it
	}
	type row struct {
		name    string
		it      StageTrackerItem
		wantNil bool
		present []string
		enabled []string
		// checked runs after the set assertions.
		check func(t *testing.T, d *StageTrackerDecision)
	}

	draft := StageTrackerItem{Repo: "acme/api", Number: 24344, Kind: "pr", Stage: stagelabels.Reviewed.Number(), Head: "abc1234", Modifiers: []string{modDraft}}
	running := offeringsPR(stagelabels.NeedsDecision, modNeedsDecision)
	running.CIActivity = offeringsCI(running.Head, "running", 0)
	noLabels := offeringsPR(stagelabels.Reviewed)
	lgtmOnly := offeringsPR(stagelabels.Reviewed)
	lgtmOnly.Labels = []string{"lgtm"}
	queued := offeringsPR(stagelabels.MergeQueue)
	queued.Labels = []string{"lgtm", "approved"}
	redBlocking := offeringsPR(stagelabels.NeedsDecision, modNeedsDecision)
	redBlocking.CIActivity = offeringsCI(redBlocking.Head, "failing", 2)
	advisoryRed := green(offeringsPR(stagelabels.NeedsDecision, modNeedsDecision))
	noVerdict := offeringsPR(stagelabels.NeedsDecision, modNeedsDecision)
	noVerdict.CIActivity = offeringsCI(noVerdict.Head, "unknown", 0)
	conflicting := green(offeringsPR(stagelabels.ReadyForHumanMerge, modNeedsRebase))
	conflicting.Reason = "untrusted-author"
	readyNoVerdict := offeringsPR(stagelabels.ReadyForHumanMerge)
	readyNoVerdict.Reason = "untrusted-author"
	readyNoVerdict.CIActivity = offeringsCI(readyNoVerdict.Head, "unknown", 0)
	mergeable090 := green(offeringsPR(stagelabels.ReadyForHumanMerge))
	mergeable090.Reason = "untrusted-author"
	sentinel := green(offeringsPR(stagelabels.ReadyForHumanMerge))
	sentinel.SentinelAlert, sentinel.SentinelReason = true, "workflow change"
	needsHuman := green(offeringsPR(stagelabels.NeedsDecision, modNeedsHuman))
	needsHuman.Reason = "contributor-lane:changes-requested"
	filedForHelp := offeringsPR(stagelabels.NeedsDecision, modNeedsDecision)
	filedForHelp.FiledForHelp, filedForHelp.FiledForHelpIssue, filedForHelp.filedForHelpFilerCanClaim = "bob", 24300, true
	adoptAvailable := offeringsPR(stagelabels.AdoptedByHive)
	adoptAvailable.Adoption = &StageTrackerAdoption{Author: "bob", Due: true, Action: decisionActionAdopt}
	alreadyAdopted := green(offeringsPR(stagelabels.NeedsDecision, modNeedsDecision))
	alreadyAdopted.Adopted = true
	superseded := offeringsPR(stagelabels.NeedsDecision, modNeedsDecision)
	superseded.MergeGate = &StageTrackerMergeGate{State: MergeGateStateClaimConflict(24300), DuplicateOf: 24300, DuplicateIssue: 24200}
	merged := green(offeringsPR(stagelabels.MergeQueue))
	merged.Stage = stageTrackerHumanGateTerminal

	cases := []row{
		{name: "draft", it: draft, wantNil: true},
		{name: "checks running", it: running,
			present: []string{decisionActionDelegate, decisionActionApprove, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			enabled: []string{decisionActionDelegate, decisionActionApprove, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold}},
		{name: "green no labels", it: noLabels, wantNil: true},
		{name: "green lgtm only", it: lgtmOnly, wantNil: true},
		{name: "green lgtm+approved in the queue", it: queued, wantNil: true},
		{name: "red on a blocking check", it: redBlocking,
			present: []string{decisionActionDelegate, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			enabled: []string{decisionActionDelegate, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			check: func(t *testing.T, d *StageTrackerDecision) {
				// Needs-human rows always offer "Let hive decide" (invariant:
				// hivecommons/hive#24311, #24406, #24389). The blocker explains
				// the CI state; the delegate is not the author nudge.
				if got := decisionOptionByAction(t, d, decisionActionDelegate).Label; got != decisionDelegateLabel {
					t.Fatalf("needs-human row on red CI must offer Let hive decide, label = %q", got)
				}
				if !containsText(d.Blocker, "failing") && !containsText(d.Blocker, "red") {
					t.Fatalf("the reason line must name the failing CI, blocker = %q", d.Blocker)
				}
			}},
		{name: "red only on an advisory (required set known)", it: advisoryRed,
			present: []string{decisionActionDelegate, decisionActionApprove, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			enabled: []string{decisionActionDelegate, decisionActionApprove, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			check: func(t *testing.T, d *StageTrackerDecision) {
				if got := decisionOptionByAction(t, d, decisionActionDelegate).Label; got == decisionNudgeFixCILabel {
					t.Fatal("a green head must never offer Ask author to fix CI")
				}
			}},
		{name: "no CI verdict and no failing check", it: noVerdict,
			present: []string{decisionActionDelegate, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			enabled: []string{decisionActionDelegate, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			check: func(t *testing.T, d *StageTrackerDecision) {
				if got := decisionOptionByAction(t, d, decisionActionDelegate).Label; got != decisionDelegateLabel {
					t.Fatalf("no verdict must keep the plain delegate, label = %q", got)
				}
				if !containsText(d.Blocker, "has not reported a verdict") {
					t.Fatalf("the reason line must say CI has no verdict, blocker = %q", d.Blocker)
				}
			}},
		{name: "ready stage but no CI verdict", it: readyNoVerdict,
			present: []string{decisionActionDelegate, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			enabled: []string{decisionActionDelegate, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			check: func(t *testing.T, d *StageTrackerDecision) {
				if strings.HasPrefix(d.Question, "Ready to merge") {
					t.Fatalf("a row with no merge offer must not read Ready to merge: %q", d.Question)
				}
				if !containsText(d.Question, "Not ready to merge") {
					t.Fatalf("the question must say why: %q", d.Question)
				}
			}},
		{name: "needs-rebase (conflicting)", it: conflicting,
			present: []string{decisionActionQueueMerge, decisionActionMergeNow, decisionActionDelegate, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			enabled: []string{decisionActionMergeNow, decisionActionDelegate, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			check: func(t *testing.T, d *StageTrackerDecision) {
				q := decisionOptionByAction(t, d, decisionActionQueueMerge)
				if q.Enabled || q.ReasonIfDisabled != decisionWhyConflictingQueue {
					t.Fatalf("queue merge on a conflicting branch = %+v, want disabled with its reason", q)
				}
				if got := decisionOptionByAction(t, d, decisionActionMergeNow).Label; got != rebaseMergeFollowThroughLabel {
					t.Fatalf("merge-now label = %q, want the rebase follow-through", got)
				}
			}},
		{name: "behind base but mergeable", it: mergeable090,
			present: []string{decisionActionQueueMerge, decisionActionMergeNow, decisionActionDelegate, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			enabled: []string{decisionActionQueueMerge, decisionActionMergeNow, decisionActionDelegate, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold}},
		{name: "held by sentinel on a green head", it: sentinel,
			present: []string{decisionActionDelegate, decisionActionApprove, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			enabled: []string{decisionActionDelegate, decisionActionApprove, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			check: func(t *testing.T, d *StageTrackerDecision) {
				if !containsText(d.Question, "security check") {
					t.Fatalf("the sentinel question must name the security check, got %q", d.Question)
				}
				if containsText(decisionOptionByAction(t, d, decisionActionDelegate).Consequence, "CI is red") {
					t.Fatal("a green sentinel row must not name CI in the delegate consequence")
				}
			}},
		{name: "needs-human for changes requested", it: needsHuman,
			present: []string{decisionActionDelegate, decisionActionApprove, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			enabled: []string{decisionActionDelegate, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			check: func(t *testing.T, d *StageTrackerDecision) {
				if got := decisionOptionByAction(t, d, decisionActionApprove); got.Enabled {
					t.Fatalf("approve cannot clear a change request: %+v", got)
				}
			}},
		{name: "filed for help", it: filedForHelp,
			present: []string{decisionActionReleaseFiledForHelp, decisionActionCloseWontfix, decisionActionDelegate, decisionActionHold},
			enabled: []string{decisionActionReleaseFiledForHelp, decisionActionCloseWontfix, decisionActionHold}},
		{name: "adoption available", it: adoptAvailable,
			present: []string{decisionActionAdopt, decisionActionHold},
			enabled: []string{decisionActionAdopt, decisionActionHold}},
		{name: "already adopted by another item", it: alreadyAdopted,
			present: []string{decisionActionDelegate, decisionActionApprove, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			enabled: []string{decisionActionDelegate, decisionActionApprove, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold}},
		{name: "superseded by another claimant", it: superseded,
			present: []string{decisionActionApprove, decisionActionCloseSuperseded, decisionActionHold},
			enabled: []string{decisionActionApprove, decisionActionCloseSuperseded, decisionActionHold}},
		{name: "merged but not deployed", it: merged, wantNil: true},
		{name: "closed without merge", it: StageTrackerItem{Repo: "acme/api", Number: 24344, Kind: "pr", Stage: stageTrackerHumanGateTerminal}, wantNil: true},
		// Issue rows with linked PRs at review/ready stages (hivecommons/hive#24395)
		{name: "issue with linked PR reviewed green approved mergeable", it: offeringsIssueWithLinkedPR(stagelabels.CoveredByPR, stagelabels.Reviewed, "passing", "approved"),
			present: []string{decisionActionDelegate, decisionActionMergeNow, decisionActionQueueMerge, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			enabled: []string{decisionActionDelegate, decisionActionMergeNow, decisionActionQueueMerge, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			check: func(t *testing.T, d *StageTrackerDecision) {
				if !containsText(d.Question, "approved and ready to merge") {
					t.Fatalf("question must mention PR is approved and ready to merge: %q", d.Question)
				}
				if got := decisionOptionByAction(t, d, decisionActionMergeNow); !got.Lead {
					t.Fatalf("merge-now should lead: %+v", got)
				}
			}},
		{name: "issue with linked PR reviewed green approved needs rebase", it: offeringsIssueWithLinkedPR(stagelabels.CoveredByPR, stagelabels.Reviewed, "passing", "approved", "needs-rebase"),
			present: []string{decisionActionDelegate, decisionActionMergeNow, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			enabled: []string{decisionActionDelegate, decisionActionMergeNow, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			check: func(t *testing.T, d *StageTrackerDecision) {
				if !containsText(d.Question, "conflicts with the base branch") {
					t.Fatalf("question must mention conflicts: %q", d.Question)
				}
				if got := decisionOptionByAction(t, d, decisionActionMergeNow); !got.Lead {
					t.Fatalf("rebase merge should lead: %+v", got)
				}
				if got := decisionOptionByAction(t, d, decisionActionMergeNow).Label; got != "Rebase, then merge as maintainer" {
					t.Fatalf("merge-now label = %q, want rebase follow-through", got)
				}
			}},
		{name: "issue with linked PR reviewed green approved waiting on checks", it: offeringsIssueWithLinkedPR(stagelabels.CoveredByPR, stagelabels.Reviewed, "running", "approved"),
			present: []string{decisionActionDelegate, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			enabled: []string{decisionActionDelegate, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			check: func(t *testing.T, d *StageTrackerDecision) {
				if !containsText(d.Question, "waiting on required checks") {
					t.Fatalf("question must mention waiting on checks: %q", d.Question)
				}
				if got := decisionOptionByAction(t, d, decisionActionDelegate); !got.Lead {
					t.Fatalf("delegate should lead: %+v", got)
				}
			}},
		{name: "issue with linked PR ready for human merge green approved", it: offeringsIssueWithLinkedPR(stagelabels.CoveredByPR, stagelabels.ReadyForHumanMerge, "passing", "approved"),
			present: []string{decisionActionDelegate, decisionActionMergeNow, decisionActionQueueMerge, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			enabled: []string{decisionActionDelegate, decisionActionMergeNow, decisionActionQueueMerge, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			check: func(t *testing.T, d *StageTrackerDecision) {
				if !containsText(d.Question, "approved and ready to merge") {
					t.Fatalf("question must mention PR is approved and ready to merge: %q", d.Question)
				}
			}},
		{name: "issue with linked PR merged issue open", it: StageTrackerItem{
			Repo: "acme/api", Number: 24395, Kind: "issue", Stage: stagelabels.CoveredByPR.Number(), StageSlug: stagelabels.CoveredByPR.Slug(),
			LinkedPRs: []StageTrackerLinkedPR{{
				Number: 24402, Stage: stagelabels.Reviewed.Number(), State: "merged",
				CIActivity:     &StageTrackerActivity{Head: "abc1234", State: "passing", ChecksPassed: 91, ChecksTotal: 91},
				ReviewActivity: &StageTrackerActivity{Head: "abc1234", State: "approved"},
			}},
			AuthorKind: authorKindClanker,
		},
			present: []string{decisionActionCloseIssue, decisionActionDirection, decisionActionHold},
			enabled: []string{decisionActionCloseIssue, decisionActionDirection, decisionActionHold},
			check: func(t *testing.T, d *StageTrackerDecision) {
				if !containsText(d.Question, "merged") {
					t.Fatalf("question must mention PR merged: %q", d.Question)
				}
				if got := decisionOptionByAction(t, d, decisionActionCloseIssue); !got.Lead {
					t.Fatalf("close-issue should lead: %+v", got)
				}
			}},
		{name: "issue with linked PR closed without merge", it: StageTrackerItem{
			Repo: "acme/api", Number: 24395, Kind: "issue", Stage: stagelabels.CoveredByPR.Number(), StageSlug: stagelabels.CoveredByPR.Slug(),
			LinkedPRs: []StageTrackerLinkedPR{{
				Number: 24402, Stage: stagelabels.Reviewed.Number(), State: "closed",
				CIActivity:     &StageTrackerActivity{Head: "abc1234", State: "passing", ChecksPassed: 91, ChecksTotal: 91},
				ReviewActivity: &StageTrackerActivity{Head: "abc1234", State: "approved"},
			}},
			AuthorKind: authorKindClanker,
		},
			present: []string{decisionActionCloseWontfix, decisionActionDirection, decisionActionHold},
			enabled: []string{decisionActionCloseWontfix, decisionActionDirection, decisionActionHold},
			check: func(t *testing.T, d *StageTrackerDecision) {
				if !containsText(d.Question, "closed without merging") {
					t.Fatalf("question must mention PR closed without merge: %q", d.Question)
				}
				if got := decisionOptionByAction(t, d, decisionActionCloseWontfix); !got.Lead {
					t.Fatalf("close-wontfix should lead: %+v", got)
				}
			}},
		// A missing CI or review verdict is not green: the issue row must
		// not project a merge the evidence does not back (the review swarm's
		// finding on #24515). The row stays without offerings, exactly as
		// before this PR.
		{name: "issue with linked PR reviewed but no CI verdict", it: offeringsIssueWithLinkedPR(stagelabels.CoveredByPR, stagelabels.Reviewed, "unknown", "approved"), wantNil: true},
		{name: "issue with linked PR reviewed but no review verdict", it: offeringsIssueWithLinkedPR(stagelabels.CoveredByPR, stagelabels.Reviewed, "passing", "unknown"), wantNil: true},
		{name: "issue with linked PR reviewed red CI", it: offeringsIssueWithLinkedPR(stagelabels.CoveredByPR, stagelabels.Reviewed, "failing", "approved"), wantNil: true},
		// Defect scenarios from hivecommons/hive#24311, #24406, #24389
		{name: "fork PR at ready for human merge with green CI",
			it: func() StageTrackerItem {
				it := green(offeringsPR(stagelabels.ReadyForHumanMerge))
				it.FromFork = true
				it.Reason = "fork-non-member"
				return it
			}(),
			present: []string{decisionActionQueueMerge, decisionActionMergeNow, decisionActionDelegate, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			enabled: []string{decisionActionQueueMerge, decisionActionMergeNow, decisionActionDelegate, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			check: func(t *testing.T, d *StageTrackerDecision) {
				if got := decisionOptionByAction(t, d, decisionActionDelegate).Label; got != decisionDelegateLabel {
					t.Fatalf("fork PR with green CI must offer plain delegate, label = %q", got)
				}
			}},
		{name: "PR with closed linked issue at ready for human merge with green CI",
			it: func() StageTrackerItem {
				it := green(offeringsPR(stagelabels.ReadyForHumanMerge))
				it.ClosedIssue = &StageTrackerLinkedIssue{Number: 24287, State: "closed"}
				it.Reason = "untrusted-author"
				return it
			}(),
			present: []string{decisionActionQueueMerge, decisionActionMergeNow, decisionActionDelegate, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			enabled: []string{decisionActionQueueMerge, decisionActionMergeNow, decisionActionDelegate, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			check: func(t *testing.T, d *StageTrackerDecision) {
				if got := decisionOptionByAction(t, d, decisionActionDelegate).Label; got != decisionDelegateLabel {
					t.Fatalf("PR with closed linked issue and green CI must offer plain delegate, label = %q", got)
				}
			}},
		{name: "PR at review park (needs-decision) with green CI",
			it: func() StageTrackerItem {
				it := green(offeringsPR(stagelabels.NeedsDecision, modNeedsDecision))
				it.Reason = "reviewer-verdict:request_changes"
				return it
			}(),
			present: []string{decisionActionDelegate, decisionActionApprove, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			enabled: []string{decisionActionDelegate, decisionActionDirection, decisionActionCloseSuperseded, decisionActionCloseWontfix, decisionActionHold},
			check: func(t *testing.T, d *StageTrackerDecision) {
				if got := decisionOptionByAction(t, d, decisionActionDelegate).Label; got != decisionDelegateLabel {
					t.Fatalf("PR at review park with green CI must offer plain delegate, label = %q", got)
				}
				if got := decisionOptionByAction(t, d, decisionActionApprove); got.Enabled {
					t.Fatalf("approve cannot clear a change request: %+v", got)
				}
			}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := stageTrackerDecisionNeededAt(tc.it, nil, "sentinel", now)
			if tc.wantNil {
				if d != nil {
					t.Fatalf("decision = %+v, want none", d)
				}
				return
			}
			if d == nil {
				t.Fatal("no decision for a state that asks a person")
			}
			assertOfferSet(t, "present", offeringsPresent(d), tc.present)
			assertOfferSet(t, "enabled", offeringsEnabled(d), tc.enabled)
			// The rule every state is evaluated against: an offer that
			// survives the pipeline can be honoured in this state.
			for _, o := range d.Options {
				if why := decisionOfferRefusal(tc.it, o); why != "" {
					t.Errorf("offer %s cannot be honoured (%s) but was offered: %+v", o.Action, why, o)
				}
			}
			if tc.check != nil {
				tc.check(t, d)
			}
		})
	}
}

// containsText is a case-insensitive substring test for the matrix's prose
// assertions.
func containsText(s, sub string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(sub))
}

// TestDecisionOfferRulesRejectImpossibleOffers proves the rule is the guard,
// not a restatement of the builder: each impossible offer is named and the
// pipeline's prune removes or repairs it. A future builder that offers one
// fails the state matrix above.
func TestDecisionOfferRulesRejectImpossibleOffers(t *testing.T) {
	noVerdict := offeringsPR(stagelabels.NeedsDecision, modNeedsDecision)
	noVerdict.CIActivity = offeringsCI(noVerdict.Head, "unknown", 0)
	green := offeringsPR(stagelabels.ReadyForHumanMerge)
	green.CIActivity = offeringsCI(green.Head, "passing", 0)
	conflicting := offeringsPR(stagelabels.ReadyForHumanMerge, modNeedsRebase)
	conflicting.CIActivity = offeringsCI(conflicting.Head, "passing", 0)

	enabled := func(action string) StageTrackerDecisionOption {
		return decisionOption(action, action, true, "")
	}
	for _, tc := range []struct {
		name string
		it   StageTrackerItem
		o    StageTrackerDecisionOption
	}{
		{"approve without a passing verdict", noVerdict, enabled(decisionActionApprove)},
		{"merge without a passing verdict", noVerdict, enabled(decisionActionMergeNow)},
		{"queue merge on a conflicting branch", conflicting, enabled(decisionActionQueueMerge)},
		{"fix-CI label on a green head", green, StageTrackerDecisionOption{Action: decisionActionDelegate, Label: decisionNudgeFixCILabel, Enabled: true}},
	} {
		if why := decisionOfferRefusal(tc.it, tc.o); why == "" {
			t.Errorf("%s: rule accepted an offer the state cannot honour", tc.name)
		}
	}

	// The prune fails closed: an impossible approval is gone, and a delegate
	// that lost its CI failure keeps the plain label.
	d := &StageTrackerDecision{Question: "Ready to merge.", Options: []StageTrackerDecisionOption{
		enabled(decisionActionApprove),
		{Action: decisionActionDelegate, Label: decisionNudgeFixCILabel, Consequence: decisionCINudgeWhyRed + decisionNudgeFixCIConsequence, Enabled: true},
	}}
	d = decisionPruneUnsatisfiableOffers(noVerdict, d)
	if hasAction(d.Options, decisionActionApprove) {
		t.Fatalf("prune kept an approval the head cannot take: %+v", d.Options)
	}
	if got := decisionOptionByAction(t, d, decisionActionDelegate); got.Label != decisionDelegateLabel || containsText(got.Consequence, "CI is red") {
		t.Fatalf("prune left CI-failure words on a no-verdict head: %+v", got)
	}
}
