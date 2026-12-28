package dashboard

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// refusedFixSession is a relay connection of alice with one fix-pr handed to
// it, and the id of that fix task.
func refusedFixSession(t *testing.T) (*ContributeWSHub, *wsSession, string) {
	t.Helper()
	hub, _ := covK2Hub(t)
	hub.fixAckGrace = time.Millisecond
	c := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	got := captureFixDispatch(hub)
	hub.Nudge(context.Background(), fixNudge("r", 1, "build"))
	if len(*got) != 1 {
		t.Fatalf("dispatches = %d, want the nudge's interrupt", len(*got))
	}
	return hub, &wsSession{h: hub, contributor: c}, (*got)[0].TaskID
}

// A relay that takes no new tasks (`hivectl relay intake --stop`) or that is
// shutting down hands a fix-pr back without starting it. Like a refusal for the
// polling slot (TestFixQueuePollingSlotRefusalIsNotAnAttempt), that says nothing
// about the pull request, so it must not use up one of its fixTaskMaxAttempts.
func TestFixQueueRefusalWithoutAStartIsNotAnAttempt(t *testing.T) {
	relay, err := os.ReadFile("../../../bin/contributor-relay.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, reason := range []string{
		"contributor relay is taking no new tasks from this hive",
		"contributor relay is shutting down",
	} {
		t.Run(reason, func(t *testing.T) {
			// The hub knows a refusal by its text, so the relay must still send it.
			if !strings.Contains(string(relay), "reason: '"+reason+"', failure_kind: 'environment'") {
				t.Fatalf("bin/contributor-relay.js no longer sends the reason %q", reason)
			}
			hub, s, taskID := refusedFixSession(t)
			for refusal := 1; refusal <= fixTaskMaxAttempts; refusal++ {
				s.handleTaskFailed(WSMessage{Type: "task_failed", TaskID: taskID, Reason: reason, FailureKind: TaskFailureKindEnvironment})
				q := hub.FixQueueItems("alice")
				if len(q) != 1 {
					t.Fatalf("refusal %d took the pull request out of the fix queue", refusal)
				}
				if q[0].Attempts != 0 {
					t.Errorf("refusal %d counted as attempt %d of %d, want none counted", refusal, q[0].Attempts, fixTaskMaxAttempts)
				}
				msg := hub.selectFixTask(s.contributor)
				if msg == nil || msg.Kind != taskKindFixPR {
					t.Fatalf("after refusal %d the fix is not offered again: %+v", refusal, msg)
				}
				taskID = msg.TaskID
			}
		})
	}
}

// A fix the relay started and could not finish still counts as an attempt, also
// when the relay names its own environment as the cause.
func TestFixQueueStartedFixFailureIsStillAnAttempt(t *testing.T) {
	hub, s, taskID := refusedFixSession(t)
	s.handleTaskFailed(WSMessage{Type: "task_failed", TaskID: taskID, Reason: "agent reported an environment failure: no disk space", FailureKind: TaskFailureKindEnvironment})
	if q := hub.FixQueueItems("alice"); len(q) != 1 || q[0].Attempts != 1 {
		t.Fatalf("queued = %+v, want the fix back with 1 attempt counted", q)
	}
}
