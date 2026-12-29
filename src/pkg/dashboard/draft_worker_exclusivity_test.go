package dashboard

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// An ended task's draft pull request is offered twice: as rework, and as its
// issue. Measured on 2026-12-27: draft hivecommons/forager#683 was being
// finished from the fix queue when its issue #680 was handed to a second
// worker as "finish that draft".

// While a relay finishes the draft from the fix queue, its issue is not
// handed out.
func TestDraftBeingFixedWithholdsItsIssue(t *testing.T) {
	hub, _ := unfinishedDraftTestHub(t, unfinishedDraftTestFacts(time.Now().Add(-2*time.Hour)))
	hub.fixPushAccessHook = fixAccessByLogin(nil, fixAccessAllowed)
	hub.fixPRStateHook = func(context.Context, string, int) (fixPRState, string, error) {
		return fixPRStateOpen, "", nil
	}
	fixer := fixConn(hub, "fixer", fixCaps(capFixPRInterrupt), time.Now())
	if !hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "myorg/repo1", Number: 202, HeadSHA: "abc", Author: "carol", OpenedAt: time.Now().Add(-time.Hour)}) {
		t.Fatal("setup: draft #202 was not queued")
	}
	wantHandedIssue(t, "the fixer", hub.selectFixOnlyTask(fixer), 202)

	msg := hub.selectTask(unfinishedDraftTestRelay("myorg", "c-ud-owner"))
	if got := unfinishedDraftTestType(msg); got != "task_unavailable" {
		t.Fatalf("a relay is finishing draft #202 from the fix queue, but its issue #101 was handed to a second worker: got %s, want task_unavailable", got)
	}
	if !strings.Contains(msg.Message, "draft pull request #202") || !strings.Contains(msg.Message, "fixer") {
		t.Errorf("the refusal must name the draft and who is on it, got %q", msg.Message)
	}
}

// The other way round: while a relay works the issue, its draft goes to
// nobody else, on the websocket or the role-work lane.
func TestDraftWhoseIssueIsBeingWorkedIsNotHandedOut(t *testing.T) {
	const issue = 26980
	s, hub := relayDraftServer(t, relayDraftLive(true))
	s.deps.IssueClaimed = func(_ string, number int) (ghpkg.IssueClaim, bool) {
		return ghpkg.IssueClaim{Repo: oneFixerRepo, Issue: issue, PRRepo: oneFixerRepo, PRNumber: relayDraftPR,
			PRState: ghpkg.PRStateOpen, Closing: true, NeverMerges: true}, number == issue
	}
	worker := laneReworkScanner(hub, laneReworkOther)
	worker.currentTask = &WSTaskAssign{TaskID: "ct-draft-issue", Kind: "issue", Repo: oneFixerRepo, Number: issue}

	msg, filtered := hub.selectLaneReworkTask(laneReworkScanner(hub, laneReworkAuthor), time.Now())
	if msg != nil {
		t.Fatalf("a relay is working issue #%d, but its draft #%d was handed to a second relay", issue, msg.Number)
	}
	if filtered[filterReworkClaimed] != 1 {
		t.Errorf("filtered = %v, want the draft counted under %s", filtered, filterReworkClaimed)
	}
	if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, relayDraftPR); code != http.StatusConflict || body["status"] != "held" {
		t.Errorf("lane claim of the draft = %d %v, want 409 held", code, body["status"])
	}
	// A draft that was queued before the relay took the issue is not booked.
	queued := []fixqueue.Item{{Repo: oneFixerRepo, Number: relayDraftPR, Cause: fixqueue.Cause{Signature: finishDraftReason}}}
	if got := hub.withoutHeldFixes(fixerAsker{}, map[string]fixTake{queued[0].Key(): fixTakeOwn}, queued); len(got) != 0 {
		t.Errorf("takeable = %v, want the queued draft left out", got)
	}
	unlock, free := hub.lockFixersForDispatch(queued, fixerAsker{})
	unlock()
	if free {
		t.Error("the queued draft was free to book while a relay works its issue")
	}

	// The issue's task ends: the draft is offered again.
	worker.mu.Lock()
	worker.currentTask = nil
	worker.mu.Unlock()
	s.laneSnapshots().invalidate()
	msg, filtered = hub.selectLaneReworkTask(laneReworkScanner(hub, laneReworkAuthor), time.Now())
	if msg == nil || msg.Number != relayDraftPR {
		t.Fatalf("after the issue's task ended the relay got %+v (filtered %v), want draft #%d", msg, filtered, relayDraftPR)
	}
}

// An issue the live check refuses was not left untaken by the preferred
// model: once it can be handed out again it is still kept for that model.
func TestModelPreferenceSurvivesALiveCheckRefusal(t *testing.T) {
	s, hub := modelPreferenceHive(t, true)
	refusal := "not yet"
	hub.assignGate = func(context.Context, string, int) (ghpkg.IssueAssignGate, error) {
		return ghpkg.IssueAssignGate{Reason: refusal}, nil
	}
	unlisted := modelPreferenceRelay(hub, "alice", "conn-alice", unlistedModelForTest)
	preferred := modelPreferenceRelay(hub, "bob", "conn-bob", preferredModelForTest)
	hub.selectTask(preferred)
	rotationSetIssues(s, 1)
	wantKeptForPreferredModel(t, "the unlisted model", hub.selectTask(unlisted))
	if msg := hub.selectTask(preferred); msg == nil || msg.Filtered[filterLiveGate] != 1 {
		t.Fatalf("setup: the preferred model got %+v, want the issue refused by the live check", msg)
	}

	// The issue can be handed out now, and the refusal is no longer remembered.
	refusal = ""
	hub.assignBlockedMu.Lock()
	hub.assignBlocked = nil
	hub.assignBlockedMu.Unlock()
	if msg := hub.selectTask(unlisted); msg == nil || msg.Type != "task_unavailable" {
		t.Fatalf("the live check refused issue #1 to the preferred model, and then the unlisted model was handed it: want it kept for the preferred model")
	}
	wantHandedIssue(t, "the preferred model", hub.selectTask(preferred), 1)
}
