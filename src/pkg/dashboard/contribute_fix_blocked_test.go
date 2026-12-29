package dashboard

import (
	"testing"
	"time"
)

// A relay that takes a returned pull request and answers "blocked, a person has
// to act" is believed for that commit. Observed 2026-12-28 on
// hivecommons/hive#27730 (hive v6): the red check needed a sign-off only a
// maintainer could give, two relays said so, and each time the same commit was
// handed out again within a minute.
func TestRelayBlockedFixWithholdsTheHead(t *testing.T) {
	s, hub := laneReworkTestServer(t, nil)
	hub.fixPushCheckHook = func(string, []WSFixPR, time.Time) (string, bool) { return fixPushNone, true }
	relay := laneReworkScanner(hub, laneReworkAuthor)
	first, filtered := hub.selectLaneReworkTask(relay, laneReworkLate)
	if first == nil || len(first.FixPRs) != 1 {
		t.Fatalf("setup: got %+v (filtered %v), want one lane rework row", first, filtered)
	}
	const reason = "DCO needs a sign-off from the commit's author or a maintainer"
	if !hub.completeFixTaskFrame(relay, WSMessage{TaskID: first.TaskID, Verdict: completionVerdictNoWorkNeeded, VerdictBlocked: true, VerdictReason: reason}) {
		t.Fatal("setup: the completion was not settled")
	}
	hub.fixPushChecks.Wait()

	rec, ok := s.clankerLaneClaims().noWorkAtHead(oneFixerRepo, first.Number, first.FixPRs[0].HeadSHA)
	if !ok {
		t.Fatal("the relay's blocked report was not recorded: the same head stays on offer")
	}
	if rec.Outcome != clankerLaneOutcomeBlocked || rec.Reason != reason || rec.Holder != laneReworkAuthor {
		t.Fatalf("record = %+v, want blocked with the worker's reason and login", rec)
	}
	next := laneReworkScanner(hub, laneReworkOther)
	if again, _ := hub.selectLaneReworkTask(next, laneReworkLate); again != nil && again.Number == first.Number {
		t.Fatalf("#%d was handed out again on the head a relay reported blocked", first.Number)
	}
}

// A blocked report about the contributor's own tooling, or with no reason, says
// nothing about the pull request: another relay may still fix it.
func TestRelayToolingBlockedFixRecordsNothing(t *testing.T) {
	for _, reason := range []string{"GH_TOKEN lacks the workflow scope", ""} {
		s, hub := laneReworkTestServer(t, nil)
		hub.fixPushCheckHook = func(string, []WSFixPR, time.Time) (string, bool) { return fixPushNone, true }
		relay := laneReworkScanner(hub, laneReworkAuthor)
		relay.mu.Lock()
		relay.fixTasks = map[string]*WSTaskAssign{"fix-test": {TaskID: "fix-test", FixPRs: []WSFixPR{{Repo: oneFixerRepo, Number: oneFixerPR, HeadSHA: "aaa"}}}}
		relay.mu.Unlock()
		hub.completeFixTaskFrame(relay, WSMessage{TaskID: "fix-test", Verdict: completionVerdictNoWorkNeeded, VerdictBlocked: true, VerdictReason: reason})
		hub.fixPushChecks.Wait()
		if rec, ok := s.clankerLaneClaims().noWorkAtHead(oneFixerRepo, oneFixerPR, ""); ok {
			t.Errorf("reason %q: recorded %+v, want nothing", reason, rec)
		}
	}
}
