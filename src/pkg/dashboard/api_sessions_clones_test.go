package dashboard

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/hivecommons/hive/crux"
)

const cloneLedgerTestRepo = "acme/widgets"

// createIn creates a session of c on repo ("" for no repository).
func createIn(t *testing.T, e *sessionTestEnv, c sessionCaller, repo string) {
	t.Helper()
	cfg := &e.s.deps.Config.Dashboard.Sessions
	was := cfg.WorkspaceRepo
	cfg.WorkspaceRepo = repo
	defer func() { cfg.WorkspaceRepo = was }()
	id := e.create(t, c, "theirs")
	if rec, _ := e.s.sessionStoreOrNil().get(id); rec.WorkspaceRepo != repo {
		t.Fatalf("the session opened in %q, want %q", rec.WorkspaceRepo, repo)
	}
}

// ownerPublishWorkflows publishes the owner's session id and returns whether
// the push asked for the Workflows tier.
func ownerPublishWorkflows(t *testing.T, e *sessionTestEnv, p *fakePushRuntime, id string) bool {
	t.Helper()
	before := len(p.workflows)
	if rec := e.publishReq(t, callerOwner, id, pushOnlyBody(), nil); rec.Code != http.StatusCreated {
		t.Fatalf("/publish by the owner = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if len(p.workflows) != before+1 {
		t.Fatalf("the publish pushed %d times, want once", len(p.workflows)-before)
	}
	return p.workflows[before]
}

// Every session on the hive can write every shared clone, so an owner's publish
// gets the Workflows tier only while the hive has never had a session but an
// owner's (#26983).
func TestSessionPublishWorkflowsNeedsAHiveOnlyOwnersUsed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		other func(t *testing.T, e *sessionTestEnv)
		want  bool
	}{
		{"no other session", func(*testing.T, *sessionTestEnv) {}, true},
		{"another owner's session", func(t *testing.T, e *sessionTestEnv) { e.create(t, callerOwner2, "theirs") }, true},
		{"a read-write user's session", func(t *testing.T, e *sessionTestEnv) { e.create(t, callerRW, "theirs") }, false},
		{"a read-write user's deleted session", func(t *testing.T, e *sessionTestEnv) {
			id := e.create(t, callerRW, "theirs")
			if err := e.s.sessionStoreOrNil().remove(id); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"a read-write user's session on another repository", func(t *testing.T, e *sessionTestEnv) {
			createIn(t, e, callerRW, "acme/other")
		}, false},
		{"another owner's session on another repository", func(t *testing.T, e *sessionTestEnv) {
			createIn(t, e, callerOwner2, "acme/other")
		}, true},
		{"a read-write user's session without a repository", func(t *testing.T, e *sessionTestEnv) {
			createIn(t, e, callerRW, "")
		}, false},
		{"an owner's session shared from the start", func(t *testing.T, e *sessionTestEnv) { e.createShared(t, callerOwner2, "theirs") }, false},
		{"an owner's session that was shared for a while", func(t *testing.T, e *sessionTestEnv) {
			id := e.create(t, callerOwner2, "theirs")
			for _, shared := range []bool{true, false} {
				if rec := e.do(t, callerOwner2, "PATCH", "/api/sessions/"+id, map[string]any{"shared": shared}); rec.Code != http.StatusOK {
					t.Fatalf("PATCH shared=%v = %d %s, want 200", shared, rec.Code, rec.Body.String())
				}
			}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _, p := newPushTestEnv(t, publishOn())
			tc.other(t, e)
			id := e.create(t, callerOwner, "spec")
			if got := ownerPublishWorkflows(t, e, p, id); got != tc.want {
				t.Errorf("other session first: workflows = %v, want %v", got, tc.want)
			}

			e, _, p = newPushTestEnv(t, publishOn())
			id = e.create(t, callerOwner, "spec")
			tc.other(t, e)
			if got := ownerPublishWorkflows(t, e, p, id); got != tc.want {
				t.Errorf("other session second: workflows = %v, want %v", got, tc.want)
			}
		})
	}
}

// A clone that was there before the ledger may have been used by sessions
// nobody recorded: an owner's new session in it stays off the tier.
func TestSessionPublishWorkflowsRefusesACloneFromBeforeTheLedger(t *testing.T) {
	e, _, p := newPushTestEnv(t, publishOn())
	repo := e.s.deps.Config.SessionsWorkspaceRepo()
	if err := os.MkdirAll(e.rt.WorkspaceDir(repo), 0o755); err != nil {
		t.Fatal(err)
	}
	id := e.create(t, callerOwner, "spec")
	if ownerPublishWorkflows(t, e, p, id) {
		t.Error("a clone with an unknown history got the Workflows tier")
	}
}

// A jam session is recorded as one every read-write user can use.
func TestCreateJamSessionTakesTheCloneOffTheWorkflowsTier(t *testing.T) {
	e := newJamTestEnv(t)
	e.s.deps.Config.Dashboard.Sessions.WorkspaceRepo = publishTestRepo
	js, _ := createJam(t, e, "jam") // waits for the start and the pluk goroutine
	st := e.s.sessionStoreOrNil()
	rec, ok := st.get(js.ID)
	if !ok {
		t.Fatal("no record")
	}
	h := st.clones.clones[rec.WorkspaceRepo]
	if h == nil {
		t.Fatalf("the ledger does not know %q", rec.WorkspaceRepo)
	}
	if ownerAlone, known := h.Sessions[js.ID]; !known || ownerAlone {
		t.Errorf("ledger entry = %v, %v; want one that is not an owner's alone", ownerAlone, known)
	}
}

// A session from before the ledger is recorded when it is resumed, and one
// that was recorded keeps its entry.
func TestSessionResumeRecordsTheClone(t *testing.T) {
	for name, forget := range map[string]bool{"from before the ledger": true, "recorded": false} {
		t.Run(name, func(t *testing.T) {
			e, _, _ := newPushTestEnv(t, publishOn())
			id := e.create(t, callerOwner, "spec")
			st := e.s.sessionStoreOrNil()
			e.rt.resume[id] = crux.UserSessionResume{SessionID: "abc", Command: "claude --resume abc"}
			e.do(t, callerOwner, "DELETE", "/api/sessions/"+id, nil)
			rec, ok := st.get(id)
			if !ok || rec.Status != sessionStatusEnded {
				t.Fatalf("record after the close = %+v, %v; want ended", rec, ok)
			}
			if forget {
				delete(st.clones.clones[rec.WorkspaceRepo].Sessions, id)
			}
			if rec := e.do(t, callerOwner, "POST", "/api/sessions/"+id+"/resume", nil); rec.Code != http.StatusAccepted {
				t.Fatalf("resume = %d %s, want 202", rec.Code, rec.Body.String())
			}
			e.waitSettled(t, id)
			e.waitStartWorkerDone(t, id)
			if got := st.clones.ownersOnly(rec.WorkspaceRepo, id); got == forget {
				t.Errorf("ownersOnly = %v after the resume, want %v", got, !forget)
			}
		})
	}
}

func TestSessionCloneLedger(t *testing.T) {
	dir := t.TempDir()
	l := openSessionCloneLedger(dir)
	mustAdd := func(l *sessionCloneLedger, repo, id string, ownerAlone, absent bool) {
		t.Helper()
		if err := l.add(repo, id, ownerAlone, absent); err != nil {
			t.Fatal(err)
		}
	}
	if l.ownersOnly(cloneLedgerTestRepo, "a") {
		t.Error("a repository the ledger does not know passed")
	}
	mustAdd(l, cloneLedgerTestRepo, "a", true, true)
	mustAdd(l, cloneLedgerTestRepo, "b", true, false)
	mustAdd(l, "acme/other", "c", true, true)
	mustAdd(l, "", "d", true, false)

	// It survives a restart.
	l = openSessionCloneLedger(dir)
	if !l.ownersOnly(cloneLedgerTestRepo, "a") || !l.ownersOnly(cloneLedgerTestRepo, "b") {
		t.Error("a clone only owners used was refused after a reload")
	}
	if l.ownersOnly(cloneLedgerTestRepo, "unrecorded") {
		t.Error("a session the ledger does not know passed")
	}
	if l.ownersOnly("", "d") {
		t.Error("a session without a repository passed")
	}
	if fi, err := os.Stat(l.path); err != nil || fi.Mode().Perm() != sessionsStoreFileMode {
		t.Errorf("ledger file = %v, %v; want mode %o", fi, err, sessionsStoreFileMode)
	}

	// Sharing is for good: neither a second add nor a reload undoes it.
	if err := l.share("acme/other", "c"); err != nil {
		t.Fatal(err)
	}
	mustAdd(l, "acme/other", "c", true, true)
	if openSessionCloneLedger(dir).ownersOnly(cloneLedgerTestRepo, "a") {
		t.Error("a clone passed on a hive that has a shared session")
	}
}

// A use by someone who is not a verified hive owner ends an owner's-alone
// entry for good, the same way a share does: neither a re-add nor a reload
// undoes it.
func TestSessionCloneLedgerUsedByNonOwner(t *testing.T) {
	dir := t.TempDir()
	l := openSessionCloneLedger(dir)
	if err := l.add(cloneLedgerTestRepo, "a", true, true); err != nil {
		t.Fatal(err)
	}
	// A session the ledger does not know is already not an owner's alone.
	if err := l.usedByNonOwner(cloneLedgerTestRepo, "unknown"); err != nil {
		t.Fatal(err)
	}
	if err := l.usedByNonOwner(cloneLedgerTestRepo, "a"); err != nil {
		t.Fatal(err)
	}
	if l.ownersOnly(cloneLedgerTestRepo, "a") {
		t.Error("a session a non-owner used still counted as an owner's alone")
	}
	l = openSessionCloneLedger(dir)
	if err := l.add(cloneLedgerTestRepo, "a", true, true); err != nil {
		t.Fatal(err)
	}
	if l.ownersOnly(cloneLedgerTestRepo, "a") {
		t.Error("a re-added session counted as an owner's alone again")
	}
}

// A session in the store that the ledger does not know, from before it or from
// a release without it that ran in between, takes the hive off the tier.
func TestSessionCloneLedgerAdoptsUnknownSessions(t *testing.T) {
	dir := t.TempDir()
	l := openSessionCloneLedger(dir)
	if err := l.add(cloneLedgerTestRepo, "a", true, true); err != nil {
		t.Fatal(err)
	}
	if err := l.adopt(map[string]string{"a": cloneLedgerTestRepo}); err != nil {
		t.Fatal(err)
	}
	if !l.ownersOnly(cloneLedgerTestRepo, "a") {
		t.Fatal("adopting a session the ledger knows changed it")
	}
	if err := l.adopt(map[string]string{"a": cloneLedgerTestRepo, "old": ""}); err != nil {
		t.Fatal(err)
	}
	for name, l := range map[string]*sessionCloneLedger{"now": l, "after a restart": openSessionCloneLedger(dir)} {
		if l.ownersOnly(cloneLedgerTestRepo, "a") {
			t.Errorf("%s: a hive with a session nobody recorded passed", name)
		}
	}
}

// The store is compared with the ledger when the dashboard opens it.
func TestSessionStoreOpenAdoptsUnknownSessions(t *testing.T) {
	for name, store := range map[string]string{
		"a session from before the ledger": `[{"id":"` + publishTestSessionID + `","status":"ended"}]`,
		"an unreadable store":              `not json`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, sessionsStoreFileName), []byte(store), sessionsStoreFileMode); err != nil {
				t.Fatal(err)
			}
			e := newSessionTestEnvInDir(t, dir)
			st := e.s.sessionStoreOrNil()
			if st == nil {
				t.Fatal("no store")
			}
			if err := st.clones.add(cloneLedgerTestRepo, "new", true, true); err != nil {
				t.Fatal(err)
			}
			if st.clones.ownersOnly(cloneLedgerTestRepo, "new") {
				t.Error("an owner's new session got the Workflows tier")
			}
		})
	}
}

// An unreadable ledger is kept aside, and forgetting it never grants the tier
// to a clone that already exists.
func TestSessionCloneLedgerUnreadable(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, sessionClonesFileName)
	if err := os.WriteFile(path, []byte("not json"), sessionsStoreFileMode); err != nil {
		t.Fatal(err)
	}
	l := openSessionCloneLedger(dir)
	if l.loadErr == nil || l.stuck != nil {
		t.Fatalf("loadErr = %v, stuck = %v; want a load error and a ledger moved aside", l.loadErr, l.stuck)
	}
	aside, err := filepath.Glob(path + sessionClonesCorruptSuffix + "*")
	if err != nil || len(aside) != 1 {
		t.Fatalf("aside = %v, %v; want one copy", aside, err)
	}
	if err := l.add(cloneLedgerTestRepo, "a", true, false); err != nil {
		t.Fatal(err)
	}
	if l.ownersOnly(cloneLedgerTestRepo, "a") {
		t.Error("an existing clone passed after its history was lost")
	}

	// One that cannot be moved aside is neither replaced nor trusted.
	l.stuck = os.ErrPermission
	if err := l.add("acme/new", "b", true, true); err == nil {
		t.Error("a stuck ledger recorded a session")
	}
	if l.ownersOnly("acme/new", "b") {
		t.Error("a stuck ledger granted the tier")
	}
}

// A change that cannot be saved is reported and not kept, so the caller
// refuses the session.
func TestSessionCloneLedgerSaveFailure(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	l := openSessionCloneLedger(t.TempDir())
	l.path = filepath.Join(file, sessionClonesFileName)
	if err := l.add(cloneLedgerTestRepo, "a", true, true); err == nil {
		t.Fatal("an unsaved change was reported as saved")
	}
	if len(l.clones) != 0 {
		t.Errorf("an unsaved change was kept: %v", l.clones)
	}
}
