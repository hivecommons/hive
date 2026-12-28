package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/evidence"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// A review that found nothing to change reads "passed" while only the security
// sign-off is owed, and never while CI is red or a reviewer's change request
// stands. The approval is the one action that clears the flag as well.
func TestStageTrackerSecuritySignOff(t *testing.T) {
	flagged := func(state string, edit func(*StageTrackerItem)) StageTrackerItem {
		it := consistencyPR(trackerNumberNeedsDecision, "passing", state)
		it.NeedsHuman, it.SentinelAlert = true, true
		it.HumanGate = &StageTrackerHumanGate{Reasons: []string{gateReasonDecision, gateReasonSentinel}}
		if edit != nil {
			edit(&it)
		}
		return it
	}
	routed := func(edit func(*StageTrackerItem)) StageTrackerItem {
		return flagged(reviewStateHumanDecision, func(it *StageTrackerItem) {
			it.SentinelAlert, it.HumanGate = false, &StageTrackerHumanGate{Reasons: []string{gateReasonReview}}
			it.ReviewActivity.securitySignOff = true
			if edit != nil {
				edit(it)
			}
		})
	}
	for _, tc := range []struct {
		name        string
		item        StageTrackerItem
		stage, fact string
		security    bool
	}{
		{"approved, flagged by the security check", flagged(reviewStateApproved, nil), simpleStageReview, simpleFactPassed, true},
		{"the security review hands it to a person", routed(nil), simpleStageReview, simpleFactPassed, true},
		{"flagged, and the review asks something else", flagged(reviewStateHumanDecision, nil), simpleStageReview, simpleFactAsksPerson, false},
		{"approved, a person needed for something else", flagged(reviewStateApproved, func(it *StageTrackerItem) { it.SentinelAlert = false }), simpleStageReview, simpleFactPassed, false},
		{"the alert is only a notice", flagged(reviewStateApproved, func(it *StageTrackerItem) { it.SentinelNotice = true }), simpleStageReview, simpleFactPassed, false},
		{"a reviewer requested changes", flagged(reviewStateApproved, func(it *StageTrackerItem) { it.ChangesRequestedBy = []string{"ann"} }), simpleStageReview, simpleFactAsksPerson, false},
		{"a reviewer requested changes on a head security handed over", routed(func(it *StageTrackerItem) { it.ChangesRequestedBy = []string{"ann"} }), simpleStageReview, simpleFactAsksPerson, false},
		{"CI is red", flagged(reviewStateApproved, func(it *StageTrackerItem) { it.CIActivity = consistencyActivity("failing") }), simpleStagePR, simpleFactRed, false},
	} {
		s := consistencyApply(tc.item).Items[0].Simple
		if s.Stage != tc.stage || s.Fact != tc.fact || s.SecuritySignOff != tc.security {
			t.Errorf("%s: %q %q security=%v, want %q %q security=%v", tc.name, s.Stage, s.Fact, s.SecuritySignOff, tc.stage, tc.fact, tc.security)
		}
		want := decisionActionApprove
		if tc.fact == simpleFactRed {
			want = "" // the approval would clear the flag on a red head
		}
		if s.NeedsDecision && s.Approve != want {
			t.Errorf("%s: approve = %q, want %q", tc.name, s.Approve, want)
		}
	}
}

// Only a verdict whose one open point is the security hand-off is a sign-off.
func TestTrackerAggregateSecuritySignOff(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	pr := github.PullRequest{Repo: "acme/api", Number: 7, HeadSHA: consistencyHead}
	for _, tc := range []struct {
		name string
		edit func(*review.Aggregate)
		want bool
	}{
		{"security alone hands it over", func(*review.Aggregate) {}, true},
		{"another perspective does too", func(a *review.Aggregate) {
			a.Perspectives[review.PerspectiveCorrectness] = review.VerdictRequiresHuman
		}, false},
		{"another perspective wants changes", func(a *review.Aggregate) {
			a.Perspectives[review.PerspectiveCorrectness] = review.VerdictChangesRequested
		}, false},
		{"the review reported a finding", func(a *review.Aggregate) { a.Findings = []review.PerspectiveFinding{{}} }, false},
		{"the review asks a question", func(a *review.Aggregate) { a.DecisionRequested, a.DecisionQuestion = true, "Is it wanted?" }, false},
		{"security did not hand it over", func(a *review.Aggregate) { a.SecurityRoutedToPerson = false }, false},
	} {
		agg := review.Aggregate{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, Verdict: review.VerdictRequiresHuman, RequiresHuman: true, SecurityRoutedToPerson: true, RecordedAt: now,
			Perspectives: map[review.Perspective]review.Verdict{review.PerspectiveCorrectness: review.VerdictApprove, review.PerspectiveSecurity: review.VerdictRequiresHuman}}
		tc.edit(&agg)
		bundle := &evidence.Bundle{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, UpdatedAt: now,
			Verdicts: []evidence.Verdict{{Perspective: "security", Verdict: "requires_human", RecordedAt: now}}}
		if got := stageTrackerReviewActivity(pr, bundle, &agg, review.DispatchState{}, nil, now); got.State != reviewStateHumanDecision || got.securitySignOff != tc.want {
			t.Errorf("%s: state %q, security sign-off %v, want %v", tc.name, got.State, got.securitySignOff, tc.want)
		}
	}
}

// A pull request is drawn under the issue it closes, not under a lower-numbered
// one it only mentions.
func TestStageTrackerPRIsDrawnUnderTheIssueItCloses(t *testing.T) {
	issue := func(n int) StageTrackerItem { return StageTrackerItem{Repo: "acme/api", Number: n, Kind: "issue"} }
	pr := func(links ...StageTrackerLinkedIssue) StageTrackerItem {
		return StageTrackerItem{Repo: "acme/api", Number: 7, Kind: "pr", LinkedIssues: links}
	}
	refs := func(n int) StageTrackerLinkedIssue {
		return StageTrackerLinkedIssue{Number: n, Via: github.PRLinkViaRefs}
	}
	closes := func(n int) StageTrackerLinkedIssue { return StageTrackerLinkedIssue{Number: n} }
	for _, tc := range []struct {
		name string
		pr   StageTrackerItem
		want int
	}{
		{"closes the higher, mentions the lower", pr(closes(4), refs(3)), 4},
		{"closes the lower, mentions the higher", pr(closes(3), refs(4)), 3},
		{"closes both", pr(closes(4), closes(3)), 3},
		{"mentions both", pr(refs(4), refs(3)), 3},
	} {
		for _, order := range [][2]int{{3, 4}, {4, 3}} {
			links := append([]StageTrackerLinkedIssue(nil), tc.pr.LinkedIssues...)
			items := []StageTrackerItem{issue(order[0]), issue(order[1]), tc.pr}
			items[2].LinkedIssues = links
			stageTrackerResolveLinkedPRs(items, nil)
			if items[2].NestedUnder != tc.want {
				t.Errorf("%s, issues listed %v: drawn under #%d, want #%d", tc.name, order, items[2].NestedUnder, tc.want)
			}
		}
	}
}

// A question on a pull request is asked on exactly one row, whichever issue it
// is drawn under, and one that no row can ask is counted.
func TestStageTrackerPRQuestionIsDrawnSomewhere(t *testing.T) {
	asking := func(number, under int) StageTrackerItem {
		it := consistencyPR(trackerNumberNeedsDecision, "passing", reviewStateApproved)
		it.Number, it.NestedUnder, it.NeedsHuman = number, under, true
		return it
	}
	issue := func(number int, prs ...StageTrackerLinkedPR) StageTrackerItem {
		return StageTrackerItem{Repo: "acme/api", Number: number, Kind: "issue", Stage: 40, Mirrored: true, LinkedPRs: prs}
	}
	at := func(number, under int) StageTrackerLinkedPR {
		return StageTrackerLinkedPR{Number: number, Stage: trackerNumberNeedsDecision, DrawnUnder: under}
	}

	// #3 speaks for #8; #7 is drawn under #3 too, and only #4 speaks for it.
	resp := consistencyApply(issue(3, at(8, 3), at(7, 3)), issue(4, at(7, 3)), asking(8, 3), asking(7, 3))
	if s := resp.Items[0].Simple; s.PR != 8 || !s.NeedsDecision {
		t.Fatalf("#3 = %+v, want the question of #8", s)
	}
	if s := resp.Items[1].Simple; s.PR != 7 || !s.NeedsDecision || s.Approve == "" {
		t.Fatalf("#4 = %+v, want the question of #7 with its button", s)
	}
	if n := resp.Consistency.ByRule[conflictRuleAskNotDrawn]; n != 0 {
		t.Fatalf("counted %d missing questions, want none", n)
	}

	// Without #4 nobody speaks for #7.
	resp = consistencyApply(issue(3, at(8, 3), at(7, 3)), asking(8, 3), asking(7, 3))
	if n := resp.Consistency.ByRule[conflictRuleAskNotDrawn]; n != 1 {
		t.Fatalf("counted %d missing questions, want 1: %+v", n, resp.Consistency)
	}

	// A held issue is a person's choice, not a missing question.
	held := issue(3, at(7, 3))
	held.Hold, held.Modifiers = &StageTrackerHold{Pill: "waits for the vendor"}, []string{modHold}
	resp = consistencyApply(held, asking(7, 3))
	if s := resp.Items[0].Simple; s.NeedsDecision || s.Marker != simpleMarkerHold || resp.Consistency.ByRule[conflictRuleAskNotDrawn] != 0 {
		t.Fatalf("held issue = %+v, %+v; want the hold alone", s, resp.Consistency)
	}
}
