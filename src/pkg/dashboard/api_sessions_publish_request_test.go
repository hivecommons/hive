package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/hivecommons/hive/crux"
)

// Session publish request (hivecommons/hive#21786): the dashboard files the
// request a session handed over, behind the same boundary as the publish route.
// Like /publish with "push": true (#21787) it pushes the session's own branch
// first, so the fake runtime also implements sessionBranchPusher.

// publishRequestRuntime wraps the fake runtime with the optional reader. It
// decodes raw bytes strictly (unknown fields refused), as the real reader does.
type publishRequestRuntime struct {
	*fakeSessionRuntime
	mu      sync.Mutex
	files   map[string][]byte
	err     error
	listErr error
	pushErr error
	reads   int
	lists   int
	pushes  [][2]string
}

func (p *publishRequestRuntime) ListPublishRequests(_, _ string) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lists++
	if p.listErr != nil {
		return nil, p.listErr
	}
	names := []string{}
	for name := range p.files {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

func (p *publishRequestRuntime) PushSessionBranch(_ context.Context, id, repo string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pushes = append(p.pushes, [2]string{id, repo})
	if p.pushErr != nil {
		return "", p.pushErr
	}
	return publishTestCommit, nil
}

func (p *publishRequestRuntime) pushCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.pushes)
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

func (e *sessionTestEnv) publishRequestsReq(t *testing.T, c sessionCaller, id string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/sessions/"+id+"/publish-requests", nil)
	req.Header.Set("X-Hive-User", c.user)
	req.Header.Set("X-Hive-Role", c.role)
	if c.verified {
		req.Header.Set(ownerRoleVerifiedHeader, "true")
	}
	rec := httptest.NewRecorder()
	e.s.mux.ServeHTTP(rec, req)
	return rec
}

// The list route (#23442) names the requests the session handed over, behind
// the same boundary as the publish route, and files nothing.
func TestSessionPublishRequestsListsHandedOverNames(t *testing.T) {
	e, gh, rt := newPublishRequestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	rt.files["alpha"] = []byte(goodPublishRequest)
	rec := e.publishRequestsReq(t, callerRW, id)
	if rec.Code != http.StatusOK {
		t.Fatalf("publish-requests = %d %s, want 200", rec.Code, rec.Body.String())
	}
	out := decodeSessionJSON(t, rec)
	reqs, _ := out["requests"].([]any)
	if len(reqs) != 2 || reqs[0] != "alpha" || reqs[1] != "plan" {
		t.Errorf("requests = %v, want [alpha plan]", reqs)
	}
	if rt.lists != 1 || rt.reads != 0 || rt.pushCount() != 0 || gh.writes() != 0 {
		t.Errorf("listing read %d, pushed %d and wrote %d times, want one list and no publish", rt.reads, rt.pushCount(), gh.writes())
	}
}

func TestSessionPublishRequestsEmptyIsAnEmptyList(t *testing.T) {
	e, _, rt := newPublishRequestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	rt.files = map[string][]byte{}
	rec := e.publishRequestsReq(t, callerRW, id)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"requests":[]`) {
		t.Fatalf("empty publish-requests = %d %s, want 200 with an empty list", rec.Code, rec.Body.String())
	}
}

func TestSessionPublishRequestsRefusedLikePublish(t *testing.T) {
	e, _, rt := newPublishRequestEnv(t, publishOn())
	shared := e.createShared(t, callerRW, "jam")
	private := e.create(t, callerRW, "mine")
	for _, tc := range []struct {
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
	} {
		if rec := e.publishRequestsReq(t, tc.caller, tc.id); rec.Code != tc.want {
			t.Errorf("%s: publish-requests = %d %s, want %d", tc.name, rec.Code, rec.Body.String(), tc.want)
		}
	}
	if rt.lists != 0 {
		t.Errorf("a refused listing listed %d times, want none", rt.lists)
	}
	rt.listErr = crux.ErrUserSessionOutboundSymlink
	if rec := e.publishRequestsReq(t, callerRW, private); rec.Code != http.StatusConflict {
		t.Errorf("symlinked outbound list = %d %s, want 409", rec.Code, rec.Body.String())
	}
}

func TestSessionPublishRequestsRefusedWhenDisabled(t *testing.T) {
	e, _, rt := newPublishRequestEnv(t, nil)
	id := e.create(t, callerRW, "spec")
	rec := e.publishRequestsReq(t, callerRW, id)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "dashboard.sessions.publish") {
		t.Fatalf("publish-requests with the feature off = %d %s, want 403 naming the key", rec.Code, rec.Body.String())
	}
	if rt.lists != 0 {
		t.Errorf("a disabled publish-requests listed %d times, want none", rt.lists)
	}
}

func TestSessionPublishRequestsNeedsALister(t *testing.T) {
	e, _ := newPublishTestEnv(t, publishOn())
	e.s.deps.Sessions = &publishRequestReaderNoPusher{fakeSessionRuntime: e.rt}
	id := e.create(t, callerRW, "spec")
	if rec := e.publishRequestsReq(t, callerRW, id); rec.Code != http.StatusNotImplemented {
		t.Fatalf("publish-requests without a lister = %d %s, want 501", rec.Code, rec.Body.String())
	}
}

func TestSessionPublishRequestRefusedWhenDisabled(t *testing.T) {
	e, gh, rt := newPublishRequestEnv(t, nil)
	id := e.create(t, callerRW, "spec")
	rec := e.publishRequestReq(t, callerRW, id, `{"name":"plan"}`)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "dashboard.sessions.publish") {
		t.Fatalf("publish-request with the feature off = %d %s, want 403 naming the key", rec.Code, rec.Body.String())
	}
	if rt.reads != 0 || rt.pushCount() != 0 || gh.writes() != 0 {
		t.Fatalf("a disabled publish-request read %d times, pushed %d times and wrote %d", rt.reads, rt.pushCount(), gh.writes())
	}
}

func TestSessionPublishRequestFilesTheHandedOverRequest(t *testing.T) {
	e, gh, rt := newPublishRequestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	rec := e.publishRequestReq(t, callerRW, id, `{"name":"plan"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("publish-request = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if rt.pushCount() != 1 || rt.pushes[0] != [2]string{id, publishTestRepo} {
		t.Fatalf("pushes = %v, want the session's own id and repository", rt.pushes)
	}
	if len(gh.creates) != 2 {
		t.Fatalf("creates = %d, want the RFC and one child", len(gh.creates))
	}
	out, _ := decodeSessionJSON(t, rec)["publish"].(map[string]any)
	push, _ := out["push"].(map[string]any)
	if push["branch"] != "hive-session/"+id || push["commit"] != publishTestCommit {
		t.Errorf("publish.push = %v", push)
	}
	for i, c := range gh.creates {
		if c.Repo != publishTestRepo || !strings.Contains(c.Body, "by @rita") {
			t.Errorf("create %d = repo %q body %q, want the session's repo and the requester from the request", i, c.Repo, c.Body)
		}
	}
	found := false
	for _, a := range e.auditActions() {
		if a.Action == auditSessionPublish && a.User == "rita" && strings.Contains(a.Detail, "outcome="+sessionPublishOutcomePublished) &&
			strings.Contains(a.Detail, "branch=hive-session/"+id) && strings.Contains(a.Detail, "commit="+publishTestCommit) {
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
	rt.files["branch"] = []byte(`{"branch":"main","rfc":{"title":"T","body":"B"},"children":[]}`)
	if rec := e.publishRequestReq(t, callerRW, id, `{"name":"branch"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("publish-request file naming a branch = %d %s, want 400", rec.Code, rec.Body.String())
	}
	if rec := e.publishRequestReq(t, callerRW, id, `{"name":"plan","repo":"acme/other"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("publish-request body naming a repo = %d %s, want 400", rec.Code, rec.Body.String())
	}
	if rt.pushCount() != 0 || gh.writes() != 0 {
		t.Fatalf("pushed %v or wrote to GitHub: %+v", rt.pushes, gh.creates)
	}
}

// TestSessionPublishRequestFailedPushFilesNothing: the push runs before any
// issue is filed, so a rejected push leaves GitHub untouched (#21787).
func TestSessionPublishRequestFailedPushFilesNothing(t *testing.T) {
	e, gh, rt := newPublishRequestEnv(t, publishOn())
	rt.pushErr = errors.New("git push: rejected")
	id := e.create(t, callerRW, "spec")
	rec := e.publishRequestReq(t, callerRW, id, `{"name":"plan"}`)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("publish-request with a failed push = %d %s, want 502", rec.Code, rec.Body.String())
	}
	if rt.pushCount() != 1 || gh.writes() != 0 {
		t.Fatalf("pushes = %v, writes = %d, want one push and no issue filed", rt.pushes, gh.writes())
	}
	out, _ := decodeSessionJSON(t, rec)["publish"].(map[string]any)
	if out["push"] != nil || out["rfc"] != nil {
		t.Errorf("publish = %v, want neither a push nor an RFC", out)
	}
}

// publishRequestReaderNoPusher is the fake runtime with the request reader
// only, so the route's push capability check can be exercised.
type publishRequestReaderNoPusher struct {
	*fakeSessionRuntime
}

func (p *publishRequestReaderNoPusher) ReadPublishRequest(_, _, _ string) (*crux.UserSessionPublishRequest, error) {
	return &crux.UserSessionPublishRequest{RFC: crux.UserSessionPublishIssue{Title: "RFC", Body: "B"}}, nil
}

// TestSessionPublishRequestNeedsAPusher: a runtime that cannot push answers
// 503 before anything is filed.
func TestSessionPublishRequestNeedsAPusher(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	e.s.deps.Sessions = &publishRequestReaderNoPusher{fakeSessionRuntime: e.rt}
	id := e.create(t, callerRW, "spec")
	rec := e.publishRequestReq(t, callerRW, id, `{"name":"plan"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("publish-request without a pusher = %d %s, want 503", rec.Code, rec.Body.String())
	}
	if gh.writes() != 0 {
		t.Fatalf("wrote to GitHub: %+v", gh.creates)
	}
}

func TestSessionPublishRequestBlockedBy(t *testing.T) {
	e, gh, rt := newPublishRequestEnv(t, publishOn())
	rt.files["deps"] = []byte(`{"rfc":{"title":"RFC: ordered","body":"The spec."},"children":[{"title":"First","body":"Do 1."},{"title":"Second","body":"Do 2.","blocked_by":[0]}]}`)
	id := e.create(t, callerRW, "spec")
	rec := e.publishRequestReq(t, callerRW, id, `{"name":"deps"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("publish-request with blocked_by = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if len(gh.blockedBy) != 1 || gh.blockedBy[0] != [2]int64{103, 9102} {
		t.Fatalf("blockedBy = %v, want [{103 9102}]", gh.blockedBy)
	}
	out, _ := decodeSessionJSON(t, rec)["publish"].(map[string]any)
	kids, _ := out["children"].([]any)
	k1, _ := kids[1].(map[string]any)
	if linked, _ := k1["blocked_by_linked"].([]any); len(linked) != 1 || linked[0] != float64(102) {
		t.Errorf("child 1 blocked_by_linked = %v, want [102]", k1["blocked_by_linked"])
	}
}

func TestSessionPublishRequestRejectsInvalidBlockedBy(t *testing.T) {
	e, gh, rt := newPublishRequestEnv(t, publishOn())
	rt.files["cycle"] = []byte(`{"rfc":{"title":"RFC: bad","body":"B"},"children":[{"title":"A","body":"a","blocked_by":[1]},{"title":"B","body":"b","blocked_by":[0]}]}`)
	id := e.create(t, callerRW, "spec")
	rec := e.publishRequestReq(t, callerRW, id, `{"name":"cycle"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("publish-request with cycle = %d %s, want 400", rec.Code, rec.Body.String())
	}
	if rt.pushCount() != 0 || gh.writes() != 0 {
		t.Fatalf("invalid blocked_by pushed %d or wrote %d times", rt.pushCount(), gh.writes())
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
