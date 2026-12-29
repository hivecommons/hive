package dashboard

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// Every Open row that is not moving says what it waits for, in one
// line, and its chevron says no word but "blocked" for it. The shapes are the ones an owner found as a bare "Open", or as "on
// offer" while a label kept every worker away (2026-12-29).
func TestAnOpenRowSaysWhatItWaitsFor(t *testing.T) {
	since := time.Now().Add(-3*time.Hour - time.Minute)
	issue := func(stage int, labels []string, change func(*StageTrackerItem)) StageTrackerItem {
		it := StageTrackerItem{Repo: "acme/api", Number: 7, Kind: "issue", Stage: stage, Labels: labels, StageSince: &since}
		if stageTrackerHasLabel(labels, github.BlockedLabel) {
			it.Modifiers = []string{modBlocked}
		}
		if change != nil {
			change(&it)
		}
		return it
	}
	report := func(text string) func(*StageTrackerItem) {
		return func(it *StageTrackerItem) {
			it.workerBlocked, it.workerFinding = text, "A worker says this issue is blocked: "+text+". Say what to do next, or close it?"
			it.DecisionNeeded = decisionForWorkerFinding(*it, it.workerFinding, false)
		}
	}
	outside := func(reason string) func(*StageTrackerItem) {
		return func(it *StageTrackerItem) {
			stageTrackerApplyBlockedReason(it, it.Repo, "", "blocked outside-event: "+reason, false, "", nil)
		}
	}
	for name, tc := range map[string]struct {
		it        StageTrackerItem
		fact, why string
	}{
		"a dated outside event": {issue(5, []string{"blocked"}, outside("no owner for the enforcement phases (the hive checks again on 2099-06-29)")),
			"blocked", "Waiting until 29 Jun 2099: no owner for the enforcement phases."},
		"a worker's report that names a date": {issue(5, []string{"blocked"}, report("a named owner, or the 2099-06-29 re-decide date, whichever comes first")),
			"blocked", "Waiting until 29 Jun 2099: a named owner, or the 2099-06-29 re-decide date, whichever comes first."},
		"a worker's report without one": {issue(5, []string{"blocked"}, report("the test needs a real cluster")),
			"blocked", "A worker says this issue is blocked: the test needs a real cluster."},
		"blocked, and nothing says why": {issue(5, []string{"blocked"}, nil), "blocked", github.BlockedReasonUnknown},
		"done, and the hive is checking it": {issue(5, []string{"help wanted", "hive/already-done", "hive/likely-done"}, func(it *StageTrackerItem) {
			it.verifyPending, it.mergedCover = true, "#5"
		}), "", "Merged #5 covers this. The hive is checking whether to close it."},
		"withheld from workers": {issue(0, nil, func(it *StageTrackerItem) {
			it.Withheld = &StageTrackerWithheld{Reason: contributorAdmissionReasonOwnerGrace, Short: "its owner has it first"}
		}), "", "Waiting: no worker is offered it: its owner has it first"},
		"on offer": {issue(0, nil, func(it *StageTrackerItem) { it.returnedTurns = 2 }), "", "On offer to workers for 3 h. 2 workers gave it back."},
	} {
		eachRuleMode(t, name, tc.it, func(s StageTrackerSimple) string {
			switch {
			case s.NeedsDecision:
				return "want nobody asked"
			case s.Stage != simpleStageOpen || s.Fact != tc.fact:
				return "want the chevron fact " + strconv.Quote(tc.fact)
			case s.Why != tc.why || s.Outcome.Line != tc.why:
				return "want the line " + tc.why
			case (tc.fact == "blocked") != strings.HasPrefix(s.Outcome.State, "waiting-outside"):
				return "a blocked issue is never counted as moving"
			}
			return ""
		})
	}
}
