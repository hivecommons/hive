package dashboard

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
)

// Publish attempt receipts (hivecommons/hive#23691): a dashboard whose
// publish-request response was lost reads that attempt's outcome instead of
// reporting a failure or publishing again.

const testPublishAttempt = "abababababababababababababababab"

// gatedPushRuntime holds the branch push until release is closed, so a test
// can drop the client while the publish is still running.
type gatedPushRuntime struct {
	*publishRequestRuntime
	started chan struct{}
	release chan struct{}
}

func (g *gatedPushRuntime) PushSessionBranch(ctx context.Context, id, repo string, workflows func() bool, confirmed *crux.UserSessionWorkflowConfirmation) (string, string, error) {
	close(g.started)
	<-g.release
	return g.publishRequestRuntime.PushSessionBranch(ctx, id, repo, workflows, confirmed)
}

func (e *sessionTestEnv) publishAttemptReq(t *testing.T, c sessionCaller, id, attempt string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/sessions/"+id+"/publish-attempts/"+attempt, nil)
	req.Header.Set("X-Hive-User", c.user)
	req.Header.Set("X-Hive-Role", c.role)
	if c.verified {
		req.Header.Set(ownerRoleVerifiedHeader, "true")
	}
	rec := httptest.NewRecorder()
	e.s.mux.ServeHTTP(rec, req)
	return rec
}

func publishAttemptState(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("publish-attempts = %d %s, want 200", rec.Code, rec.Body.String())
	}
	a, _ := decodeSessionJSON(t, rec)["attempt"].(map[string]any)
	return a
}

// The client goes away while a multi-child publish is still pushing; the
// publish finishes, and the attempt then reads as published with the parent
// issue it filed. Reusing the attempt id files nothing more.
func TestSessionPublishAttemptSurvivesALostResponse(t *testing.T) {
	e, gh, base := newPublishRequestEnv(t, publishOn())
	base.files["plan"] = []byte(`{"rfc":{"title":"RFC: widgets","body":"The spec."},"children":[{"title":"Part one","body":"Do one."},{"title":"Part two","body":"Do two."}]}`)
	rt := &gatedPushRuntime{publishRequestRuntime: base, started: make(chan struct{}), release: make(chan struct{})}
	e.s.deps.Sessions = rt
	id := e.create(t, callerRW, "spec")

	if a := publishAttemptState(t, e.publishAttemptReq(t, callerRW, id, testPublishAttempt)); a["state"] != sessionPublishAttemptUnknown {
		t.Fatalf("attempt before the POST = %v, want unknown", a)
	}

	ctx, disconnect := context.WithCancel(context.Background())
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+id+"/publish-request", bytes.NewReader([]byte(`{"name":"plan","attempt":"`+testPublishAttempt+`"}`))).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Hive-User", callerRW.user)
		req.Header.Set("X-Hive-Role", callerRW.role)
		rec := httptest.NewRecorder()
		e.s.mux.ServeHTTP(rec, req)
		done <- rec
	}()
	select {
	case <-rt.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the publish never reached the push")
	}
	disconnect()
	if a := publishAttemptState(t, e.publishAttemptReq(t, callerRW, id, testPublishAttempt)); a["state"] != sessionPublishAttemptRunning {
		t.Fatalf("attempt mid-publish = %v, want running", a)
	}
	close(rt.release)
	<-done

	a := publishAttemptState(t, e.publishAttemptReq(t, callerRW, id, testPublishAttempt))
	if a["state"] != sessionPublishOutcomePublished {
		t.Fatalf("attempt after the publish = %v, want published", a)
	}
	pub, _ := a["publish"].(map[string]any)
	rfc, _ := pub["rfc"].(map[string]any)
	children, _ := pub["children"].([]any)
	if rfc["number"] == nil || !strings.Contains(rfc["url"].(string), "/issues/") || len(children) != 2 {
		t.Fatalf("attempt publish = %v, want the RFC and both children", pub)
	}
	writes := gh.writes()

	rec := e.publishRequestReq(t, callerRW, id, `{"name":"plan","attempt":"`+testPublishAttempt+`"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("reused attempt = %d %s, want 409", rec.Code, rec.Body.String())
	}
	if gh.writes() != writes || base.pushCount() != 1 {
		t.Errorf("a reused attempt wrote %d more and pushed %d times, want nothing more and one push", gh.writes()-writes, base.pushCount())
	}
}

// A child create fails after the RFC exists: the attempt reads as partial with
// what was filed and why it stopped, never as published.
func TestSessionPublishAttemptRecordsAPartialPublish(t *testing.T) {
	e, gh, _ := newPublishRequestEnv(t, publishOn())
	gh.failOn = "[spektacular] Part one"
	id := e.create(t, callerRW, "spec")
	if rec := e.publishRequestReq(t, callerRW, id, `{"name":"plan","attempt":"`+testPublishAttempt+`"}`); rec.Code != http.StatusBadGateway {
		t.Fatalf("publish = %d %s, want 502", rec.Code, rec.Body.String())
	}
	a := publishAttemptState(t, e.publishAttemptReq(t, callerRW, id, testPublishAttempt))
	if a["state"] != sessionPublishOutcomePartial || !strings.HasPrefix(a["error"].(string), "publishing failed:") {
		t.Fatalf("attempt = %v, want partial with the failure", a)
	}
	if pub, _ := a["publish"].(map[string]any); pub["rfc"] == nil {
		t.Errorf("partial attempt publish = %v, want the RFC it filed", pub)
	}
}

// A refusal before the publish starts records nothing: the attempt stays
// unknown, so the dashboard shows the refusal itself.
func TestSessionPublishAttemptRefusalLeavesItUnknown(t *testing.T) {
	e, gh, rt := newPublishRequestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	rt.files = map[string][]byte{}
	if rec := e.publishRequestReq(t, callerRW, id, `{"name":"plan","attempt":"`+testPublishAttempt+`"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("publish of a missing request = %d %s, want 400", rec.Code, rec.Body.String())
	}
	if a := publishAttemptState(t, e.publishAttemptReq(t, callerRW, id, testPublishAttempt)); a["state"] != sessionPublishAttemptUnknown {
		t.Errorf("refused attempt = %v, want unknown", a)
	}
	if rec := e.publishRequestReq(t, callerRW, id, `{"name":"plan","attempt":"bad id!"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("invalid attempt id = %d %s, want 400", rec.Code, rec.Body.String())
	}
	if rec := e.publishAttemptReq(t, callerRW, id, "short"); rec.Code != http.StatusBadRequest {
		t.Errorf("invalid attempt lookup = %d %s, want 400", rec.Code, rec.Body.String())
	}
	if gh.writes() != 0 || rt.pushCount() != 0 {
		t.Errorf("refusals wrote %d and pushed %d times, want nothing", gh.writes(), rt.pushCount())
	}
}

func TestSessionPublishAttemptRecordsWorkflowConfirmation(t *testing.T) {
	e, gh, rt := newPublishRequestEnv(t, publishOn())
	id := e.create(t, callerOwner, "spec")
	rt.workflowFiles = []string{".github/workflows/ci.yml"}
	rec := e.publishRequestReq(t, callerOwner, id, `{"name":"plan","attempt":"`+testPublishAttempt+`"}`)
	if rec.Code != http.StatusConflict || rt.pushCount() != 0 || gh.writes() != 0 {
		t.Fatalf("publish = %d %s", rec.Code, rec.Body.String())
	}
	attempt := publishAttemptState(t, e.publishAttemptReq(t, callerOwner, id, testPublishAttempt))
	changes, _ := attempt["workflow_confirmation"].(map[string]any)
	if attempt["state"] != sessionPublishOutcomeFailed || changes["commit"] != publishTestCommit ||
		fmt.Sprint(changes["files"]) != "[.github/workflows/ci.yml]" {
		t.Fatalf("attempt = %v", attempt)
	}
}

// Only the session's creator reads its attempts.
func TestSessionPublishAttemptBoundary(t *testing.T) {
	e, _, _ := newPublishRequestEnv(t, publishOn())
	shared := e.createShared(t, callerRW, "jam")
	if rec := e.publishRequestReq(t, callerRW, shared, `{"name":"plan","attempt":"`+testPublishAttempt+`"}`); rec.Code != http.StatusCreated {
		t.Fatalf("publish = %d %s, want 201", rec.Code, rec.Body.String())
	}
	for _, c := range []sessionCaller{callerRW2, callerRead, callerOwner} {
		if rec := e.publishAttemptReq(t, c, shared, testPublishAttempt); rec.Code != http.StatusForbidden {
			t.Errorf("%s reading the attempt = %d %s, want 403", c.user, rec.Code, rec.Body.String())
		}
	}
}

// Finished attempts expire after the TTL and are capped; a running one is
// never dropped.
func TestSessionPublishAttemptPruning(t *testing.T) {
	s := &Server{}
	if !s.startSessionPublishAttempt("run", testPublishAttempt) {
		t.Fatal("first start refused")
	}
	if !s.startSessionPublishAttempt("old", testPublishAttempt) {
		t.Fatal("second start refused")
	}
	s.finishSessionPublishAttempt("old", testPublishAttempt, sessionPublishResult{}, nil)
	s.sessionPublishAttempts[sessionPublishAttemptKey("old", testPublishAttempt)].finished = time.Now().Add(-2 * sessionPublishAttemptTTL)
	if got := s.sessionPublishAttemptOf("old", testPublishAttempt).State; got != sessionPublishAttemptUnknown {
		t.Errorf("expired attempt = %q, want unknown", got)
	}
	for i := range sessionPublishAttemptMaxFinished + 5 {
		sid := fmt.Sprintf("s%d", i)
		s.startSessionPublishAttempt(sid, testPublishAttempt)
		s.finishSessionPublishAttempt(sid, testPublishAttempt, sessionPublishResult{}, nil)
	}
	if n := len(s.sessionPublishAttempts); n > sessionPublishAttemptMaxFinished+1 {
		t.Errorf("kept %d attempts, want at most %d finished plus the running one", n, sessionPublishAttemptMaxFinished)
	}
	if got := s.sessionPublishAttemptOf("run", testPublishAttempt).State; got != sessionPublishAttemptRunning {
		t.Errorf("running attempt = %q after pruning, want running", got)
	}
}
