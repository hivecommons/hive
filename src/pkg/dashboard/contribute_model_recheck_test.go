package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/agentaudit"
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

func TestModelHoldHidesRegexWithoutReadableNames(t *testing.T) {
	srv := newFullServer(t)
	hub := &srv.deps.Config.Hub
	const pattern = `/^claude-(opus|sonnet)-\d+$/`
	hub.ContributeAllowModels = []string{pattern}
	hub.ContributeRejectUnknownModels = true
	c := &ContributorConnection{
		modelHold: &modelHold{Model: recheckUnlistedModel, Reason: taskUnavailableModelNotAccepted},
	}
	msg := srv.contributeHub.modelHoldGate(c)
	if msg.Reason != taskUnavailableModelNotAccepted || len(msg.AcceptedModels) != 0 ||
		strings.Contains(msg.Message, pattern) ||
		!strings.Contains(msg.Message, "This hive accepts only certain models. Ask a maintainer which ones.") ||
		!strings.Contains(msg.Message, "https://github.com/testorg/testrepo/issues/new?") {
		t.Errorf("connected relay should get generic guidance and a request link without regex: %+v", msg)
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
	c.modelHold = &modelHold{Model: recheckUnlistedModel, Reason: taskUnavailableModelNotAccepted}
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

// hivecommons/hive#24278: a filter tightened while a relay is connected holds
// a relay that never names its model on ready, using the model and effort the
// connection has on record from connect.

func tightenedFilterConn(t *testing.T) (*ContributeWSHub, *ContributorConnection, *wsSession) {
	t.Helper()
	hub, _ := covK2Hub(t)
	hub.server.deps.Config.Hub.ContributeAllowModels = []string{"anthropic/*"}
	hub.server.deps.Config.Hub.ContributeRejectUnknownModels = false
	c := fixConn(hub, "tightened", nil, time.Now())
	c.mu.Lock()
	c.cliBackend = "omp"
	c.model = recheckUnlistedModel
	c.mu.Unlock()
	return hub, c, &wsSession{h: hub, contributor: c}
}

func TestModelRecheck24278_RejectUnknownTurnedOnHoldsRelayNamingNoModel(t *testing.T) {
	hub, c, s := tightenedFilterConn(t)
	s.recheckReportedModel(WSMessage{Type: "ready"})
	if gate := hub.modelHoldGate(c); gate != nil {
		t.Fatalf("with Reject Unknown Models off the relay must not be held, got %q", gate.Reason)
	}

	hub.server.deps.Config.Hub.ContributeRejectUnknownModels = true
	for range 3 {
		s.recheckReportedModel(WSMessage{Type: "ready"})
		gate := hub.modelHoldGate(c)
		if gate == nil || gate.Type != "task_unavailable" || gate.Reason != taskUnavailableModelNotAccepted {
			t.Fatalf("a ready naming no model must be held on the model on record, got %+v", gate)
		}
		if !strings.Contains(gate.Message, recheckUnlistedModel) {
			t.Errorf("the message should name the model on record, got %q", gate.Message)
		}
	}
	if msg := hub.selectFixOnlyTask(c); msg == nil || msg.Reason != taskUnavailableModelNotAccepted {
		t.Fatalf("a held relay must be handed no work, got %+v", msg)
	}
	rows := relayAuditEntries(t, hub, agentaudit.AuditRelayRejected)
	if len(rows) != 1 {
		t.Fatalf("want one relay_rejected row for the hold, got %d: %+v", len(rows), rows)
	}
	if !strings.Contains(rows[0].Detail, "reason="+taskUnavailableModelNotAccepted) {
		t.Errorf("relay_rejected detail %q should carry the reason", rows[0].Detail)
	}

	// The filter widened again: the held model is checked and the hold lifts.
	hub.server.deps.Config.Hub.ContributeRejectUnknownModels = false
	s.recheckReportedModel(WSMessage{Type: "ready"})
	if gate := hub.modelHoldGate(c); gate != nil {
		t.Fatalf("turning Reject Unknown Models off must lift the hold, got %q", gate.Reason)
	}
}

func TestModelRecheck24278_ExceptionKeepsRelayNamingNoModelServed(t *testing.T) {
	hub, c, s := tightenedFilterConn(t)
	c.mu.Lock()
	c.profile.ModelException = &ContributorModelException{Models: []string{recheckUnlistedModel}, ExpiresAt: time.Now().Add(time.Hour)}
	c.mu.Unlock()
	hub.server.deps.Config.Hub.ContributeRejectUnknownModels = true
	s.recheckReportedModel(WSMessage{Type: "ready"})
	if gate := hub.modelHoldGate(c); gate != nil {
		t.Fatalf("a model the contributor's exception admits must not be held, got %q", gate.Reason)
	}
	if rows := relayAuditEntries(t, hub, agentaudit.AuditRelayRejected); len(rows) != 0 {
		t.Fatalf("no relay_rejected row expected, got %+v", rows)
	}
}

func TestModelRecheck24278_RaisedEffortFloorHoldsRelayNamingNoEffort(t *testing.T) {
	hub, c, s := tightenedFilterConn(t)
	c.mu.Lock()
	c.cliBackend = "codex"
	c.model = pendingTestModel
	c.reasoningEffort = "low"
	c.mu.Unlock()
	s.recheckReportedModel(WSMessage{Type: "standby_declare"})
	if gate := hub.modelHoldGate(c); gate != nil {
		t.Fatalf("no floor: the relay must not be held, got %q", gate.Reason)
	}
	hub.server.deps.Config.Hub.ContributeMinReasoningEffort = "high"
	s.recheckReportedModel(WSMessage{Type: "standby_declare"})
	if gate := hub.modelHoldGate(c); gate == nil || gate.Reason != taskUnavailableEffortBelowFloor {
		t.Fatalf("a raised floor must hold a relay whose recorded effort is below it, got %+v", gate)
	}
}

// A relay with nothing on record is left alone: a pending one is settled by
// settleModelPending, and one admitted without a model is not held here.
func TestModelRecheck24278_NothingOnRecordIsNotHeld(t *testing.T) {
	hub, c, s := tightenedFilterConn(t)
	c.mu.Lock()
	c.model = ""
	c.mu.Unlock()
	hub.server.deps.Config.Hub.ContributeRejectUnknownModels = true
	s.recheckReportedModel(WSMessage{Type: "ready"})
	if gate := hub.modelHoldGate(c); gate != nil {
		t.Fatalf("a connection with no model on record must not be held here, got %q", gate.Reason)
	}
}
