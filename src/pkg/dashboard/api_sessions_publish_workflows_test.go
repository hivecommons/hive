package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
)

// A publish may push .github/workflows/ changes only when the person asking
// is a hive owner. Both publish routes follow the same rule.
func TestSessionPublishPushesWorkflowsOnlyForOwner(t *testing.T) {
	for _, tc := range []struct {
		caller sessionCaller
		want   []bool
	}{
		{callerOwner, []bool{true}},
		{callerRW, []bool{false}},
	} {
		e, _, p := newPushTestEnv(t, publishOn())
		id := e.create(t, tc.caller, "spec")
		if rec := e.publishReq(t, tc.caller, id, pushOnlyBody(), nil); rec.Code != http.StatusCreated {
			t.Fatalf("/publish by %s = %d %s, want 201", tc.caller.user, rec.Code, rec.Body.String())
		}
		if !slices.Equal(p.workflows, tc.want) {
			t.Errorf("/publish by %s: workflows = %v, want %v", tc.caller.user, p.workflows, tc.want)
		}

		e2, _, rt := newPublishRequestEnv(t, publishOn())
		id = e2.create(t, tc.caller, "spec")
		if rec := e2.publishRequestReq(t, tc.caller, id, `{"name":"plan"}`); rec.Code != http.StatusCreated {
			t.Fatalf("/publish-request by %s = %d %s, want 201", tc.caller.user, rec.Code, rec.Body.String())
		}
		if !slices.Equal(rt.workflows, tc.want) {
			t.Errorf("/publish-request by %s: workflows = %v, want %v", tc.caller.user, rt.workflows, tc.want)
		}
	}
}

// Both routes must refuse the push itself, before filing a single issue.
func TestSessionPublishConfirmsWorkflowChanges(t *testing.T) {
	for _, route := range []string{"/publish", "/publish-request"} {
		t.Run(route, func(t *testing.T) {
			e, gh, rt := newPublishRequestEnv(t, publishOn())
			id := e.create(t, callerOwner, "spec")
			rt.workflowFiles = []string{".github/workflows/ci.yml", ".github/workflows/release.yml"}
			post := func(confirmed *crux.UserSessionWorkflowConfirmation) *httptest.ResponseRecorder {
				body := publishBody()
				body["push"] = true
				if route == "/publish-request" {
					body = map[string]any{"name": "plan"}
				}
				if confirmed != nil {
					body["confirm_workflows"] = confirmed
				}
				if route == "/publish" {
					return e.publishReq(t, callerOwner, id, body, nil)
				}
				raw, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				return e.publishRequestReq(t, callerOwner, id, string(raw))
			}

			refusal := post(nil)
			var response struct {
				Changes *crux.UserSessionWorkflowConfirmation `json:"workflow_confirmation"`
			}
			if err := json.Unmarshal(refusal.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if refusal.Code != http.StatusConflict || response.Changes == nil ||
				response.Changes.Commit != publishTestCommit || !slices.Equal(response.Changes.Files, rt.workflowFiles) {
				t.Fatalf("unconfirmed publish = %d %s", refusal.Code, refusal.Body.String())
			}
			if rt.pushCount() != 0 || gh.writes() != 0 {
				t.Fatal("unconfirmed publish pushed or filed issues")
			}
			if rec := post(response.Changes); rec.Code != http.StatusCreated || rt.pushCount() != 1 || gh.writes() == 0 {
				t.Fatalf("confirmed publish = %d %s, pushes=%d, writes=%d", rec.Code, rec.Body.String(), rt.pushCount(), gh.writes())
			}
		})
	}
}

func TestSessionPublishRequestFileCannotConfirmWorkflows(t *testing.T) {
	e, gh, rt := newPublishRequestEnv(t, publishOn())
	id := e.create(t, callerOwner, "spec")
	rt.workflowFiles = []string{".github/workflows/ci.yml"}
	rt.files["plan"] = []byte(`{"rfc":{"title":"T","body":"B"},"confirm_workflows":{"commit":"` + publishTestCommit + `","files":[".github/workflows/ci.yml"]}}`)
	rec := e.publishRequestReq(t, callerOwner, id, `{"name":"plan"}`)
	if rec.Code != http.StatusBadRequest || rt.pushCount() != 0 || gh.writes() != 0 {
		t.Fatalf("confirmation from hand-over file = %d %s", rec.Code, rec.Body.String())
	}
}

// A session saved before the hive kept its sharing history may have been
// shared and unshared again, so an owner's publish of it stays off the
// Workflows tier, also after a later PATCH (#26983).
func TestSessionPublishNeverPushesWorkflowsWithoutSharingHistory(t *testing.T) {
	// The record as an older hive wrote it: private now, no never_shared key.
	var old sessionRecord
	if err := json.Unmarshal([]byte(`{"shared":false}`), &old); err != nil {
		t.Fatal(err)
	}
	forget := func(r *sessionRecord) { r.Shared, r.NeverShared = old.Shared, old.NeverShared }

	e, _, p := newPushTestEnv(t, publishOn())
	id := e.create(t, callerOwner, "spec")
	if _, _, err := e.s.sessionStoreOrNil().update(id, forget); err != nil {
		t.Fatal(err)
	}
	if rec := e.do(t, callerOwner, "PATCH", "/api/sessions/"+id, map[string]any{"shared": false}); rec.Code != http.StatusOK {
		t.Fatalf("PATCH = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if rec := e.publishReq(t, callerOwner, id, pushOnlyBody(), nil); rec.Code != http.StatusCreated {
		t.Fatalf("/publish by the owner = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if !slices.Equal(p.workflows, []bool{false}) {
		t.Errorf("/publish without sharing history: workflows = %v, want [false]", p.workflows)
	}

	e2, _, rt := newPublishRequestEnv(t, publishOn())
	id = e2.create(t, callerOwner, "spec")
	if _, _, err := e2.s.sessionStoreOrNil().update(id, forget); err != nil {
		t.Fatal(err)
	}
	if rec := e2.publishRequestReq(t, callerOwner, id, `{"name":"plan"}`); rec.Code != http.StatusCreated {
		t.Fatalf("/publish-request by the owner = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if !slices.Equal(rt.workflows, []bool{false}) {
		t.Errorf("/publish-request without sharing history: workflows = %v, want [false]", rt.workflows)
	}
}

// A shared session never gets the Workflows tier, even when the owner who
// created it publishes: every read-write user may type into it, so its branch
// is not the owner's word alone. Unsharing it before publishing does not
// change what could have been written while it was shared (#26983).
func TestSessionPublishNeverPushesWorkflowsForASharedSession(t *testing.T) {
	for _, tc := range []struct {
		name    string
		unshare bool
	}{
		{"shared", false},
		{"unshared before publishing", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _, p := newPushTestEnv(t, publishOn())
			id := e.createShared(t, callerOwner, "spec")
			if tc.unshare {
				e.do(t, callerOwner, "PATCH", "/api/sessions/"+id, map[string]any{"shared": false})
			}
			if rec := e.publishReq(t, callerOwner, id, pushOnlyBody(), nil); rec.Code != http.StatusCreated {
				t.Fatalf("/publish by the owner = %d %s, want 201", rec.Code, rec.Body.String())
			}
			if !slices.Equal(p.workflows, []bool{false}) {
				t.Errorf("/publish on a %s session: workflows = %v, want [false]", tc.name, p.workflows)
			}

			e2, _, rt := newPublishRequestEnv(t, publishOn())
			id = e2.createShared(t, callerOwner, "spec")
			if tc.unshare {
				e2.do(t, callerOwner, "PATCH", "/api/sessions/"+id, map[string]any{"shared": false})
			}
			if rec := e2.publishRequestReq(t, callerOwner, id, `{"name":"plan"}`); rec.Code != http.StatusCreated {
				t.Fatalf("/publish-request by the owner = %d %s, want 201", rec.Code, rec.Body.String())
			}
			if !slices.Equal(rt.workflows, []bool{false}) {
				t.Errorf("/publish-request on a %s session: workflows = %v, want [false]", tc.name, rt.workflows)
			}
		})
	}
}

// The ledger used to record owner status once, at create, and never to
// downgrade it: an owner whose role was later changed to read-write keeps
// the write role of a creator, so they can still use their private session,
// and another owner's publish of it would have got the Workflows tier. Every
// use by someone who is not a verified owner now takes the session off that
// tier first, the same way a share does (#26983).
func TestSessionPublishWorkflowsTierEndsWhenADemotedOwnerUsesTheSession(t *testing.T) {
	demoted := sessionCaller{user: callerOwner.user, role: config.RoleReadWrite}
	for name, use := range map[string]func(t *testing.T, e *sessionTestEnv, id string){
		"input": func(t *testing.T, e *sessionTestEnv, id string) {
			if rec := e.do(t, demoted, "POST", "/api/sessions/"+id+"/input", map[string]any{"text": "hi", "submit": true}); rec.Code != http.StatusAccepted {
				t.Fatalf("input by the demoted creator = %d %s, want 202", rec.Code, rec.Body.String())
			}
		},
		"resume": func(t *testing.T, e *sessionTestEnv, id string) {
			e.rt.resume[id] = crux.UserSessionResume{SessionID: "abc", Command: "claude --resume abc"}
			e.do(t, callerOwner, "DELETE", "/api/sessions/"+id, nil)
			if rec := e.do(t, demoted, "POST", "/api/sessions/"+id+"/resume", nil); rec.Code != http.StatusAccepted {
				t.Fatalf("resume by the demoted creator = %d %s, want 202", rec.Code, rec.Body.String())
			}
			e.waitSettled(t, id)
			e.waitStartWorkerDone(t, id)
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, _, p := newPushTestEnv(t, publishOn())
			id := e.create(t, callerOwner, "spec")
			use(t, e, id)
			if ownerPublishWorkflows(t, e, p, id) {
				t.Error("a session a demoted owner used got the Workflows tier")
			}
		})
	}
}

// midPushRuntime calls its during func in the middle of a publish: the handler
// has already called PushSessionBranch, but the push has not yet asked for its
// tier.
type midPushRuntime struct {
	*publishRequestRuntime
	during func()
}

func (m *midPushRuntime) PushSessionBranch(ctx context.Context, id, repo string, workflows func() bool, confirmed *crux.UserSessionWorkflowConfirmation) (string, string, error) {
	m.during()
	return m.publishRequestRuntime.PushSessionBranch(ctx, id, repo, workflows, confirmed)
}

// A session shared while its publish is under way may already hold another
// person's commit when the hive reads the branch, so the publish loses the
// Workflows tier (#26983).
func TestSessionPublishSharedDuringThePushLosesTheWorkflowsTier(t *testing.T) {
	for name, publish := range map[string]func(*sessionTestEnv, string) int{
		"/publish": func(e *sessionTestEnv, id string) int {
			return e.publishReq(t, callerOwner, id, pushOnlyBody(), nil).Code
		},
		"/publish-request": func(e *sessionTestEnv, id string) int {
			return e.publishRequestReq(t, callerOwner, id, `{"name":"plan"}`).Code
		},
	} {
		e, _, base := newPublishRequestEnv(t, publishOn())
		id := e.create(t, callerOwner, "spec")
		e.s.deps.Sessions = &midPushRuntime{publishRequestRuntime: base, during: func() {
			if rec := e.do(t, callerOwner, "PATCH", "/api/sessions/"+id, map[string]any{"shared": true}); rec.Code != http.StatusOK {
				t.Errorf("%s: PATCH = %d %s, want 200", name, rec.Code, rec.Body.String())
			}
		}}
		if code := publish(e, id); code != http.StatusCreated {
			t.Fatalf("%s = %d, want 201", name, code)
		}
		if !slices.Equal(base.workflows, []bool{false}) {
			t.Errorf("%s shared during the push: workflows = %v, want [false]", name, base.workflows)
		}
	}
}
