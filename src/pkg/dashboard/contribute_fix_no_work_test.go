package dashboard

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A relay that looks at a returned pull request and finds nothing to push says
// so with no_work_needed. The hub used to drop that answer, so the same head
// went straight back on offer and worker after worker reached the same
// conclusion.
func TestRelayNoWorkNeededWithholdsTheHead(t *testing.T) {
	for _, tc := range []struct {
		name        string
		reconnected bool
	}{{"same connection", false}, {"after a reconnect", true}} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub := laneReworkTestServer(t, nil)
			hub.fixPushCheckHook = func(string, []WSFixPR, time.Time) (string, bool) { return fixPushNone, true }
			relay := laneReworkScanner(hub, laneReworkAuthor)
			first, filtered := hub.selectLaneReworkTask(relay, laneReworkLate)
			if first == nil || len(first.FixPRs) != 1 {
				t.Fatalf("setup: got %+v (filtered %v), want one lane rework row", first, filtered)
			}
			if tc.reconnected {
				relay.mu.Lock()
				delete(relay.fixTasks, first.TaskID)
				relay.mu.Unlock()
			}
			const reason = "the red check is a runner timeout and needs a re-run"
			if !hub.completeFixTaskFrame(relay, WSMessage{TaskID: first.TaskID, Verdict: completionVerdictNoWorkNeeded, VerdictReason: reason}) {
				t.Fatal("setup: the completion was not settled")
			}
			hub.fixPushChecks.Wait()

			rec, ok := s.clankerLaneClaims().noWorkAtHead(oneFixerRepo, first.Number, first.FixPRs[0].HeadSHA)
			if !ok {
				t.Fatal("the relay's no_work_needed was not recorded: the same head stays on offer")
			}
			if rec.Outcome != clankerLaneOutcomeNoWorkNeeded || rec.Reason != reason || rec.Holder != laneReworkAuthor {
				t.Fatalf("record = %+v, want no_work_needed with the worker's reason and login", rec)
			}
			next := laneReworkScanner(hub, laneReworkOther)
			if again, _ := hub.selectLaneReworkTask(next, laneReworkLate); again != nil && again.Number == first.Number {
				t.Fatalf("#%d was handed out again on the head a relay found nothing to push on", first.Number)
			}
		})
	}
}

// Only a plain no_work_needed on a one-PR task is recorded.
func TestRelayOtherCompletionsRecordNoNoWork(t *testing.T) {
	one := []WSFixPR{{Repo: oneFixerRepo, Number: oneFixerPR, HeadSHA: "aaa"}}
	two := append([]WSFixPR{{Repo: oneFixerRepo, Number: oneFixerOther, HeadSHA: "bbb"}}, one...)
	for _, tc := range []struct {
		name string
		prs  []WSFixPR
		msg  WSMessage
	}{
		{"complete", one, WSMessage{VerdictReason: "pushed the fix"}},
		{"blocked", one, WSMessage{Verdict: completionVerdictNoWorkNeeded, VerdictBlocked: true, VerdictReason: "waits on another PR"}},
		{"needs a decision", one, WSMessage{Verdict: completionVerdictNoWorkNeeded, VerdictNeedsDecision: true, VerdictReason: "which name?"}},
		{"two pull requests", two, WSMessage{Verdict: completionVerdictNoWorkNeeded, VerdictReason: "nothing to push"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub := laneReworkTestServer(t, nil)
			hub.fixPushCheckHook = func(string, []WSFixPR, time.Time) (string, bool) { return fixPushNone, true }
			relay := laneReworkScanner(hub, laneReworkAuthor)
			relay.mu.Lock()
			relay.fixTasks = map[string]*WSTaskAssign{"fix-test": {TaskID: "fix-test", FixPRs: tc.prs}}
			relay.mu.Unlock()
			tc.msg.TaskID = "fix-test"
			hub.completeFixTaskFrame(relay, tc.msg)
			hub.fixPushChecks.Wait()
			for _, pr := range tc.prs {
				if rec, ok := s.clankerLaneClaims().noWorkAtHead(oneFixerRepo, pr.Number, ""); ok {
					t.Fatalf("#%d has a record it must not have: %+v", pr.Number, rec)
				}
			}
		})
	}
}

// The lost-delivery requeue must not hand out a head that a worker already
// reported as needing no push.
func TestLostReworkRequeueSkipsAStandingNoWorkRecord(t *testing.T) {
	hub, srv, store := reworkHub(t)
	hub.prOpenFn = func(string, int) (bool, bool) { return true, true }
	fixPRStates(hub, nil)
	srv.deps.Scheduler = metricsSchedulerStub{actionable: &github.ActionableResult{PRs: github.PRResult{Items: []github.PullRequest{
		{Repo: "org/r", Number: 1, Author: "alice", HeadSHA: "abc123", CIStatus: "failure"},
	}}}}
	now := time.Now()
	key := stagelabels.Key("org/r", 1)
	store.Observe(key, stagelabels.ReturnedToContributor, "check-failing:build")
	store.NoteAuthor(key, "alice")
	store.MarkNudged(key, "abc123", 1, true, now.Add(-time.Hour))
	if !srv.clankerLaneClaims().recordNoWork("org/r", 1, clankerLaneNoWork{HeadSHA: "abc123", Outcome: clankerLaneOutcomeNoWorkNeeded}) {
		t.Fatal("setup: record refused")
	}
	relay := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), now)
	if msg := hub.selectFixTask(relay); msg != nil {
		t.Fatal("the requeue handed out a head a worker reported as needing no push")
	}
	if rec, _ := store.Get(key); rec.ReworkRequeue.Count != 0 {
		t.Fatalf("hand-outs booked = %d, want 0", rec.ReworkRequeue.Count)
	}
}

// Both prompts a worker reads tell it how to report that there is nothing to
// push. A parallel or preempting fix is not told: its relay settles on another
// marker, and a HIVE_VERDICT line there could end the parked primary task.
func TestFixPromptSaysHowToReportNothingToPush(t *testing.T) {
	const want = "HIVE_VERDICT: no_work_needed - <reason>"
	pr := []WSFixPR{{Repo: "o/r", Number: 1, HeadSHA: "abc"}}
	if !strings.Contains(fixPRInstruction(pr, fixqueue.ModeBoundary), want) {
		t.Fatalf("the hub's fix-pr prompt does not contain %q", want)
	}
	for _, mode := range []fixqueue.Mode{fixqueue.ModeSpawn, fixqueue.ModePreempt} {
		if strings.Contains(fixPRInstruction(pr, mode), want) {
			t.Fatalf("the %s fix-pr prompt must not contain %q", mode, want)
		}
	}
	relay, err := os.ReadFile("../../../bin/contributor-relay.js")
	if err != nil {
		t.Fatalf("read bin/contributor-relay.js: %v", err)
	}
	for _, line := range strings.Split(string(relay), "\n") {
		if strings.HasPrefix(line, "const FIX_PR_PRIMARY_VERDICT_REQUIREMENT = ") {
			if !strings.Contains(line, want) {
				t.Fatalf("FIX_PR_PRIMARY_VERDICT_REQUIREMENT does not contain %q", want)
			}
			return
		}
	}
	t.Fatal("FIX_PR_PRIMARY_VERDICT_REQUIREMENT not found in bin/contributor-relay.js")
}
