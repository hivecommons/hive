package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hivecommons/hive/internal/testutil"
	"github.com/hivecommons/hive/pkg/agentaudit"
	"github.com/hivecommons/hive/pkg/config"
)

// hivecommons/hive#24183: a relay refused for its model was restarted by its
// supervisor more than once a second, and every attempt wrote its own
// relay_rejected row. Repeated refusals of one contributor and session now
// fold into one row per window, carrying the count, the model, the backend
// and the session.

func shortRelayRejectWindow(t *testing.T, d time.Duration) {
	t.Helper()
	old := relayRejectSummaryWindow
	relayRejectSummaryWindow = d
	t.Cleanup(func() { relayRejectSummaryWindow = old })
}

func waitRelayRejectedRows(t *testing.T, hub *ContributeWSHub, want int) []AuditEntry {
	t.Helper()
	testutil.Eventually(t, 5*time.Second, func() bool {
		return len(relayAuditEntries(t, hub, agentaudit.AuditRelayRejected)) >= want
	}, "#24183: want %d relay_rejected rows", want)
	// A refusal that wrongly opened a second window is still pending here:
	// flush it, so the extra row is counted without waiting the window out.
	hub.flushRelayRejected()
	return relayAuditEntries(t, hub, agentaudit.AuditRelayRejected)
}

func TestRelayRejected24183_HundredRefusalsWriteOneRowWithCount(t *testing.T) {
	shortRelayRejectWindow(t, 300*time.Millisecond)
	hub, _ := covK2Hub(t)

	for range 100 {
		hub.recordRelayRejected(relayRejection{user: "looper", session: "s1", reason: "model_not_accepted", model: "openai/gpt-5", backend: "codex"})
	}

	rows := waitRelayRejectedRows(t, hub, 1)
	if len(rows) != 1 {
		t.Fatalf("100 refusals wrote %d relay_rejected rows, want 1: %+v", len(rows), rows)
	}
	for _, want := range []string{"count=100", "reason=model_not_accepted", "session=s1"} {
		if !strings.Contains(rows[0].Detail, want) {
			t.Errorf("detail %q missing %q", rows[0].Detail, want)
		}
	}
	if rows[0].User != "looper" {
		t.Errorf("row user = %q, want looper", rows[0].User)
	}
}

func TestRelayRejected24183_DifferentModelOrSessionGetsItsOwnRow(t *testing.T) {
	shortRelayRejectWindow(t, 300*time.Millisecond)
	hub, _ := covK2Hub(t)

	base := relayRejection{user: "looper", session: "s1", reason: "model_not_accepted", model: "openai/gpt-5", backend: "codex"}
	otherModel := base
	otherModel.model = "google/gemini-3"
	otherSession := base
	otherSession.session = "s2"
	for range 10 {
		hub.recordRelayRejected(base)
		hub.recordRelayRejected(otherModel)
		hub.recordRelayRejected(otherSession)
	}

	rows := waitRelayRejectedRows(t, hub, 3)
	if len(rows) != 3 {
		t.Fatalf("three distinct refusals wrote %d rows, want 3: %+v", len(rows), rows)
	}
	seen := map[string]bool{}
	for _, r := range rows {
		if !strings.Contains(r.Detail, "count=10") {
			t.Errorf("row %q does not carry count=10", r.Detail)
		}
		seen[r.Detail] = true
	}
	if len(seen) != 3 {
		t.Fatalf("rows are not distinct: %+v", rows)
	}
}

func TestRelayRejected24183_RowNamesModelBackendAndSession(t *testing.T) {
	shortRelayRejectWindow(t, time.Second)
	s, ts := setupWSTest(t)
	t.Cleanup(ts.Close)
	s.deps = &Dependencies{Config: &config.Config{}}
	s.deps.Config.Hub.ContributeAllowModels = []string{"anthropic/*"}
	s.deps.Config.Hub.ContributeRejectUnknownModels = true
	token, _ := registerWSUser(t, s, "refused-model-user")

	for range 3 {
		conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		readMsg(t, conn) // auth_challenge
		if err := conn.WriteJSON(WSMessage{Type: "auth_response", RegistrationToken: token, CLIBackend: "codex", Model: "openai/gpt-5", Session: "box-a"}); err != nil {
			t.Fatalf("write: %v", err)
		}
		if m := readUntil(t, conn, "auth_ok", "auth_failed"); m.Type != "auth_failed" {
			t.Fatalf("expected auth_failed, got %s", m.Type)
		}
		conn.Close()
	}

	rows := waitRelayRejectedRows(t, s.contributeHub, 1)
	if len(rows) != 1 {
		t.Fatalf("3 refusals wrote %d rows, want 1: %+v", len(rows), rows)
	}
	for _, want := range []string{"model=openai/gpt-5", "backend=codex", "session=box-a", "count=3", "reason=model_not_accepted"} {
		if !strings.Contains(rows[0].Detail, want) {
			t.Errorf("detail %q missing %q", rows[0].Detail, want)
		}
	}
}

func TestRelayRejected24183_CloseFlushesOpenWindow(t *testing.T) {
	shortRelayRejectWindow(t, time.Hour)
	hub, _ := covK2Hub(t)

	hub.recordRelayRejected(relayRejection{user: "looper", reason: "effort_below_floor", backend: "claude", effort: "low"})
	if rows := relayAuditEntries(t, hub, agentaudit.AuditRelayRejected); len(rows) != 0 {
		t.Fatalf("a row was written before its window closed: %+v", rows)
	}
	hub.flushRelayRejected()

	rows := relayAuditEntries(t, hub, agentaudit.AuditRelayRejected)
	if len(rows) != 1 {
		t.Fatalf("flush wrote %d rows, want 1", len(rows))
	}
	for _, want := range []string{"count=1", "effort=low", "backend=claude", "model=unknown", "session=unknown"} {
		if !strings.Contains(rows[0].Detail, want) {
			t.Errorf("detail %q missing %q", rows[0].Detail, want)
		}
	}
}
