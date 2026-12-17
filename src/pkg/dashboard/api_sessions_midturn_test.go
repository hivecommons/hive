package dashboard

import (
	"testing"
	"time"
)

// claudePermissionPane is a Claude Code permission dialog waiting for the
// person's answer.
const claudePermissionPane = "╭──────────────────────────────╮\n" +
	"│ Bash command                 │\n" +
	"│   rm -rf build               │\n" +
	"│ Do you want to proceed?      │\n" +
	"│ ❯ 1. Yes                     │\n" +
	"│   2. No, and tell Claude what to do differently (esc) │\n" +
	"╰──────────────────────────────╯\n"

// putRunningSession stores a running claude session opened at created.
func putRunningSession(t *testing.T, e *sessionTestEnv, id string, created time.Time) {
	t.Helper()
	ts := created.UTC().Format(time.RFC3339)
	if err := e.s.sessionStoreOrNil().put(sessionRecord{ID: id, Name: id, Group: "rfc", Vendor: "claude", Creator: callerRW.user,
		CreatedAt: ts, LastActivity: ts, Status: sessionStatusRunning}); err != nil {
		t.Fatal(err)
	}
}

func TestSessionPaneMidTurn(t *testing.T) {
	for _, tc := range []struct {
		name, pane string
		want       bool
	}{
		{"busy spinner and esc to interrupt", claudeBusyPane, true},
		{"permission dialog", claudePermissionPane, true},
		{"idle prompt", claudeIdlePane, false},
		{"empty capture", "", false},
	} {
		if got := sessionPaneMidTurn("claude", tc.pane); got != tc.want {
			t.Errorf("%s: sessionPaneMidTurn = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A session busy in its turn holds the drain; its start time is the first
// time it was seen mid-turn and does not move while the turn goes on.
func TestSessionTurnsInFlight_BusyPaneCounts(t *testing.T) {
	e := newSessionTestEnv(t, true)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	putRunningSession(t, e, "s1", now.Add(-time.Hour))
	e.rt.setCapture(claudeBusyPane)

	got := e.s.SessionTurnsInFlight(now)
	if len(got) != 1 || !got[0].Equal(now) {
		t.Fatalf("turns = %v, want one turn since %v", got, now)
	}
	got = e.s.SessionTurnsInFlight(now.Add(12 * time.Minute))
	if len(got) != 1 || !got[0].Equal(now) {
		t.Fatalf("turns 12m later = %v, want the same turn since %v", got, now)
	}
}

// A session open for days but idle at its prompt never holds the drain.
func TestSessionTurnsInFlight_IdleSessionOpenForDaysDoesNotCount(t *testing.T) {
	e := newSessionTestEnv(t, true)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	putRunningSession(t, e, "s1", now.Add(-72*time.Hour))
	e.rt.setCapture(claudeIdlePane)

	if got := e.s.SessionTurnsInFlight(now); len(got) != 0 {
		t.Fatalf("turns = %v, want none for a session idle at its prompt", got)
	}
}

// A permission dialog waiting for the person is mid-turn.
func TestSessionTurnsInFlight_PermissionDialogCounts(t *testing.T) {
	e := newSessionTestEnv(t, true)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	putRunningSession(t, e, "s1", now.Add(-time.Hour))
	e.rt.setCapture(claudePermissionPane)

	if got := e.s.SessionTurnsInFlight(now); len(got) != 1 {
		t.Fatalf("turns = %v, want the dialog to count", got)
	}
}

// A turn that just ended still holds for SessionTurnGrace, so the person's
// next Send does not race the restart; after that it no longer counts.
func TestSessionTurnsInFlight_GraceAfterTurnEnds(t *testing.T) {
	e := newSessionTestEnv(t, true)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	putRunningSession(t, e, "s1", now.Add(-time.Hour))
	e.rt.setCapture(claudeBusyPane)
	e.s.SessionTurnsInFlight(now)

	e.rt.setCapture(claudeIdlePane)
	if got := e.s.SessionTurnsInFlight(now.Add(SessionTurnGrace / 2)); len(got) != 1 {
		t.Fatalf("turns inside the grace = %v, want still held", got)
	}
	if got := e.s.SessionTurnsInFlight(now.Add(SessionTurnGrace)); len(got) != 0 {
		t.Fatalf("turns after the grace = %v, want none", got)
	}
}

// Sessions that are not running, and a hive with sessions off, report none.
func TestSessionTurnsInFlight_OnlyRunningSessions(t *testing.T) {
	e := newSessionTestEnv(t, true)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	if err := e.s.sessionStoreOrNil().put(sessionRecord{ID: "s1", Vendor: "claude", Status: sessionStatusEnded}); err != nil {
		t.Fatal(err)
	}
	e.rt.setCapture(claudeBusyPane)
	if got := e.s.SessionTurnsInFlight(now); len(got) != 0 {
		t.Fatalf("turns = %v, want none for an ended session", got)
	}

	off := newSessionTestEnv(t, false)
	off.rt.setCapture(claudeBusyPane)
	if got := off.s.SessionTurnsInFlight(now); got != nil {
		t.Fatalf("turns with sessions disabled = %v, want nil", got)
	}
}
