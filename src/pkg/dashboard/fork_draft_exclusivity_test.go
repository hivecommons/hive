package dashboard

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A contributor without push access leaves its draft on a branch of its fork.
// Measured on 2026-12-28: draft hivecommons/forager#727 was being finished
// from the fix queue while two more relays, one after the other, had its
// issue #695. The one-worker rule for a draft and its issue
// (draft_worker_exclusivity.go) only covered drafts on the repository's own
// branches.

// forkDraftTestFacts is draft #202 of the unfinished-draft tests, left on a
// branch of a contributor's fork.
func forkDraftTestFacts(updated time.Time) unfinishedDraftFacts {
	facts := unfinishedDraftTestFacts(updated)
	facts.HeadRepo = "carol/repo1"
	return facts
}

// While a relay finishes a fork's draft from the fix queue, its issue is not
// handed out, also when a person opened the draft without a hive task.
func TestForkDraftBeingFixedWithholdsItsIssue(t *testing.T) {
	personal := forkDraftTestFacts(time.Now().Add(-24 * time.Hour))
	personal.Body = "Fixes #101. My own work in progress."
	for name, facts := range map[string]unfinishedDraftFacts{
		"a hive task's draft": forkDraftTestFacts(time.Now().Add(-24 * time.Hour)),
		"a person's draft":    personal,
	} {
		t.Run(name, func(t *testing.T) {
			hub, _ := unfinishedDraftTestHub(t, facts)
			hub.fixPushAccessHook = fixAccessByLogin(nil, fixAccessAllowed)
			hub.fixPRStateHook = func(context.Context, string, int) (fixPRState, string, error) {
				return fixPRStateOpen, "", nil
			}
			fixer := fixConn(hub, "fixer", fixCaps(capFixPRInterrupt), time.Now())
			if !hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "myorg/repo1", Number: 202, HeadSHA: "abc", Author: "carol", OpenedAt: time.Now().Add(-time.Hour)}) {
				t.Fatal("setup: draft #202 was not queued")
			}
			wantHandedIssue(t, "the fixer", hub.selectFixOnlyTask(fixer), 202)

			msg := hub.selectTask(unfinishedDraftTestRelay("outsider", "c-fork-outsider"))
			if got := unfinishedDraftTestType(msg); got != "task_unavailable" {
				t.Fatalf("a relay is finishing the fork's draft #202 from the fix queue, but its issue #101 was handed to a second worker: got %s, want task_unavailable", got)
			}
			if !strings.Contains(msg.Message, "draft pull request #202") || !strings.Contains(msg.Message, "fixer") {
				t.Errorf("the refusal must name the draft and who is on it, got %q", msg.Message)
			}
		})
	}
}

// The other way round: while a relay works the issue, a contributor's draft
// that covers it is not booked from the fix queue or the role-work lane.
func TestForkDraftWhoseIssueIsBeingWorkedIsNotHandedOut(t *testing.T) {
	const issue = 26980
	s, hub := laneReworkTestServer(t, nil)
	s.deps.IssueClaimed = func(_ string, number int) (ghpkg.IssueClaim, bool) {
		return ghpkg.IssueClaim{Repo: oneFixerRepo, Issue: issue, PRRepo: oneFixerRepo, PRNumber: oneFixerPR,
			PRState: ghpkg.PRStateOpen, Closing: true, NeverMerges: true}, number == issue
	}
	worker := laneReworkScanner(hub, laneReworkOther)
	worker.currentTask = &WSTaskAssign{TaskID: "ct-fork-draft-issue", Kind: "issue", Repo: oneFixerRepo, Number: issue}

	queued := []fixqueue.Item{{Repo: oneFixerRepo, Number: oneFixerPR, Cause: fixqueue.Cause{Signature: stagelabels.LaneReasonDraftIdle}}}
	takeable := func() map[string]fixTake { return map[string]fixTake{queued[0].Key(): fixTakeOwn} }
	if got := hub.withoutLaneHeldFixes(takeable(), queued); len(got) != 0 {
		t.Errorf("a relay is working issue #%d, but its queued draft #%d is still offered to a second relay: takeable = %v", issue, oneFixerPR, got)
	}
	unlock, free := hub.lockFixersForDispatch(queued, fixerAsker{})
	unlock()
	if free {
		t.Errorf("a relay is working issue #%d, but its queued draft #%d was free to book", issue, oneFixerPR)
	}
	msg, filtered := hub.selectLaneReworkTask(laneReworkScanner(hub, laneReworkAuthor), laneReworkLate)
	if msg == nil || msg.Number != oneFixerOther {
		t.Errorf("a relay is working issue #%d, so the lane must hand out #%d and not its draft #%d: got %+v (filtered %v)", issue, oneFixerOther, oneFixerPR, msg, filtered)
	}

	// The issue's task ends: the draft is offered again.
	worker.mu.Lock()
	worker.currentTask = nil
	worker.mu.Unlock()
	if got := hub.withoutLaneHeldFixes(takeable(), queued); len(got) != 1 {
		t.Errorf("after the issue's task ended the draft is still withheld: takeable = %v", got)
	}
	unlock, free = hub.lockFixersForDispatch(queued, fixerAsker{})
	unlock()
	if !free {
		t.Error("after the issue's task ended the draft cannot be booked")
	}
}

// The hive takes over a contributor's draft that nobody moves and hands it to
// a worker. Until then its issue is not handed out as fresh work: that worker
// could not open a pull request, because the draft covers the issue. Detailed
// mode takes drafts over through the hive-authored rework lane, which is on
// by default, so both workflow modes run the clock (issue #29304).
func TestForkDraftWaitingForTakeoverWithholdsItsIssue(t *testing.T) {
	for name, simple := range map[string]bool{
		"simple workflow":   true,
		"detailed workflow": false,
	} {
		t.Run(name, func(t *testing.T) {
			hub, s := unfinishedDraftTestHubWithServer(t, forkDraftTestFacts(time.Now().Add(-50*time.Minute)))
			simpleMode(s, simple)
			msg := hub.selectTask(unfinishedDraftTestRelay("outsider", "c-fork-outsider"))
			if got := unfinishedDraftTestType(msg); got != "task_unavailable" {
				t.Fatalf("the fork's draft #202 moved 50 minutes ago and the hive will take it over, but its issue #101 was handed out as fresh work: got %s, want task_unavailable", got)
			}
			if !strings.Contains(msg.Message, "draft pull request #202 from a contributor's fork") {
				t.Errorf("the refusal must name the draft, got %q", msg.Message)
			}
		})
	}
}

// The wait ends: a draft the hive did not take over in time, or never takes
// over, does not keep its issue from everybody. A hive that takes over no
// drafts is detailed mode with the hive-authored rework lane off: that lane
// is what offers the takeover's copy there, so without it no takeover will
// come and the issue must not wait (issue #29304).
func TestForkDraftPastTakeoverKeepsTheFreshIssueTask(t *testing.T) {
	laneOff := false
	for name, tc := range map[string]struct {
		moved  time.Duration
		simple bool
		rework *bool
	}{
		"the takeover time has passed":  {24 * time.Hour, true, nil},
		"the hive takes over no drafts": {50 * time.Minute, false, &laneOff},
	} {
		t.Run(name, func(t *testing.T) {
			hub, s := unfinishedDraftTestHubWithServer(t, forkDraftTestFacts(time.Now().Add(-tc.moved)))
			simpleMode(s, tc.simple)
			if tc.rework != nil {
				s.deps.Config.Contribute.HiveAuthoredRework = tc.rework
			}
			msg := hub.selectTask(unfinishedDraftTestRelay("outsider", "c-fork-outsider"))
			if got := unfinishedDraftTestType(msg); got != "task_assign" {
				t.Fatalf("a fork's draft must not withhold issue #101 for good: got %s, want task_assign", got)
			}
			if strings.Contains(msg.Prompt, unfinishedDraftPromptHeading) {
				t.Fatal("the worker was told to finish a draft on a branch of somebody's fork")
			}
		})
	}
}

// unfinishedDraftTestHubWithServer is unfinishedDraftTestHub with its server,
// for the tests that change the hive's settings.
func unfinishedDraftTestHubWithServer(t *testing.T, facts unfinishedDraftFacts) (*ContributeWSHub, *Server) {
	t.Helper()
	hub, _ := unfinishedDraftTestHub(t, facts)
	return hub, hub.server
}
