package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux"
)

// Session publish request (hivecommons/hive#21786): the dashboard files the
// request a session handed over, behind the same boundary as the publish route.

// publishRequestRuntime wraps the fake runtime with the optional reader. It
// decodes raw bytes strictly (unknown fields refused), as the real reader does.
type publishRequestRuntime struct {
	*fakeSessionRuntime
	files map[string][]byte
	err   error
	reads int
}

func (p *publishRequestRuntime) ReadPublishRequest(_, _, name string) (*crux.UserSessionPublishRequest, error) {
	p.reads++
	if p.err != nil {
		return nil, p.err
	}
	var req crux.UserSessionPublishRequest
	dec := json.NewDecoder(bytes.NewReader(p.files[name]))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return nil, err
	}
	return &req, nil
}

const goodPublishRequest = `{"rfc":{"title":"RFC: better widgets","body":"The spec."},"children":[{"title":"Part one","body":"Do one."}]}`

func newPublishRequestEnv(t *testing.T, publish *bool) (*sessionTestEnv, *fakePublishGH, *publishRequestRuntime) {
	t.Helper()
	e, gh := newPublishTestEnv(t, publish)
	rt := &publishRequestRuntime{fakeSessionRuntime: e.rt, files: map[string][]byte{"plan": []byte(goodPublishRequest)}}
	e.s.deps.Sessions = rt
	return e, gh, rt
}

func (e *sessionTestEnv) publishRequestReq(t *testing.T, c sessionCaller, id, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+id+"/publish-request", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hive-User", c.user)
	req.Header.Set("X-Hive-Role", c.role)
	if c.verified {
		req.Header.Set(ownerRoleVerifiedHeader, "true")
	}
	rec := httptest.NewRecorder()
	e.s.mux.ServeHTTP(rec, req)
	return rec
}

func TestSessionPublishRequestRefusedWhenDisabled(t *testing.T) {
	e, gh, rt := newPublishRequestEnv(t, nil)
	id := e.create(t, callerRW, "spec")
	rec := e.publishRequestReq(t, callerRW, id, `{"name":"plan"}`)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "dashboard.sessions.publish") {
		t.Fatalf("publish-request with the feature off = %d %s, want 403 naming the key", rec.Code, rec.Body.String())
	}
	if rt.reads != 0 || gh.writes() != 0 {
		t.Fatalf("a disabled publish-request read %d times and wrote %d", rt.reads, gh.writes())
	}
}

func TestSessionPublishRequestFilesTheHandedOverRequest(t *testing.T) {
	e, gh, _ := newPublishRequestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	rec := e.publishRequestReq(t, callerRW, id, `{"name":"plan"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("publish-request = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if len(gh.creates) != 2 {
		t.Fatalf("creates = %d, want the RFC and one child", len(gh.creates))
	}
	for i, c := range gh.creates {
		if c.Repo != publishTestRepo || !strings.Contains(c.Body, "by @rita") {
			t.Errorf("create %d = repo %q body %q, want the session's repo and the requester from the request", i, c.Repo, c.Body)
		}
	}
	found := false
	for _, a := range e.auditActions() {
		if a.Action == auditSessionPublish && a.User == "rita" && strings.Contains(a.Detail, "outcome="+sessionPublishOutcomePublished) {
			found = true
		}
	}
	if !found {
		t.Errorf("no session_publish audit entry: %+v", e.auditActions())
	}
}

func TestSessionPublishRequestFileCannotCarryRepoOrRequester(t *testing.T) {
	e, gh, rt := newPublishRequestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	rt.files["evil"] = []byte(`{"repo":"acme/other","requester":"mallory","rfc":{"title":"T","body":"B"},"children":[]}`)
	rec := e.publishRequestReq(t, callerRW, id, `{"name":"evil"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("publish-request with a repo field = %d %s, want 400", rec.Code, rec.Body.String())
	}
	if rec := e.publishRequestReq(t, callerRW, id, `{"name":"plan","repo":"acme/other"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("publish-request body naming a repo = %d %s, want 400", rec.Code, rec.Body.String())
	}
	if gh.writes() != 0 {
		t.Fatalf("wrote to GitHub: %+v", gh.creates)
	}
}

func TestSessionPublishRequestOnlyTheCreator(t *testing.T) {
	e, gh, rt := newPublishRequestEnv(t, publishOn())
	shared := e.createShared(t, callerRW, "jam")
	private := e.create(t, callerRW, "mine")
	cases := []struct {
		name   string
		caller sessionCaller
		id     string
		want   int
	}{
		{"hive owner on someone else's session", callerOwner, private, http.StatusForbidden},
		{"another writer on a shared session", callerRW2, shared, http.StatusForbidden},
		{"another writer on a private session", callerRW2, private, http.StatusNotFound},
		{"read role", callerRead, shared, http.StatusForbidden},
		{"unknown session", callerRW, "nope", http.StatusNotFound},
	}
	for _, tc := range cases {
		if rec := e.publishRequestReq(t, tc.caller, tc.id, `{"name":"plan"}`); rec.Code != tc.want {
			t.Errorf("%s: publish-request = %d %s, want %d", tc.name, rec.Code, rec.Body.String(), tc.want)
		}
	}
	if rt.reads != 0 || gh.writes() != 0 {
		t.Fatalf("a refused caller caused %d reads and %d writes", rt.reads, gh.writes())
	}
}

func TestSessionPublishRequestRefusesASymlinkedOutboundPath(t *testing.T) {
	e, gh, rt := newPublishRequestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	rt.err = crux.ErrUserSessionOutboundSymlink
	rec := e.publishRequestReq(t, callerRW, id, `{"name":"plan"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("publish-request over a symlink = %d %s, want 409", rec.Code, rec.Body.String())
	}
	if gh.writes() != 0 {
		t.Fatalf("wrote to GitHub: %+v", gh.creates)
	}
}
