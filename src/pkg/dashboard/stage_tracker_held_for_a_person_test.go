package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

const forkRefusedParkReason = stagelabels.LaneReasonAdoptionStalledPrefix + stagelabels.AdoptBlockedForkRehomeRefused

// ruledRow runs the one rule and the waiting list over one pull request row.
func ruledRow(it StageTrackerItem) (StageTrackerItem, []StageTrackerWaitingItem) {
	s := newTestServer()
	s.deps = &Dependencies{Config: testConfigForAskPolicy()}
	resp := &StageTrackerResponse{Items: []StageTrackerItem{it}}
	s.stageTrackerApplyAskPolicy(resp)
	stageTrackerAlignWaiting(resp)
	return resp.Items[0], resp.WaitingOnHuman.Items
}

// hivecommons/hive#29193: projectbluefin/utah#2526 was held by a cancelled
// optional run and read "In the merge queue: it is ready", off the waiting list.
func TestAFailedOptionalRunIsListedAndNeverReady(t *testing.T) {
	row := func(reason string) StageTrackerItem {
		return StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 2526, Head: "573096c", hiveAuthored: true,
			Stage: stagelabels.AwaitingMergeAdmission.Number(), Reason: reason,
			CIActivity:     &StageTrackerActivity{Head: "573096c", State: "passing", ChecksTotal: 2, ChecksPassed: 2},
			ReviewActivity: &StageTrackerActivity{Head: "573096c", State: reviewStateApproved},
			Simple:         &StageTrackerSimple{Stage: simpleStageMerge}}
	}
	got, waits := ruledRow(row("ci-failed-run:Build Utah=cancelled"))
	o := got.Simple.Outcome
	if o == nil || o.State != string(askpolicy.StateOwnerWait) || !strings.Contains(o.Line, "Build Utah=cancelled") || strings.Contains(got.Simple.Why, "ready") {
		t.Fatalf("row = %+v, outcome %+v; want it waiting for a person with the run named", *got.Simple, o)
	}
	if !got.WaitingOnYou || len(waits) != 1 || waits[0].Number != 2526 || got.Simple.NeedsDecision {
		t.Fatalf("waiting = %+v, on you %v, decision %v; want it listed with nothing to press", waits, got.WaitingOnYou, got.Simple.NeedsDecision)
	}
	// The hive's own re-run is a wait on the hive.
	if got, waits = ruledRow(row("ci-rerun:running")); got.WaitingOnYou || len(waits) != 0 {
		t.Fatalf("a re-run the hive started is listed: %+v", waits)
	}
}

// hivecommons/hive#29176: hive#28963, a security-flagged fork, read "the hive
// takes it over on its next sweep" for hours while the engine refused it.
func TestARefusedForkTakeoverIsNeverPromised(t *testing.T) {
	now := time.Date(2026, 12, 31, 13, 23, 0, 0, time.UTC)
	quiet := now.Add(-12 * time.Hour)
	base := func(edit func(*StageTrackerItem)) StageTrackerItem {
		it := StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 28963, Head: "abc", Author: "sam", AuthorKind: authorKindClanker,
			FromFork: true, MaintainerCanModify: true, Stage: stagelabels.NeedsDecision.Number(), Reason: forkRefusedParkReason, baseConflict: true,
			Work: &StageTrackerWork{Idle: workIdleNobody, LastProgressAt: &quiet}, Simple: &StageTrackerSimple{Stage: simpleStagePR, Fact: simpleFactConflicts}}
		if edit != nil {
			edit(&it)
		}
		return it
	}
	facts := prWaitFacts{now: now, clock: stageTrackerAdoptionClock{Enabled: true}}
	for _, tc := range []struct {
		name string
		edit func(*StageTrackerItem)
		want automerge.ForkTakeoverGuard
	}{
		{"the security flag", func(it *StageTrackerItem) { it.SentinelAlert = true }, automerge.ForkTakeoverSentinel},
		{"the flag on a row back with its author", func(it *StageTrackerItem) {
			it.SentinelAlert, it.Stage, it.Reason = true, stagelabels.ReturnedToContributor.Number(), "conflicting"
		}, automerge.ForkTakeoverSentinel},
		{"a locked fork", func(it *StageTrackerItem) { it.MaintainerCanModify = false }, automerge.ForkTakeoverMaintainerEdits},
		{"a workflow change", func(it *StageTrackerItem) { it.WorkflowPath = true }, automerge.ForkTakeoverWorkflowFiles},
		{"nothing holds it", nil, ""},
		{"a notice that blocks nothing", func(it *StageTrackerItem) {
			it.SentinelAlert, it.SentinelNotice, it.Stage = true, true, stagelabels.ReturnedToContributor.Number()
		}, ""},
	} {
		it := base(tc.edit)
		if got := stageTrackerTakeoverRefused(it); got != tc.want {
			t.Errorf("%s: guard = %q, want %q", tc.name, got, tc.want)
			continue
		}
		w := stageTrackerPRWaitOf(it, *it.Simple, facts)
		if refused := w != nil && w.State == prWaitStuck && w.Deadline == nil && strings.Contains(w.For, tc.want.Words()); refused != (tc.want != "") {
			t.Errorf("%s: pr_wait = %+v", tc.name, w)
		}
	}

	got, waits := ruledRow(base(func(it *StageTrackerItem) { it.SentinelAlert = true }))
	if o := got.Simple.Outcome; o == nil || !strings.Contains(o.Line, "security flag") || got.Simple.NeedsDecision || len(waits) != 1 {
		t.Fatalf("flagged row = %+v, waits %+v; want the flag named, listed, and no approval offered", got.Simple.Outcome, waits)
	}
}

// A row parked at 085 for its fork shows whether its author's relay is there.
func TestAForkRefusedParkShowsItsAuthorsPresence(t *testing.T) {
	it := StageTrackerItem{Kind: "pr", Author: "sam", AuthorKind: authorKindClanker, Head: "abc", Stage: stagelabels.NeedsDecision.Number(), Reason: forkRefusedParkReason}
	if got := stageTrackerWaitingOn(it, stagelabels.NeedsDecision); got != "sam" {
		t.Fatalf("presence is read for %q, want sam", got)
	}
	online := func(string) (automerge.ContributorPresence, bool) {
		return automerge.ContributorPresence{Registered: true, Online: true}, true
	}
	if p := stageTrackerPresenceFor(it, "sam", stagelabels.NeedsDecision, stagelabels.Record{}, true, online, stageTrackerAdoptionClock{Enabled: true}, time.Now()); p == nil || p.State != presenceStateOnline || p.AdoptAt != nil {
		t.Fatalf("presence = %+v, want online with no takeover time", p)
	}
	it.Reason = "merge-refused:review-required"
	if got := stageTrackerWaitingOn(it, stagelabels.NeedsDecision); got != "" {
		t.Fatalf("another 085 park waits on %q, want nobody named", got)
	}
}
