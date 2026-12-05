package dashboard

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
)

// withGuidanceWorkspace gives the env a spek workspace repo, an idle pane and
// fast queue pacing, and waits for every queue worker before the test ends.
func withGuidanceWorkspace(t *testing.T, e *sessionTestEnv) {
	t.Helper()
	e.s.deps.Config.Project.Org, e.s.deps.Config.Project.PrimaryRepo = "acme", "widgets"
	e.s.sessionQueueTiming = sessionQueuePacing{poll: time.Millisecond, postDeliver: time.Millisecond}
	e.rt.setCapture("›")
	t.Cleanup(func() {
		waitSessionsFor(t, "all session queue workers to stop", func() bool {
			e.s.sessionQueuesMu.Lock()
			defer e.s.sessionQueuesMu.Unlock()
			for _, q := range e.s.sessionQueues {
				if q.running {
					return false
				}
			}
			return true
		})
	})
}

// The guidance names the three steps, says not to implement, and describes
// publishing as the session can actually do it: no hive credential, a dry
// run, and the person's own login for anything that touches GitHub.
func TestSessionGuidanceText(t *testing.T) {
	if got := sessionGuidance("", "abc123"); got != "" {
		t.Errorf("guidance without a workspace = %q, want none", got)
	}
	g := sessionGuidance("acme/widgets", "abc123")
	for _, want := range []string{
		"acme/widgets",
		"hive-session/abc123",
		"spek-new",
		"spek-plan",
		"do not implement",
		"no hive GitHub credential",
		"spektacular publish <name> --dry-run",
		"own login",
		".spektacular/",
	} {
		if !strings.Contains(g, want) {
			t.Errorf("guidance lacks %q:\n%s", want, g)
		}
	}
	if strings.Contains(g, "\n") {
		t.Errorf("guidance is not one line: %q", g)
	}
	clean, err := crux.SanitizeUserSessionInput(g)
	if err != nil || clean != g {
		t.Errorf("guidance does not pass the Send sanitiser unchanged: %v", err)
	}
	if int64(len(g)) > defaultSessionsMaxInputBytes {
		t.Errorf("guidance is %d bytes, over the Send cap %d", len(g), defaultSessionsMaxInputBytes)
	}
}

// A new session in the spek workspace gets the guidance as its first Send,
// delivered once it runs and audited for the creator.
func TestSessionCreateQueuesSpekGuidance(t *testing.T) {
	e := newSessionTestEnv(t, true)
	withGuidanceWorkspace(t, e)
	id := e.create(t, callerRW, "spec it")
	want := sessionGuidance("acme/widgets", id)
	waitSessionsFor(t, "the guidance Send", func() bool { return len(e.rt.typedTexts()) > 0 })
	if got := e.rt.typedTexts(); len(got) != 1 || got[0] != want {
		t.Fatalf("typed = %q, want the guidance only", got)
	}
	waitSessionsFor(t, "the session_input audit", func() bool {
		for _, a := range e.auditActions() {
			if a.Action == auditSessionInput && a.User == callerRW.user {
				return true
			}
		}
		return false
	})
}

// A session without a workspace has no spek skills to point at: nothing is
// queued.
func TestSessionCreateWithoutWorkspaceQueuesNoGuidance(t *testing.T) {
	e := newSessionTestEnv(t, true)
	e.s.sessionQueueTiming = sessionQueuePacing{poll: time.Millisecond, postDeliver: time.Millisecond}
	e.rt.setCapture("›")
	id := e.create(t, callerRW, "plain")
	if v := e.s.sessionQueueSnapshot(id, callerRW.user); v.Length != 0 {
		t.Errorf("queue = %+v, want empty", v)
	}
	if got := e.rt.typedTexts(); len(got) != 0 {
		t.Errorf("typed = %q, want nothing", got)
	}
}

// A start that fails never delivers the guidance.
func TestSessionGuidanceDroppedWhenTheStartFails(t *testing.T) {
	e := newSessionTestEnv(t, true)
	withGuidanceWorkspace(t, e)
	e.rt.startFn = func(crux.UserSessionSpec) error { return errors.New("clone failed") }
	rec := e.do(t, callerRW, "POST", "/api/sessions", map[string]string{"name": "x", "vendor": "claude"})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body.String())
	}
	id, _ := decodeSessionJSON(t, rec)["session"].(map[string]any)["id"].(string)
	if got := e.waitSettled(t, id); got.Status != sessionStatusFailed {
		t.Fatalf("record = %+v, want failed", got)
	}
	waitSessionsFor(t, "the guidance to be dropped", func() bool {
		return e.s.sessionQueueSnapshot(id, callerRW.user).Length == 0
	})
	if got := e.rt.typedTexts(); len(got) != 0 {
		t.Errorf("typed = %q, want nothing for a session that never ran", got)
	}
}

// Nobody asked for the guidance Send, so it must not fail open into a trust or
// sign-in screen: with auto-answer off and no idle prompt it is dropped.
func TestSessionGuidanceNotTypedWithoutAnIdlePrompt(t *testing.T) {
	e := newSessionTestEnv(t, true)
	withGuidanceWorkspace(t, e)
	off := false
	e.s.deps.Config.Dashboard.Sessions.Autostart = &off
	e.s.sessionQueueTiming.deliverAfter = 20 * time.Millisecond
	e.rt.setCapture("Do you trust the files in this folder?\n❯ 1. Yes\n  2. No")
	id := e.create(t, callerRW, "spec it")
	waitSessionsFor(t, "the guidance to be dropped", func() bool {
		return e.s.sessionQueueSnapshot(id, callerRW.user).Length == 0
	})
	if got := e.rt.typedTexts(); len(got) != 0 {
		t.Errorf("typed = %q, want nothing without an idle prompt", got)
	}
}
