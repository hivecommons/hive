package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
)

// hivecommons/hive#24191: the Model Filter applies to the model a connected
// relay names on each ready, not only to the one it named at connect.

const recheckUnlistedModel = "openai/gpt-4o"

func TestModelRecheckReadyOnUnlistedModelGetsNoWork(t *testing.T) {
	p, auth := dialPendingModel(t, pendingTestModel)
	if auth.Type != "auth_ok" {
		t.Fatalf("an accepted model at connect must be admitted, got %s %q", auth.Type, auth.Reason)
	}
	got := p.ready(t, recheckUnlistedModel)
	if got.Type != "task_unavailable" || got.Reason != taskUnavailableModelNotAccepted {
		t.Fatalf("a ready naming an unlisted model must get no work, got %s %q", got.Type, got.Reason)
	}
	if len(got.AcceptedModels) != 1 || got.AcceptedModels[0] != "anthropic/*" {
		t.Errorf("the answer should list the accepted models, got %v", got.AcceptedModels)
	}
	if !strings.Contains(got.Message, recheckUnlistedModel) || !strings.Contains(got.Message, "anthropic/*") {
		t.Errorf("the message should name the refused and the accepted models, got %q", got.Message)
	}
	// A ready that names no model is no evidence the model changed back.
	if got := p.ready(t, ""); got.Reason != taskUnavailableModelNotAccepted {
		t.Fatalf("a ready naming no model must keep the hold, got %s %q", got.Type, got.Reason)
	}
}

func TestModelRecheckAcceptedModelResumesWorkWithoutReconnect(t *testing.T) {
	p, _ := dialPendingModel(t, pendingTestModel)
	if got := p.ready(t, recheckUnlistedModel); got.Reason != taskUnavailableModelNotAccepted {
		t.Fatalf("expected the hold, got %s %q", got.Type, got.Reason)
	}
	got := p.ready(t, pendingTestModel)
	if got.Type == "auth_failed" || got.Reason == taskUnavailableModelNotAccepted {
		t.Fatalf("an accepted model on the same connection must lift the hold, got %s %q", got.Type, got.Reason)
	}
	c := p.connection(t)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.modelHeldLocked() {
		t.Fatal("connection still held after reporting an accepted model")
	}
}

func TestModelRecheckHonoursContributorException(t *testing.T) {
	p, auth := dialPendingModel(t, pendingTestModel, &ContributorModelException{Models: []string{recheckUnlistedModel}, ExpiresAt: time.Now().Add(time.Hour)})
	if auth.Type != "auth_ok" {
		t.Fatalf("expected auth_ok, got %s", auth.Type)
	}
	if got := p.ready(t, recheckUnlistedModel); got.Type == "auth_failed" || got.Reason == taskUnavailableModelNotAccepted {
		t.Fatalf("a model the contributor's exception admits must not be held, got %s %q", got.Type, got.Reason)
	}
}

func TestModelRecheckNothingChangesWithRejectUnknownOff(t *testing.T) {
	p, auth := dialModelFilter(t, pendingTestModel, false)
	if auth.Type != "auth_ok" {
		t.Fatalf("expected auth_ok, got %s", auth.Type)
	}
	if got := p.ready(t, recheckUnlistedModel); got.Type == "auth_failed" || got.Reason == taskUnavailableModelNotAccepted {
		t.Fatalf("with Reject Unknown Models off an unlisted model must not be held, got %s %q", got.Type, got.Reason)
	}
}

// A held relay is not pushed a fix and its fix-only ready is refused with the
// hold's reason, like a pending one.
func TestModelHeldRelayGetsNoPushedFix(t *testing.T) {
	hub, _ := covK2Hub(t)
	fixPRStates(hub, nil)
	got := captureFixDispatch(hub)
	c := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	c.mu.Lock()
	c.modelHold = &modelHold{Model: recheckUnlistedModel, Reason: taskUnavailableModelNotAccepted, AcceptedModels: []string{"anthropic/*"}}
	c.mu.Unlock()
	hub.fixQueue().Enqueue("alice", fixqueue.Item{Repo: "org/r", Number: 20, OpenedAt: time.Now().Add(-time.Hour), Cause: fixqueue.Cause{Check: "build"}})
	hub.dispatchFixes("alice", []*ContributorConnection{c}, false)
	if len(*got) != 0 {
		t.Fatalf("a held relay must not be pushed a fix, got %d dispatches", len(*got))
	}
	if msg := hub.selectFixOnlyTask(c); msg == nil || msg.Reason != taskUnavailableModelNotAccepted {
		t.Fatalf("fix-only ready from a held relay = %+v, want %s", msg, taskUnavailableModelNotAccepted)
	}
	c.mu.Lock()
	c.modelHold = nil
	c.mu.Unlock()
	hub.dispatchFixes("alice", []*ContributorConnection{c}, false)
	if len(*got) != 1 {
		t.Fatalf("once the hold is lifted the fix must be dispatched, got %d", len(*got))
	}
}
