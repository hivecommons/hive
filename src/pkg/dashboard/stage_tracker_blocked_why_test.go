package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// The sentence on the row is made from the board's own links and what the issue
// says, and a chain names what comes first.
func TestStageTrackerBlockedWhyOnRows(t *testing.T) {
	const repo = "hivecommons/forager"
	blocked := func(number int, on []string, wait github.BlockedWait) StageTrackerItem {
		return StageTrackerItem{Repo: repo, Number: number, Kind: "issue", Stage: 5, Modifiers: []string{modBlocked}, Labels: []string{"blocked"}, BlockedOn: on, blockedWait: wait}
	}
	says := func(number int) github.BlockedWait {
		return github.BlockedWait{Refs: []github.BlockedRef{{Repo: repo, Number: number}}}
	}
	items := func(first bool) []StageTrackerItem {
		out := []StageTrackerItem{
			blocked(336, []string{repo + "#335"}, github.BlockedWait{}),
			blocked(337, nil, says(336)),
			blocked(338, []string{repo + "#337"}, github.BlockedWait{}),
			blocked(400, nil, says(399)), // the issue it names is no longer open
		}
		if first {
			out = append(out, StageTrackerItem{Repo: repo, Number: 335, Kind: "issue", Stage: 10})
		}
		return out
	}
	resp := consistencyApply(items(true)...)
	for i, want := range []string{"Waiting for #335 to be done.", "Waiting for #335, then #336.", "Waiting for #335, then #336, then #337.", github.BlockedReasonUnknown} {
		s := resp.Items[i].Simple
		if s.Why != want || !s.Blocked || s.Fact != simpleFactBlocked {
			t.Errorf("#%d = %+v, want %q", resp.Items[i].Number, *s, want)
		}
	}
	if n := resp.Consistency.ByRule[conflictRuleBlockedUnexplained]; n != 1 {
		t.Errorf("blocked without a reason = %d, want 1 (%v)", n, resp.Consistency.ByRule)
	}

	// Held and blocked shows hold.
	held := items(true)[1]
	held.Hold, held.Modifiers = &StageTrackerHold{By: "ann", Pill: "Held by @ann"}, []string{modHold, modBlocked}
	if s := consistencyApply(held).Items[0].Simple; s.Fact != simpleFactHold || s.Marker != simpleMarkerHold || s.Blocked {
		t.Errorf("held and blocked = %+v, want hold", *s)
	}
}

// The hive's answer is the sentence the row already shows.
func TestStageTrackerBlockedAnswerIsTheRowsSentence(t *testing.T) {
	// Past the age limit, so the row asks (stage_tracker_quiet_wait.go).
	since := time.Now().Add(-2 * blockedWaitAskAfter)
	it := StageTrackerItem{Repo: "acme/api", Number: 7, Kind: "issue", Stage: 5, StageSince: &since, Modifiers: []string{modBlocked}, BlockedOn: []string{"acme/api#42"}}
	const why = "Waiting for #42 to be done."
	if asked := consistencyApply(it).Items[0].Simple; !asked.NeedsDecision || !strings.HasPrefix(asked.Why, why) {
		t.Fatalf("an overdue wait = %+v, want it asked", *asked)
	}
	it.LastOperatorAction = &StageTrackerOperatorAction{Action: operatorActionLetHiveDecide, Outcome: operatorActionOutcomeApplied, At: time.Now(),
		Rule: "owner-must-choose-blocked", Detail: "the hive cannot decide this: " + nextStepBlockedAnswer(why)}
	if s := consistencyApply(it).Items[0].Simple; s.Answer != why || s.Why != why {
		t.Errorf("answer %q beside %q", s.Answer, s.Why)
	}
}

// A held or blocked row carries neither work mark and counts for no rule.
func TestStageTrackerParkedRowsOweNoWorkAnswer(t *testing.T) {
	for _, mod := range []string{modHold, modBlocked} {
		for _, stage := range []int{trackerNumberFixing, trackerNumberReviewPending} {
			it := consistencyPR(stage, "passing", "unassigned")
			it.Modifiers = []string{mod}
			resp := consistencyApply(it)
			if !resp.Items[0].Simple.parked() {
				continue // the worker's step outranks the label here
			}
			for _, rule := range []string{conflictRuleWorkUnanswered, conflictRuleReviewUnanswered, conflictRuleUnworked, conflictRuleUnreviewed} {
				if n := resp.Consistency.ByRule[rule]; n != 0 {
					t.Errorf("%s at %d counts as %s", mod, stage, rule)
				}
			}
		}
	}
}

// hivecommons/forager#380: the same blocker under two spellings is one.
func TestStageTrackerBlockedWhyNamesABlockerOnce(t *testing.T) {
	it := StageTrackerItem{Repo: "hivecommons/forager", Number: 380, Kind: "issue", Stage: 5, Modifiers: []string{modBlocked}, BlockedOn: []string{"forager#354", "hivecommons/forager#354"}}
	if why := consistencyApply(it).Items[0].Simple.Why; why != "Waiting for #354 to be done." {
		t.Errorf("why = %q", why)
	}
}
