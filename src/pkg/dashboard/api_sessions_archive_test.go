package dashboard

import (
	"net/http"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux"
)

// Archive (hivecommons/hive#23858): PATCH {archived} sets or clears the
// record's archived_at, only for a finished session, with the same
// creator-or-owner check as rename and regroup.

func sessionListEntry(t *testing.T, e *sessionTestEnv, c sessionCaller, id string) map[string]any {
	t.Helper()
	list := decodeSessionJSON(t, e.do(t, c, "GET", "/api/sessions", nil))
	for _, raw := range list["sessions"].([]any) {
		if sess := raw.(map[string]any); sess["id"] == id {
			return sess
		}
	}
	t.Fatalf("session %s not listed", id)
	return nil
}

func TestSessionsArchiveOnlyFinishedSessions(t *testing.T) {
	e := newSessionTestEnv(t, true)
	id := e.createShared(t, callerRW, "spec done")
	rec := e.do(t, callerRW, "PATCH", "/api/sessions/"+id, map[string]any{"archived": true})
	if rec.Code != http.StatusConflict {
		t.Fatalf("archive of a running session = %d, want 409: %s", rec.Code, rec.Body.String())
	}
	if got, _ := e.s.sessionStoreOrNil().get(id); got.ArchivedAt != "" {
		t.Fatalf("running session archived anyway: %+v", got)
	}
	if rec := e.do(t, callerRW, "DELETE", "/api/sessions/"+id, nil); rec.Code != http.StatusOK {
		t.Fatalf("close = %d", rec.Code)
	}
	// Same role check as rename: another writer and the read role may not.
	for _, c := range []sessionCaller{callerRW2, callerRead} {
		if rec := e.do(t, c, "PATCH", "/api/sessions/"+id, map[string]any{"archived": true}); rec.Code != http.StatusForbidden {
			t.Errorf("%s archive = %d, want 403", c.user, rec.Code)
		}
	}
	rec = e.do(t, callerRW, "PATCH", "/api/sessions/"+id, map[string]any{"archived": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("creator archive = %d: %s", rec.Code, rec.Body.String())
	}
	sess := decodeSessionJSON(t, rec)["session"].(map[string]any)
	at, _ := sess["archived_at"].(string)
	if at == "" || sess["group"] != "rfc" || sess["status"] != sessionStatusEnded {
		t.Fatalf("session after archive = %v", sess)
	}
	// Archiving again keeps the first time; nothing on disk is removed.
	if rec := e.do(t, callerOwner, "PATCH", "/api/sessions/"+id, map[string]any{"archived": true}); rec.Code != http.StatusOK {
		t.Fatalf("owner re-archive = %d", rec.Code)
	}
	if got, _ := e.s.sessionStoreOrNil().get(id); got.ArchivedAt != at {
		t.Errorf("archived_at after a second archive = %q, want %q", got.ArchivedAt, at)
	}
	if n := e.rt.removeCount(); n != 0 {
		t.Errorf("archive removed session files (%d removals)", n)
	}
	archived := false
	for _, a := range e.auditActions() {
		if a.Action == auditSessionArchived {
			archived = archived || (strings.Contains(a.Detail, "archived=true") && strings.Contains(a.Detail, id))
		}
		if strings.HasPrefix(a.Action, "session_") && !auditSensitiveActions[a.Action] {
			t.Errorf("%s missing from the sensitive allowlist", a.Action)
		}
	}
	if !archived {
		t.Error("no session_archived audit entry")
	}
}

func TestSessionsArchiveSurvivesRestartAndUnarchiveRestoresGroup(t *testing.T) {
	dir := t.TempDir()
	e := newSessionTestEnvInDir(t, dir)
	id := e.create(t, callerRW, "finished")
	e.do(t, callerRW, "DELETE", "/api/sessions/"+id, nil)
	if rec := e.do(t, callerRW, "PATCH", "/api/sessions/"+id, map[string]any{"archived": true}); rec.Code != http.StatusOK {
		t.Fatalf("archive = %d: %s", rec.Code, rec.Body.String())
	}

	// A later process reads the same store: the session is still archived
	// and still in its group.
	later := newSessionTestEnvInDir(t, dir)
	sess := sessionListEntry(t, later, callerRW, id)
	if at, _ := sess["archived_at"].(string); at == "" || sess["group"] != "rfc" {
		t.Fatalf("listed after restart = %v", sess)
	}

	rec := later.do(t, callerRW, "PATCH", "/api/sessions/"+id, map[string]any{"archived": false})
	if rec.Code != http.StatusOK {
		t.Fatalf("unarchive = %d: %s", rec.Code, rec.Body.String())
	}
	sess = sessionListEntry(t, later, callerRW, id)
	if sess["archived_at"] != "" || sess["group"] != "rfc" {
		t.Errorf("listed after unarchive = %v", sess)
	}
}

func TestSessionsArchivedSessionCanBeDeleted(t *testing.T) {
	e := newSessionTestEnv(t, true)
	id := e.create(t, callerRW, "to delete")
	e.do(t, callerRW, "DELETE", "/api/sessions/"+id, nil)
	e.do(t, callerRW, "PATCH", "/api/sessions/"+id, map[string]any{"archived": true})
	if rec := e.do(t, callerRW, "DELETE", "/api/sessions/"+id, nil); rec.Code != http.StatusAccepted {
		t.Fatalf("delete of an archived session = %d: %s", rec.Code, rec.Body.String())
	}
	e.waitDeleted(t, id)
}

func TestSessionsResumeUnarchives(t *testing.T) {
	e := newSessionTestEnv(t, true)
	id := e.create(t, callerRW, "resume me")
	e.rt.resume[id] = crux.UserSessionResume{SessionID: "abc", Command: "claude --resume abc"}
	e.do(t, callerRW, "DELETE", "/api/sessions/"+id, nil)
	if rec := e.do(t, callerRW, "PATCH", "/api/sessions/"+id, map[string]any{"archived": true}); rec.Code != http.StatusOK {
		t.Fatalf("archive = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := e.do(t, callerRW, "POST", "/api/sessions/"+id+"/resume", nil); rec.Code != http.StatusAccepted {
		t.Fatalf("resume = %d: %s", rec.Code, rec.Body.String())
	}
	if got := e.waitSettled(t, id); got.ArchivedAt != "" {
		t.Errorf("resumed session still archived: %+v", got)
	}
}
