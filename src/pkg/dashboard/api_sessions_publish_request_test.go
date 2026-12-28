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
	"time"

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
	mu            sync.Mutex
	files         map[string][]byte
	err           error
	listErr       error
	pushErr       error
	reads         int
	lists         int
	pushes        [][2]string
	workflows     []bool
	workflowFiles []string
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

func (p *publishRequestRuntime) PushSessionBranch(_ context.Context, id, repo string, workflows func() bool, confirmed *crux.UserSessionWorkflowConfirmation) (string, string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	used := workflows()
	if used {
		changes := &crux.UserSessionWorkflowConfirmation{Commit: publishTestCommit, Files: p.workflowFiles}
		if err := changes.RequireConfirmation(confirmed); err != nil {
			return "", "", err
		}
	}
	p.pushes = append(p.pushes, [2]string{id, repo})
	p.workflows = append(p.workflows, used)
	if p.pushErr != nil {
		return "", "", p.pushErr
	}
	tier := crux.UserSessionPushTierContributor
	if used {
		tier = crux.UserSessionPushTierWorkflows
	}
	return publishTestCommit, tier, nil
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

func (e *sessionTestEnv) publishGuidanceReq(t *testing.T, c sessionCaller, id string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+id+"/publish-guidance", bytes.NewReader([]byte(`{}`)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hive-User", c.user)
	req.Header.Set("X-Hive-Role", c.role)
	if c.verified {
		req.Header.Set(ownerRoleVerifiedHeader, "true")
	}
	for k, v := range headers {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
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
	// Each file is read once for its title (#23881); nothing is published.
	if rt.lists != 1 || rt.reads != 2 || rt.pushCount() != 0 || gh.writes() != 0 {
		t.Errorf("listing read %d, pushed %d and wrote %d times, want one list, two title reads and no publish", rt.reads, rt.pushCount(), gh.writes())
	}
	previews, _ := out["previews"].(map[string]any)
	alpha, _ := previews["alpha"].(map[string]any)
	if alpha["children"] != float64(1) || alpha["tasks"] != float64(0) {
		t.Errorf("alpha preview = %v, want one child and no plan tasks", alpha)
	}
	titles, _ := out["titles"].(map[string]any)
	if titles["alpha"] != "RFC: better widgets" || titles["plan"] != "RFC: better widgets" {
		t.Errorf("titles = %v, want each file's rfc.title", titles)
	}
}

func TestSessionPublishRequestRefusesChangedImmediateCount(t *testing.T) {
	e, gh, rt := newPublishRequestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	// The file now has a child, but the dialog only showed the parent.
	rec := e.publishRequestReq(t, callerRW, id, `{"name":"plan","kind":"rfc","immediate_issues":1}`)
	if rec.Code != http.StatusConflict || rt.pushCount() != 0 || gh.writes() != 0 {
		t.Fatalf("changed preview = %d %s, pushes=%d, writes=%d; want 409 with no publish", rec.Code, rec.Body.String(), rt.pushCount(), gh.writes())
	}
}

// A file with no title, or one that cannot be read, is left out of titles so
// the dashboard falls back to the bare name (#23881).
func TestSessionPublishRequestsTitleFallsBackToName(t *testing.T) {
	e, _, rt := newPublishRequestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	rt.files["untitled"] = []byte(`{"rfc":{"title":"  ","body":"The spec."}}`)
	rt.files["broken"] = []byte(`{not json`)
	rec := e.publishRequestsReq(t, callerRW, id)
	if rec.Code != http.StatusOK {
		t.Fatalf("publish-requests = %d %s, want 200", rec.Code, rec.Body.String())
	}
	out := decodeSessionJSON(t, rec)
	if reqs, _ := out["requests"].([]any); len(reqs) != 3 {
		t.Errorf("requests = %v, want all three names", reqs)
	}
	titles, _ := out["titles"].(map[string]any)
	if len(titles) != 1 || titles["plan"] != "RFC: better widgets" {
		t.Errorf("titles = %v, want only the readable, titled file", titles)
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

// cleanupSessionQueues drains any queued items and waits for every queue
// worker on e to exit when the test finishes.
func cleanupSessionQueues(t *testing.T, e *sessionTestEnv) {
	t.Helper()
	t.Cleanup(func() {
		e.rt.setCapture(claudeIdlePane)
		e.s.sessionQueuesMu.Lock()
		for _, q := range e.s.sessionQueues {
			q.items = nil
		}
		e.s.sessionQueuesMu.Unlock()
		waitSessionsFor(t, "queue workers to stop", func() bool {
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

// Sessions created while publishing was off received sessionGuidancePublishOff
// at creation. Once publishing is enabled, POST /publish-guidance queues
// sessionGuidancePublishOn through the same queued-Send path so it is
// delivered when idle and audited as session_input (#23544).
func TestSessionPublishGuidanceQueuesAndAudits(t *testing.T) {
	e, _ := newPublishTestEnv(t, nil)
	withGuidanceWorkspace(t, e)
	e.s.deps.Config.Dashboard.Sessions.WorkspaceRepo = publishTestRepo
	id := e.create(t, callerRW, "old-session")
	waitSessionsFor(t, "creation guidance", func() bool {
		return len(e.rt.typedTexts()) == 1 && e.s.sessionQueueSnapshot(id, callerRW.user).Length == 0
	})
	if got := e.rt.typedTexts()[0]; !strings.Contains(got, "gh auth login") {
		t.Fatalf("initial guidance = %q, want publish-off guidance", got)
	}

	e.s.deps.Config.Dashboard.Sessions.Publish = publishOn()
	rec := e.publishGuidanceReq(t, callerRW, id, nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("publish-guidance = %d %s, want 202", rec.Code, rec.Body.String())
	}
	out := decodeSessionJSON(t, rec)
	queued, _ := out["queued"].(map[string]any)
	if queued["id"] == "" || queued["position"] != float64(1) {
		t.Errorf("queued = %v, want id and position 1", queued)
	}
	waitSessionsFor(t, "publish guidance delivery", func() bool { return len(e.rt.typedTexts()) == 2 })
	if got, want := e.rt.typedTexts()[1], strings.TrimSpace(sessionGuidancePublishOn); got != want {
		t.Errorf("delivered = %q, want %q", got, want)
	}
	waitSessionsFor(t, "session_input audit for publish guidance", func() bool {
		count := 0
		for _, a := range e.auditActions() {
			if a.Action == auditSessionInput && a.User == callerRW.user {
				count++
			}
		}
		return count >= 2
	})
}

// waitSessionQueueDrained waits until id's queue is empty and its worker stopped.
func waitSessionQueueDrained(t *testing.T, e *sessionTestEnv, id string) {
	t.Helper()
	waitSessionsFor(t, "queue "+id+" to drain", func() bool {
		e.s.sessionQueuesMu.Lock()
		defer e.s.sessionQueuesMu.Unlock()
		q := e.s.sessionQueueFor(id, false)
		return q != nil && !q.running && len(q.items) == 0
	})
}

func TestSessionPublishGuidanceIsCancellableBeforeDelivery(t *testing.T) {
	e, _ := newPublishTestEnv(t, publishOn())
	e.s.sessionQueueTiming = sessionQueuePacing{poll: 5 * time.Millisecond, postDeliver: 5 * time.Millisecond, deliverAfter: time.Hour}
	e.rt.setCapture(claudeIdlePane)
	cleanupSessionQueues(t, e)

	id := e.create(t, callerRW, "busy-session")
	waitSessionQueueDrained(t, e, id)
	if got := e.rt.typedTexts(); len(got) != 1 {
		t.Fatalf("creation guidance typed = %q, want 1 item", got)
	}

	// Hold a head item on a busy pane so the queued publish-guidance sits
	// behind it (not yet Delivering) and can be cancelled before delivery.
	e.rt.setCapture(claudeBusyPane)
	headRec := e.do(t, callerRW, http.MethodPost, "/api/sessions/"+id+"/input", map[string]any{"text": "head"})
	if headRec.Code != http.StatusAccepted {
		t.Fatalf("queue head = %d %s, want 202", headRec.Code, headRec.Body.String())
	}
	waitSessionsFor(t, "head item to start delivering", func() bool {
		snap := e.s.sessionQueueSnapshot(id, callerRW.user)
		return snap.Length == 1 && snap.Items[0].Delivering
	})

	rec := e.publishGuidanceReq(t, callerRW, id, nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("publish-guidance = %d %s, want 202", rec.Code, rec.Body.String())
	}
	queued, _ := decodeSessionJSON(t, rec)["queued"].(map[string]any)
	qid, _ := queued["id"].(string)
	if qid == "" || queued["position"] != float64(2) {
		t.Fatalf("queued = %v, want id and position 2 in %s", queued, rec.Body.String())
	}
	del := e.do(t, callerRW, http.MethodDelete, "/api/sessions/"+id+"/input/"+qid, nil)
	if del.Code != http.StatusOK {
		t.Fatalf("cancel queued guidance = %d %s, want 200", del.Code, del.Body.String())
	}
	snap := e.s.sessionQueueSnapshot(id, callerRW.user)
	if snap.Length != 1 {
		t.Errorf("queue after cancel = %+v, want only the head item", snap)
	} else if snap.Items[0].ID == qid {
		t.Errorf("cancelled guidance %s still in queue: %+v", qid, snap)
	}

	e.rt.setCapture(claudeIdlePane)
	waitSessionQueueDrained(t, e, id)
	if got := e.rt.typedTexts(); len(got) != 2 || got[1] != "head" {
		t.Errorf("typed = %q, want [creation-guidance, \"head\"] after cancel", got)
	}
}

func TestSessionPublishGuidanceBoundaryAndStateRefusals(t *testing.T) {
	e, _ := newPublishTestEnv(t, nil)
	e.s.sessionQueueTiming = sessionQueuePacing{poll: 5 * time.Millisecond, postDeliver: 5 * time.Millisecond, deliverAfter: time.Hour}
	e.rt.setCapture(claudeIdlePane)
	cleanupSessionQueues(t, e)
	shared := e.createShared(t, callerRW, "jam")
	private := e.create(t, callerRW, "mine")

	rec := e.publishGuidanceReq(t, callerRW, private, nil)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "dashboard.sessions.publish") {
		t.Fatalf("publish-guidance when disabled = %d %s, want 403 naming the key", rec.Code, rec.Body.String())
	}

	e.s.deps.Config.Dashboard.Sessions.Publish = publishOn()
	for _, tc := range []struct {
		name    string
		caller  sessionCaller
		id      string
		headers map[string]string
		want    int
	}{
		{"cross-site request", callerRW, private, map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"wrong content-type", callerRW, private, map[string]string{"Content-Type": "text/plain"}, http.StatusUnsupportedMediaType},
		{"unsigned user", sessionCaller{"local", callerRW.role, false}, private, nil, http.StatusUnauthorized},
		{"hive owner on someone else's session", callerOwner, private, nil, http.StatusForbidden},
		{"another writer on a shared session", callerRW2, shared, nil, http.StatusForbidden},
		{"another writer on a private session", callerRW2, private, nil, http.StatusNotFound},
		{"read role on a shared session", callerRead, shared, nil, http.StatusForbidden},
		{"unknown session", callerRW, "nope", nil, http.StatusNotFound},
	} {
		if got := e.publishGuidanceReq(t, tc.caller, tc.id, tc.headers); got.Code != tc.want {
			t.Errorf("%s: publish-guidance = %d %s, want %d", tc.name, got.Code, got.Body.String(), tc.want)
		}
	}

	// Ended session is refused with 409.
	if end := e.do(t, callerRW, http.MethodDelete, "/api/sessions/"+private, nil); end.Code != http.StatusOK {
		t.Fatalf("close = %d %s", end.Code, end.Body.String())
	}
	if got := e.publishGuidanceReq(t, callerRW, private, nil); got.Code != http.StatusConflict {
		t.Errorf("ended session = %d %s, want 409", got.Code, got.Body.String())
	}

	// Session without workspace repo is refused with 409.
	e.s.deps.Config.Dashboard.Sessions.WorkspaceRepo = ""
	noRepo := e.create(t, callerRW, "empty")
	if got := e.publishGuidanceReq(t, callerRW, noRepo, nil); got.Code != http.StatusConflict {
		t.Errorf("no workspace repo = %d %s, want 409", got.Code, got.Body.String())
	}

	// Queue full is refused with 429. Hold the creation-guidance head on a
	// busy pane so the queue stays at full capacity until the check runs.
	e.s.deps.Config.Dashboard.Sessions.WorkspaceRepo = publishTestRepo
	e.rt.setCapture(claudeBusyPane)
	full := e.create(t, callerRW, "full")
	waitSessionsFor(t, "creation guidance head to start delivering", func() bool {
		snap := e.s.sessionQueueSnapshot(full, callerRW.user)
		return snap.Length == 1 && snap.Items[0].Delivering
	})
	for i := 1; i < sessionQueueMaxItems; i++ {
		if _, _, ok := e.s.enqueueSessionInput(full, sessionQueueItem{User: callerRW.user, Text: "x"}); !ok {
			t.Fatalf("pre-fill queue failed at %d", i)
		}
	}
	if got := e.publishGuidanceReq(t, callerRW, full, nil); got.Code != http.StatusTooManyRequests {
		t.Errorf("full queue = %d %s, want 429", got.Code, got.Body.String())
	}
}

func TestSessionPublishRequestWithStructuredPlanFilesOnlyRFC(t *testing.T) {
	e, gh, rt := newPublishRequestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	rt.files["structured"] = []byte(`{"rfc":{"title":"RFC: plan handoff","body":"Spec.\n<!-- spek:publish name=handoff artifact_id=spk_req1 target=github -->"},"plan":[{"id":"t1","title":"One","body":"First","acceptance":["ok"]},{"id":"t2","title":"Two","body":"Second","depends_on":["t1"]}]}`)
	rec := e.publishRequestReq(t, callerRW, id, `{"name":"structured"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("publish-request with plan = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if len(gh.creates) != 1 || len(gh.links) != 0 {
		t.Fatalf("creates=%d links=%d, want 1 RFC and 0 children", len(gh.creates), len(gh.links))
	}
	if rt.pushCount() != 1 {
		t.Fatalf("pushes = %d, want 1", rt.pushCount())
	}
}

// A handed-over file's kind is used, and the Publish dialog's kind overrides
// it (hivecommons/hive#23580).
func TestSessionPublishRequestKindFromFileAndDialog(t *testing.T) {
	e, gh, rt := newPublishRequestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	rt.files["feature"] = []byte(`{"kind":"feature","rfc":{"title":"Add a widget","body":"The spec."}}`)

	rec := e.publishRequestReq(t, callerRW, id, `{"name":"feature"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("feature-handover publish = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if len(gh.creates) != 1 || gh.creates[0].Title != "[spektacular] Add a widget" || !publishTestHasString(gh.creates[0].Labels, "kind/feature") {
		t.Fatalf("file kind=feature did not file a feature issue: %+v", gh.creates)
	}

	gh.creates = nil
	rec = e.publishRequestReq(t, callerRW, id, `{"name":"feature","kind":"rfc"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("override publish = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if len(gh.creates) != 1 || publishTestHasString(gh.creates[0].Labels, "kind/feature") {
		t.Fatalf("dialog kind=rfc did not override the file: %+v", gh.creates)
	}
}
