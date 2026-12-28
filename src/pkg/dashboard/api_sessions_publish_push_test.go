package dashboard

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/hivecommons/hive/crux"
)

// The publish action's "push" flag (#21732): the hive pushes the session's
// own hive-session/<id> branch, behind the same checks as filing issues.

const publishTestCommit = "0123456789abcdef0123456789abcdef01234567"

// fakePushRuntime is the fake session runtime with the hive-side branch push.
type fakePushRuntime struct {
	*fakeSessionRuntime
	mu        sync.Mutex
	pushes    [][2]string
	workflows []bool
	err       error
	// commit is the commit a push reports, publishTestCommit when empty.
	commit string
}

func (f *fakePushRuntime) PushSessionBranch(_ context.Context, id, repo string, workflows func() bool, _ *crux.UserSessionWorkflowConfirmation) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pushes = append(f.pushes, [2]string{id, repo})
	used := workflows()
	f.workflows = append(f.workflows, used)
	if f.err != nil {
		return "", "", f.err
	}
	commit := f.commit
	if commit == "" {
		commit = publishTestCommit
	}
	tier := crux.UserSessionPushTierContributor
	if used {
		tier = crux.UserSessionPushTierWorkflows
	}
	return commit, tier, nil
}

func (f *fakePushRuntime) pushCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.pushes)
}

func newPushTestEnv(t *testing.T, publish *bool) (*sessionTestEnv, *fakePublishGH, *fakePushRuntime) {
	t.Helper()
	e, gh := newPublishTestEnv(t, publish)
	p := &fakePushRuntime{fakeSessionRuntime: e.rt}
	e.s.deps.Sessions = p
	return e, gh, p
}

func pushOnlyBody() map[string]any { return map[string]any{"push": true} }

func TestSessionPublishPushRefusedWhenDisabled(t *testing.T) {
	off := false
	for name, publish := range map[string]*bool{"unset": nil, "false": &off} {
		t.Run(name, func(t *testing.T) {
			e, gh, p := newPushTestEnv(t, publish)
			id := e.create(t, callerRW, "spec")
			rec := e.publishReq(t, callerRW, id, pushOnlyBody(), nil)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("push with the feature %s = %d %s, want 403", name, rec.Code, rec.Body.String())
			}
			if p.pushCount() != 0 || gh.writes() != 0 {
				t.Fatalf("a disabled publish pushed %v or wrote %d", p.pushes, gh.writes())
			}
		})
	}
}

func TestSessionPublishPushRefusesAnotherRepository(t *testing.T) {
	e, _, p := newPushTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	for _, repo := range []string{"acme/other", "evil/widgets"} {
		body := pushOnlyBody()
		body["repo"] = repo
		if rec := e.publishReq(t, callerRW, id, body, nil); rec.Code != http.StatusForbidden {
			t.Errorf("push naming %s = %d %s, want 403", repo, rec.Code, rec.Body.String())
		}
	}
	// A later change of the configured workspace never redirects the push.
	e.s.deps.Config.Dashboard.Sessions.WorkspaceRepo = "acme/elsewhere"
	if rec := e.publishReq(t, callerRW, id, pushOnlyBody(), nil); rec.Code != http.StatusForbidden {
		t.Errorf("push from a session in a former workspace repo = %d %s, want 403", rec.Code, rec.Body.String())
	}
	if p.pushCount() != 0 {
		t.Fatalf("pushed for another repository: %v", p.pushes)
	}
}

// TestSessionPublishPushRefusesAnotherBranch: the request cannot name a
// branch, and the branch check refuses any branch but the session's own.
func TestSessionPublishPushRefusesAnotherBranch(t *testing.T) {
	e, _, p := newPushTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	other := e.create(t, callerRW, "other")
	for _, extra := range []map[string]any{
		{"branch": sessionBranch(other)},
		{"ref": "refs/heads/main"},
		{"refspec": "+refs/heads/hive-session/" + other + ":refs/heads/main"},
		{"force": true},
	} {
		body := pushOnlyBody()
		for k, v := range extra {
			body[k] = v
		}
		if rec := e.publishReq(t, callerRW, id, body, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("push with %v = %d %s, want 400", extra, rec.Code, rec.Body.String())
		}
	}
	if p.pushCount() != 0 {
		t.Fatalf("pushed: %v", p.pushes)
	}
	rec, _ := e.s.sessionStoreOrNil().get(id)
	actor := sessionActor{user: callerRW.user, write: true}
	for _, req := range []sessionPublishRequest{
		{Repo: publishTestRepo, Branch: sessionBranch(other)},
		{Repo: publishTestRepo, Branch: "main"},
		{Repo: publishTestRepo, Branch: sessionBranch(id), Force: true},
	} {
		if err := authorizeSessionPublish(e.s.deps.Config, &rec, actor, req); err == nil {
			t.Errorf("authorized %+v", req)
		}
	}
}

func TestSessionPublishPushRefusesCallerWhoDoesNotOwnTheSession(t *testing.T) {
	e, _, p := newPushTestEnv(t, publishOn())
	id := e.createShared(t, callerRW, "jam")
	for _, c := range []sessionCaller{callerRW2, callerOwner, callerRead} {
		if rec := e.publishReq(t, c, id, pushOnlyBody(), nil); rec.Code < 400 {
			t.Errorf("push by %s = %d, want refused", c.user, rec.Code)
		}
	}
	if p.pushCount() != 0 {
		t.Fatalf("pushed for a caller who is not the creator: %v", p.pushes)
	}
}

func TestSessionPublishPushOnlyPushesTheSessionsOwnBranch(t *testing.T) {
	e, gh, p := newPushTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	rec := e.publishReq(t, callerRW, id, pushOnlyBody(), nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("push = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if len(p.pushes) != 1 || p.pushes[0] != [2]string{id, publishTestRepo} {
		t.Fatalf("pushes = %v, want the session's own id and repository", p.pushes)
	}
	if gh.writes() != 0 {
		t.Errorf("a push-only publish filed issues: %+v", gh.creates)
	}
	out, _ := decodeSessionJSON(t, rec)["publish"].(map[string]any)
	push, _ := out["push"].(map[string]any)
	if push["branch"] != "hive-session/"+id || push["commit"] != publishTestCommit {
		t.Errorf("publish.push = %v", push)
	}
	if push["tier"] != crux.UserSessionPushTierContributor {
		t.Errorf("publish.push tier = %v, want %q", push["tier"], crux.UserSessionPushTierContributor)
	}
	found := false
	for _, a := range e.auditActions() {
		if a.Action == auditSessionPublish && strings.Contains(a.Detail, "branch=hive-session/"+id) &&
			strings.Contains(a.Detail, "commit="+publishTestCommit) &&
			strings.Contains(a.Detail, "tier="+crux.UserSessionPushTierContributor) &&
			strings.Contains(a.Detail, "outcome="+sessionPublishOutcomePublished) {
			found = true
		}
	}
	if !found {
		t.Errorf("no session_publish audit entry for the push: %+v", e.auditActions())
	}
}

func TestSessionPublishPushThenFilesIssues(t *testing.T) {
	e, gh, p := newPushTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	body := publishBody("Part one")
	body["push"] = true
	rec := e.publishReq(t, callerRW, id, body, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("publish = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if p.pushCount() != 1 || len(gh.creates) != 2 {
		t.Fatalf("pushes = %v creates = %d, want one push and two issues", p.pushes, len(gh.creates))
	}
	out, _ := decodeSessionJSON(t, rec)["publish"].(map[string]any)
	if out["push"] == nil || out["rfc"] == nil {
		t.Errorf("publish = %v, want both the push and the RFC", out)
	}
}

func TestSessionPublishFailedPushFilesNothing(t *testing.T) {
	e, gh, p := newPushTestEnv(t, publishOn())
	p.err = errors.New("git push: rejected")
	id := e.create(t, callerRW, "spec")
	body := publishBody("Part one")
	body["push"] = true
	rec := e.publishReq(t, callerRW, id, body, nil)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "rejected") {
		t.Fatalf("publish = %d %s, want 502 with the push error", rec.Code, rec.Body.String())
	}
	if gh.writes() != 0 {
		t.Errorf("filed issues after a failed push: %+v", gh.creates)
	}
	failed := false
	for _, a := range e.auditActions() {
		if a.Action == auditSessionPublish && strings.Contains(a.Detail, "outcome="+sessionPublishOutcomeFailed) {
			failed = true
		}
	}
	if !failed {
		t.Error("no failed session_publish audit entry")
	}
}

func TestSessionPublishPushWithoutPusherIs503(t *testing.T) {
	e, _ := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	if rec := e.publishReq(t, callerRW, id, pushOnlyBody(), nil); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("push on a runtime that cannot push = %d %s, want 503", rec.Code, rec.Body.String())
	}
}

// TestSessionPublishWithoutPushNeverPushes: filing issues alone never pushes.
func TestSessionPublishWithoutPushNeverPushes(t *testing.T) {
	e, _, p := newPushTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	if rec := e.publishReq(t, callerRW, id, publishBody(), nil); rec.Code != http.StatusCreated {
		t.Fatalf("publish = %d %s", rec.Code, rec.Body.String())
	}
	if p.pushCount() != 0 {
		t.Fatalf("pushed without being asked: %v", p.pushes)
	}
}
