package dashboard

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The rows of hivecommons/hive#27312, as /api/stage-tracker carried them on
// 2026-12-27: a wait that ends by itself asks nobody, and an unhealthy one
// still does.
func TestStageTrackerQuietWaits(t *testing.T) {
	const repo = "hivecommons/forager"
	ago := func(d time.Duration) *time.Time {
		at := time.Now().Add(-d)
		return &at
	}
	blocked := func(number int, edit func(*StageTrackerItem)) StageTrackerItem {
		it := StageTrackerItem{Repo: repo, Number: number, Kind: "issue", Stage: 5, StageSince: ago(9 * time.Hour), CreatedAt: ago(10 * time.Hour),
			Labels: []string{"enhancement", "blocked", "stage/005-excluded"}, Modifiers: []string{modBlocked}, Bucket: repoWorkBucketFiltered}
		if edit != nil {
			edit(&it)
		}
		return it
	}
	on := func(numbers ...int) func(*StageTrackerItem) {
		return func(it *StageTrackerItem) {
			for _, n := range numbers {
				it.BlockedOn = append(it.BlockedOn, repo+"#"+strconv.Itoa(n))
			}
			it.Reason = "blocked on issue " + it.BlockedOn[0]
		}
	}
	open := func(number int) StageTrackerItem {
		return StageTrackerItem{Repo: repo, Number: number, Kind: "issue", Stage: 10, CreatedAt: ago(time.Hour), StageSince: ago(time.Hour)}
	}
	parked := func(number int) StageTrackerItem {
		return StageTrackerItem{Repo: repo, Number: number, Kind: "issue", Stage: 45, CreatedAt: ago(72 * time.Hour), StageSince: ago(72 * time.Hour),
			Reason: "parked on a person: stage/045-needs-decision", Labels: []string{"stage/045-needs-decision"}}
	}
	// A withheld tracker row presents in the Open band, not Actionable: the
	// ladder offers it to nobody (hivecommons/hive#29424).
	tracker := func(number, total, done int, edit func(*StageTrackerItem)) StageTrackerItem {
		it := StageTrackerItem{Repo: repo, Number: number, Kind: "issue", Stage: 10, CreatedAt: ago(96 * time.Hour), StageSince: ago(96 * time.Hour), IsTracker: true, Umbrella: "task-list",
			Children: &github.IssueChildren{Total: total, Completed: done}, Reason: "actionable", Modifiers: []string{"stalled"},
			Withheld: &StageTrackerWithheld{Reason: withheldReasonTracker, Short: "tracker", Detail: "Tracker / umbrella issue"}}
		if edit != nil {
			edit(&it)
		}
		return it
	}

	for _, tc := range []struct {
		name  string
		items []StageTrackerItem
		// asks: the first row needs a decision. why: what its line says.
		asks  bool
		stage string
		why   string
	}{
		{name: "blocked on an open issue (forager#562)", items: []StageTrackerItem{blocked(562, on(554)), open(554)},
			stage: simpleStageOpen, why: "Waiting for #554 to be done."},
		{name: "a chain of blocked issues (forager#564)", items: []StageTrackerItem{blocked(564, on(563)), blocked(563, on(562)), blocked(562, on(554)), open(554)},
			stage: simpleStageOpen, why: "Waiting for #554, then #562, then #563."},
		{name: "blocked on an open pull request (docs#980)", items: []StageTrackerItem{blocked(980, func(it *StageTrackerItem) {
			it.BlockedOnPR, it.Reason = &StageTrackerBlockedOnPR{Repo: repo, Number: 975, State: blockedOnPRStateOpen}, "blocked on "+repo+"#975"
		})}, stage: simpleStageOpen, why: "Waiting for #975 to be done."},
		{name: "blocked on a pull request whose state no cache knows", items: []StageTrackerItem{blocked(981, func(it *StageTrackerItem) {
			it.BlockedOnPR = &StageTrackerBlockedOnPR{Repo: repo, Number: 975}
		})}, stage: simpleStageOpen, why: "Waiting for #975 to be done."},
		{name: "blocked on an outside event (hive#24795)", items: []StageTrackerItem{blocked(24795, func(it *StageTrackerItem) {
			it.BlockedOutsideReason = stageTrackerBlockedOutsideLine("the vendor has to ship an unattended mode")
			it.blockedWait = github.BlockedWait{Event: "the vendor has to ship an unattended mode"}
			it.Reason = "blocked outside-event: the vendor has to ship an unattended mode"
		})}, stage: simpleStageOpen, why: "Waiting for the vendor has to ship an unattended mode."},
		{name: "a tracker with every child open (crux#227)", items: []StageTrackerItem{tracker(227, 12, 0, func(it *StageTrackerItem) {
			// The owner pressed Let hive decide three days ago and got "close it now".
			it.LastOperatorAction = &StageTrackerOperatorAction{Action: operatorActionLetHiveDecide, Outcome: operatorActionOutcomeApplied, At: time.Now().Add(-72 * time.Hour),
				Rule: delegatedecision.CannotDecideRule(nextStepTracker), Detail: "the hive cannot decide this: it tracks 12 child issues and 12 are still open; it moves when they close, or close it now"}
		})}, stage: simpleStageOpen, why: "Waiting for its 12 open child issues (0 of 12 done)."},
		{name: "a decomposed parent with one child left (forager#1)", items: []StageTrackerItem{tracker(1, 19, 18, func(it *StageTrackerItem) {
			it.OpenChildren, it.Reason, it.Withheld.Reason = 1, "actionable; waiting on 1 open child issue(s)", withheldReasonUmbrella
		})}, stage: simpleStageOpen, why: "Waiting for its last open child issue (18 of 19 done)."},
		{name: "what it waits for needs a decision: the row points there", items: []StageTrackerItem{blocked(137, on(23)), parked(23)},
			stage: simpleStageOpen, why: "Waiting for #23 to be done. #23 needs a decision first."},
		{name: "two issues behind one that needs a decision", items: []StageTrackerItem{blocked(138, on(137)), blocked(137, on(23)), parked(23)},
			stage: simpleStageOpen, why: "Waiting for #23, then #137. #23 needs a decision first."},

		{name: "waiting for the owner still asks (quorum-companion#153)", items: []StageTrackerItem{blocked(153, func(it *StageTrackerItem) {
			it.BlockedOwnerReason = "needs an owner action: owner must create the self-signed certificate"
			it.blockedWait = github.BlockedWait{Event: "owner must create the self-signed certificate", Owner: true}
		})}, asks: true, stage: simpleStageOpen, why: "Waiting for you"},
		{name: "blocked and nothing says why", items: []StageTrackerItem{blocked(9, nil)},
			asks: true, stage: simpleStageOpen, why: github.BlockedReasonUnknown},
		{name: "the pull request it waits for merged and the block is still on", items: []StageTrackerItem{blocked(982, func(it *StageTrackerItem) {
			it.BlockedOnPR = &StageTrackerBlockedOnPR{Repo: repo, Number: 975, State: blockedOnPRStateMerged}
		})}, asks: true, stage: simpleStageOpen, why: "Waiting for #975 to be done. That pull request is merged and this issue is still blocked."},
		{name: "a wait past the age limit (hive#26991)", items: []StageTrackerItem{blocked(562, func(it *StageTrackerItem) {
			on(554)(it)
			it.StageSince = ago(blockedWaitAskAfter + 25*time.Hour)
		}), open(554)}, asks: true, stage: simpleStageOpen, why: "Waiting for #554 to be done. It has waited 15 days."},
		{name: "two issues that wait for each other (hive#26991)", items: []StageTrackerItem{blocked(11, on(12)), blocked(12, on(11))},
			asks: true, stage: simpleStageOpen, why: "Waiting for #12, which waits for this issue. Neither moves until one is unblocked."},
		{name: "a tracker that names no children still asks", items: []StageTrackerItem{tracker(228, 0, 0, func(it *StageTrackerItem) { it.Children = nil })},
			asks: true, stage: simpleStageOpen, why: "A tracker, not work an agent can take"},
		{name: "a tracker whose children are all closed asks to close it", items: []StageTrackerItem{tracker(229, 4, 4, func(it *StageTrackerItem) {
			it.finishedParentWhy = "Closing finished parents is switched off for this repository."
		})}, asks: true, stage: simpleStageOpen},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := consistencyApply(tc.items...)
			for _, row := range resp.Items {
				consistencyInvariants(t, tc.name, row)
			}
			row := resp.Items[0]
			s := row.Simple
			if s.NeedsDecision != tc.asks || s.Stage != tc.stage {
				t.Fatalf("row = %+v, want needs_decision %v in %q", *s, tc.asks, tc.stage)
			}
			if tc.why != "" && !strings.HasPrefix(s.Why, tc.why) {
				t.Fatalf("why = %q, want %q", s.Why, tc.why)
			}
			if strings.ContainsAny(s.Why, "@\u2014\u2013") {
				t.Fatalf("why = %q carries a mention or a long dash", s.Why)
			}
			if tc.asks {
				if !stageTrackerOffersDecision(row.DecisionNeeded) {
					t.Fatalf("a row that asks offers nothing to press: %+v", row.DecisionNeeded)
				}
				return
			}
			if s.Marker != simpleMarkerBlocked || !s.Blocked || s.Fact != simpleFactBlocked || s.Why != tc.why || len(s.Actions) != 0 || s.Answer != "" {
				t.Fatalf("row = %+v, want the blocked marker and its one line", *s)
			}
			if row.WaitingOnYou || row.nextStep != nil {
				t.Fatalf("waiting_on_you=%v next step %+v on a row nobody decides", row.WaitingOnYou, row.nextStep)
			}
			for _, w := range resp.WaitingOnHuman.Items {
				if w.Number == row.Number {
					t.Fatalf("listed as waiting on a person: %+v", resp.WaitingOnHuman.Items)
				}
			}
			for _, rule := range []string{conflictRuleNextStepNoControl, conflictRuleActionableIdle, conflictRuleBlockedUnexplained} {
				if n := resp.Consistency.ByRule[rule]; n != 0 {
					t.Fatalf("%s counted %d times: a quiet wait contradicts nothing", rule, n)
				}
			}
		})
	}
}

// Of the rows above only the blocker asks: one question, not one per issue
// behind it.
func TestStageTrackerQuietWaitAsksOnceOnTheBlocker(t *testing.T) {
	const repo = "hivecommons/forager"
	old := time.Now().Add(-72 * time.Hour)
	items := []StageTrackerItem{
		{Repo: repo, Number: 23, Kind: "issue", Stage: 45, CreatedAt: &old, StageSince: &old, Reason: "parked on a person: stage/045-needs-decision"},
	}
	for n := 137; n < 142; n++ {
		before := n - 1
		if n == 137 {
			before = 23
		}
		items = append(items, StageTrackerItem{Repo: repo, Number: n, Kind: "issue", Stage: 5, CreatedAt: &old, StageSince: &old, Modifiers: []string{modBlocked}, BlockedOn: []string{repo + "#" + strconv.Itoa(before)}})
	}
	resp := consistencyApply(items...)
	if resp.WaitingOnHuman.Count != 1 || resp.WaitingOnHuman.Items[0].Number != 23 {
		t.Fatalf("waiting on a person = %+v, want #23 alone", resp.WaitingOnHuman.Items)
	}
}

// hivecommons/docs#980: a worker said "blocked: waiting on open PR #975" and
// the row, which already waited for that pull request, asked the owner what to
// do next.
func TestABlockedReportOnAnIssueThatWaitsForAnOpenItemAsksNobody(t *testing.T) {
	const key = "myorg/repo1#7"
	for _, tc := range []struct {
		name string
		edit func(*StageTrackerItem)
		asks bool
	}{
		{"waits for an open pull request", func(it *StageTrackerItem) {
			it.BlockedOnPR = &StageTrackerBlockedOnPR{Repo: "myorg/repo1", Number: 6, State: blockedOnPRStateOpen}
		}, false},
		{"waits for an open issue", func(it *StageTrackerItem) { it.BlockedOn = []string{"myorg/repo1#6"} }, false},
		{"that pull request merged", func(it *StageTrackerItem) {
			it.BlockedOnPR = &StageTrackerBlockedOnPR{Repo: "myorg/repo1", Number: 6, State: blockedOnPRStateMerged}
		}, true},
		{"waited past the age limit", func(it *StageTrackerItem) {
			since := time.Now().Add(-2 * blockedWaitAskAfter)
			it.BlockedOn, it.StageSince = []string{"myorg/repo1#6"}, &since
		}, true},
		{"names nothing the board knows", func(*StageTrackerItem) {}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub, it := issueFindingServer(t, &stallFallbackGH{})
			upstreamOfTheOneRule(s)
			it.Stage, it.Labels, it.Modifiers = stagelabels.Excluded.Number(), []string{"blocked"}, []string{modBlocked}
			tc.edit(&it)
			hub.completedMu.Lock()
			hub.noWorkVerdicts[key] = noWorkVerdictRecord{RecordedAt: time.Now().Add(-time.Hour), SuppressHours: 168, Blocked: true, Reason: "waiting on open PR myorg/repo1#6 to merge"}
			hub.completedMu.Unlock()
			items := []StageTrackerItem{it}
			s.stageTrackerApplyWorkerFindings(items, time.Now())
			if asked := items[0].workerFinding != ""; asked != tc.asks {
				t.Fatalf("worker finding = %q, want asked %v", items[0].workerFinding, tc.asks)
			}
			resp := StageTrackerResponse{Items: items}
			s.stageTrackerApplyConsistency(&resp)
			if got := resp.Items[0].Simple; got.NeedsDecision != tc.asks {
				t.Fatalf("row = %+v, want needs_decision %v", *got, tc.asks)
			}
		})
	}
}
