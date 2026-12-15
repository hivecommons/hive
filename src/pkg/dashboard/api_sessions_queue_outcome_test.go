package dashboard

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// waitUndelivered waits for the session's queue to list one undelivered item
// and returns it as the browser sees it.
func waitUndelivered(t *testing.T, e *sessionTestEnv, c sessionCaller, id string) map[string]any {
	t.Helper()
	var got map[string]any
	waitSessionsFor(t, "the undelivered item to be listed", func() bool {
		q := sessionOf(t, e, c, id)["queue"].(map[string]any)
		list, _ := q["undelivered"].([]any)
		if len(list) != 1 || q["length"] != float64(0) {
			return false
		}
		got = list[0].(map[string]any)
		return true
	})
	return got
}

// waitQueueWorkersStopped registers a cleanup that waits for every session
// queue worker to return. A worker keeps writing the session store and audit
// log after the last delivery; without this the test's TempDir can be removed
// under it ("directory not empty", #23710). Cleanups run last-in first-out, so
// call it after the env (and its TempDir) exists.
func waitQueueWorkersStopped(t *testing.T, e *sessionTestEnv) {
	t.Helper()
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

// waitInputAudit waits for a session_input audit entry carrying want.
func waitInputAudit(t *testing.T, e *sessionTestEnv, want string) AuditEntry {
	t.Helper()
	var hit AuditEntry
	waitSessionsFor(t, "the session_input audit with "+want, func() bool {
		for _, a := range e.auditActions() {
			if a.Action == auditSessionInput && strings.Contains(a.Detail, want) {
				hit = a
				return true
			}
		}
		return false
	})
	return hit
}

// An idle-only item that never sees an idle prompt is dropped; the drop is
// audited and listed in the queue block instead of vanishing (#23430).
func TestSessionQueueIdleOnlyDropIsRecordedAndAudited(t *testing.T) {
	e := newSessionTestEnv(t, true)
	withGuidanceWorkspace(t, e)
	off := false
	e.s.deps.Config.Dashboard.Sessions.Autostart = &off
	e.s.sessionQueueTiming.deliverAfter = 20 * time.Millisecond
	e.rt.setCapture("Do you trust the files in this folder?\n❯ 1. Yes\n  2. No")
	id := e.create(t, callerRW, "spec it")
	u := waitUndelivered(t, e, callerRW, id)
	if u["outcome"] != sessionQueueOutcomeDropped || u["reason"] != sessionQueueReasonNoIdle || u["user"] != callerRW.user || u["mine"] != true {
		t.Errorf("undelivered = %+v, want a dropped item of %s's", u, callerRW.user)
	}
	if u["at"] == "" || u["queued_at"] == "" {
		t.Errorf("undelivered = %+v, want timestamps", u)
	}
	if got := e.rt.typedTexts(); len(got) != 0 {
		t.Errorf("typed = %q, want nothing without an idle prompt", got)
	}
	a := waitInputAudit(t, e, "outcome=dropped")
	if a.User != callerRW.user || !strings.Contains(a.Detail, "session="+id) || !strings.Contains(a.Detail, "reason=no_idle_prompt") {
		t.Errorf("drop audit = %+v", a)
	}
}

// A SendText error is listed as failed, audited, and the queue moves on.
func TestSessionQueueSendFailureIsRecorded(t *testing.T) {
	e := newSessionTestEnv(t, true)
	fastSessionQueue(t, e)
	waitQueueWorkersStopped(t, e)
	id := e.create(t, callerRW, "typing")
	e.rt.setCapture(claudeIdlePane)
	rt, ok := e.s.sessionsRuntime()
	if !ok {
		t.Fatal("sessions runtime not enabled")
	}
	// The fake refuses an escape byte; the handler would reject it with 400,
	// so it is queued directly to make delivery itself fail.
	if _, _, ok := e.s.enqueueSessionInput(id, sessionQueueItem{User: callerRW.user, Text: "boom\x1b", Submit: true}); !ok {
		t.Fatal("enqueue failed")
	}
	e.s.ensureSessionQueueWorker(rt, e.s.sessionStoreOrNil(), id)
	u := waitUndelivered(t, e, callerRW, id)
	if u["outcome"] != sessionQueueOutcomeFailed || u["reason"] != sessionQueueReasonSendFailed || u["bytes"] != float64(5) || u["submit"] != true {
		t.Errorf("undelivered = %+v, want a failed 5-byte send-and-run", u)
	}
	if other := sessionOf(t, e, callerOwner, id)["queue"].(map[string]any)["undelivered"].([]any)[0].(map[string]any); other["mine"] != false {
		t.Errorf("owner view = %+v, want mine=false", other)
	}
	a := waitInputAudit(t, e, "outcome=failed")
	if a.User != callerRW.user || !strings.Contains(a.Detail, "session="+id) {
		t.Errorf("failure audit = %+v", a)
	}
	// A later send is still delivered and adds nothing to the list.
	if rec := e.do(t, callerRW, "POST", "/api/sessions/"+id+"/input", map[string]any{"text": "fine"}); rec.Code != http.StatusAccepted {
		t.Fatalf("input = %d: %s", rec.Code, rec.Body.String())
	}
	waitSessionsFor(t, "the next send to be typed", func() bool { return len(e.rt.typedTexts()) == 1 })
	if list := e.s.sessionQueueSnapshot(id, callerRW.user).Undelivered; len(list) != 1 {
		t.Errorf("undelivered = %+v, want only the failed item", list)
	}
}

// The list keeps the newest few and forgets entries past the TTL.
func TestSessionQueueUndeliveredBoundedAndExpires(t *testing.T) {
	e := newSessionTestEnv(t, true)
	clock := &fakeQueueClock{cur: time.Unix(1_700_000_000, 0)}
	e.s.sessionQueueTiming.now = clock.Now
	for i := 0; i < sessionQueueMaxUndelivered+3; i++ {
		e.s.recordSessionQueueUndelivered("s1", sessionQueueItem{ID: string(rune('a' + i)), User: "rita", Text: "x"}, sessionQueueOutcomeFailed, sessionQueueReasonSendFailed)
	}
	v := e.s.sessionQueueSnapshot("s1", "rita")
	if len(v.Undelivered) != sessionQueueMaxUndelivered || v.Undelivered[0].ID != "d" {
		t.Fatalf("undelivered = %+v, want the newest %d", v.Undelivered, sessionQueueMaxUndelivered)
	}
	clock.Advance(sessionQueueUndeliveredTTL + time.Second)
	if v := e.s.sessionQueueSnapshot("s1", "rita"); len(v.Undelivered) != 0 {
		t.Errorf("undelivered after the TTL = %+v, want none", v.Undelivered)
	}
}
