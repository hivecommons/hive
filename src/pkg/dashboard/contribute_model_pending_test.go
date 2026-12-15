package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
)

// hivecommons/hive#24113: with a non-empty allowlist and
// contribute_reject_unknown_models on, a relay that connects before it has
// detected its model is admitted pending instead of refused.

const pendingTestModel = "anthropic/claude-opus-5-5"

type pendingModelSession struct {
	hub  *ContributeWSHub
	conn *websocket.Conn
	user string
}

// dialPendingModel authenticates a relay with the given model against a hive
// that accepts only anthropic/* and rejects unknown models. A non-nil ex is
// granted to the contributor before it connects.
func dialPendingModel(t *testing.T, model string, ex ...*ContributorModelException) (pendingModelSession, WSMessage) {
	t.Helper()
	return dialModelFilter(t, model, true, ex...)
}

// dialModelFilter is dialPendingModel with Reject Unknown Models set by the
// caller.
func dialModelFilter(t *testing.T, model string, rejectUnknown bool, ex ...*ContributorModelException) (pendingModelSession, WSMessage) {
	t.Helper()
	s, ts := setupWSTest(t)
	t.Cleanup(ts.Close)
	s.deps = &Dependencies{Config: &config.Config{}}
	s.deps.Config.Hub.ContributeAllowModels = []string{"anthropic/*"}
	s.deps.Config.Hub.ContributeRejectUnknownModels = rejectUnknown
	const user = "pending-model-user"
	token, id := registerWSUser(t, s, user)
	if len(ex) > 0 {
		p := findContributor(id)
		p.ModelException = ex[0]
		if err := saveContributorProfile(p); err != nil {
			t.Fatalf("save exception: %v", err)
		}
	}
	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	readMsg(t, conn) // challenge
	if err := conn.WriteJSON(WSMessage{Type: "auth_response", RegistrationToken: token, CLIBackend: "omp", Model: model}); err != nil {
		t.Fatalf("write: %v", err)
	}
	return pendingModelSession{hub: s.contributeHub, conn: conn, user: user}, readUntil(t, conn, "auth_ok", "auth_failed")
}

// readUntil returns the first frame of one of the given types, skipping the
// informational frames a hub may send in between.
func readUntil(t *testing.T, conn *websocket.Conn, types ...string) WSMessage {
	t.Helper()
	for range 20 {
		msg := readMsg(t, conn)
		for _, want := range types {
			if msg.Type == want {
				return msg
			}
		}
	}
	t.Fatalf("no %v frame within 20 frames", types)
	return WSMessage{}
}

func (p pendingModelSession) ready(t *testing.T, model string) WSMessage {
	t.Helper()
	if err := p.conn.WriteJSON(WSMessage{Type: "ready", Model: model, ModelSource: modelSourceConfigured}); err != nil {
		t.Fatalf("write ready: %v", err)
	}
	return readUntil(t, p.conn, "task_unavailable", "task_assign", evalAssignType, "auth_failed")
}

func (p pendingModelSession) connection(t *testing.T) *ContributorConnection {
	t.Helper()
	p.hub.mu.RLock()
	defer p.hub.mu.RUnlock()
	for _, c := range p.hub.connections {
		if c.profile != nil && c.profile.GitHubUsername == p.user {
			return c
		}
	}
	t.Fatal("pending relay is not registered")
	return nil
}

func TestModelPendingRelayAdmittedThenServedOnAcceptedModel(t *testing.T) {
	p, auth := dialPendingModel(t, "")
	if auth.Type != "auth_ok" {
		t.Fatalf("an empty model must be admitted pending, got %s: %q", auth.Type, auth.Reason)
	}
	if got := p.ready(t, ""); got.Type != "task_unavailable" || got.Reason != taskUnavailableModelPending || got.Message == "" {
		t.Fatalf("a pending relay must get no work, got %s %q %q", got.Type, got.Reason, got.Message)
	}
	got := p.ready(t, pendingTestModel)
	if got.Type == "auth_failed" || got.Reason == taskUnavailableModelPending {
		t.Fatalf("an accepted model must clear the hold, got %s %q", got.Type, got.Reason)
	}
	c := p.connection(t)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.modelPendingLocked() || c.model != pendingTestModel || c.modelSource != modelSourceConfigured || c.profile.Model != pendingTestModel {
		t.Fatalf("connection after settling: pending=%v model=%q source=%q profile=%q",
			c.modelPendingLocked(), c.model, c.modelSource, c.profile.Model)
	}
}

func TestModelPendingRelayRefusedOnUnlistedModel(t *testing.T) {
	p, auth := dialPendingModel(t, "")
	if auth.Type != "auth_ok" {
		t.Fatalf("expected auth_ok, got %s", auth.Type)
	}
	got := p.ready(t, "openai/gpt-4o")
	if got.Type != "auth_failed" || !strings.Contains(got.Reason, "openai/gpt-4o") {
		t.Fatalf("an unlisted model must be refused, got %s %q", got.Type, got.Reason)
	}
	if len(got.AcceptedModels) != 1 || got.AcceptedModels[0] != "anthropic/*" {
		t.Errorf("refusal should list accepted models, got %v", got.AcceptedModels)
	}
	// #24110: the refusal after pending admission carries the same notice as
	// one at connect, including that the list is patterns, not display names.
	if !got.AcceptedModelsArePatterns {
		t.Error("refusal should mark the accepted models as patterns")
	}
	p.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		_, _, err := p.conn.ReadMessage()
		if err == nil {
			continue
		}
		if !websocket.IsCloseError(err, websocket.ClosePolicyViolation) {
			t.Fatalf("a refused relay's socket must be closed for policy, got %v", err)
		}
		break
	}
}

// A pending relay whose contributor holds a model exception (#24114) is
// settled through it: a model only the exception admits clears the hold.
func TestModelPendingRelaySettledThroughModelException(t *testing.T) {
	p, auth := dialPendingModel(t, "", &ContributorModelException{Models: []string{"openai/gpt-4o"}, ExpiresAt: time.Now().Add(time.Hour)})
	if auth.Type != "auth_ok" {
		t.Fatalf("expected auth_ok, got %s", auth.Type)
	}
	c := p.connection(t)
	if got := p.ready(t, "openai/gpt-4o"); got.Type == "auth_failed" || got.Reason == taskUnavailableModelPending {
		t.Fatalf("a model the exception admits must clear the hold, got %s %q", got.Type, got.Reason)
	}
	if c.modelPending() {
		t.Fatal("hold still set after an exception-admitted model")
	}
}

func TestModelPendingRelayRefusedWhenNoModelArrivesInTime(t *testing.T) {
	p, _ := dialPendingModel(t, "")
	c := p.connection(t)
	c.mu.Lock()
	c.modelPendingSince = time.Now().Add(-contributeModelPendingLimit - time.Second)
	c.mu.Unlock()
	got := p.ready(t, "")
	if got.Type != "auth_failed" || !strings.Contains(got.Reason, "No model reported") || !strings.Contains(got.Reason, "AGENT_MODEL") {
		t.Fatalf("no model past the limit must be refused with how to set one, got %s %q", got.Type, got.Reason)
	}
}

func TestModelNamedAtConnectStillFiltered(t *testing.T) {
	_, auth := dialPendingModel(t, "openai/gpt-4o")
	if auth.Type != "auth_failed" || !strings.Contains(auth.Reason, "openai/gpt-4o") {
		t.Fatalf("an unlisted model at connect must still be refused, got %s %q", auth.Type, auth.Reason)
	}
}

func TestModelPendingRelayGetsNoPushedFix(t *testing.T) {
	hub, _ := covK2Hub(t)
	fixPRStates(hub, nil)
	got := captureFixDispatch(hub)
	c := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	c.mu.Lock()
	c.modelPendingSince = time.Now()
	c.mu.Unlock()
	hub.fixQueue().Enqueue("alice", fixqueue.Item{Repo: "org/r", Number: 20, OpenedAt: time.Now().Add(-time.Hour), Cause: fixqueue.Cause{Check: "build"}})
	hub.dispatchFixes("alice", []*ContributorConnection{c}, false)
	if len(*got) != 0 {
		t.Fatalf("a pending relay must not be pushed a fix, got %d dispatches", len(*got))
	}
	if msg := hub.selectFixOnlyTask(c); msg == nil || msg.Reason != taskUnavailableModelPending {
		t.Fatalf("fix-only ready from a pending relay = %+v, want %s", msg, taskUnavailableModelPending)
	}
	c.mu.Lock()
	c.modelPendingSince = time.Time{}
	c.mu.Unlock()
	hub.dispatchFixes("alice", []*ContributorConnection{c}, false)
	if len(*got) != 1 {
		t.Fatalf("once settled the fix must be dispatched, got %d", len(*got))
	}
}
