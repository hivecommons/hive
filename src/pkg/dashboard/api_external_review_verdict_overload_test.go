package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// postExternalVerdictThroughGuard sends a verdict through the worker-route
// guard the route is registered under, with ctx as the request's context.
func postExternalVerdictThroughGuard(ctx context.Context, srv *Server, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/contribute/review-verdict", strings.NewReader(body)).WithContext(ctx)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "session-1"})
	w := httptest.NewRecorder()
	srv.workerRoute(srv.handleContributeReviewVerdict)(w, req)
	return w
}

// A verdict that cannot get its head because another one is still being
// posted is answered 503 with Retry-After (header and body), not left to
// hang, and the hive logs the 5xx once with the worker that got it
// (hivecommons/hive#26188, #25994).
func TestExternalReviewVerdictOverloadedAnswersRetryAfterAndIsLogged(t *testing.T) {
	posted := 0
	srv := newExternalVerdictRouteServer(t, &posted)
	logs := captureWorkerRouteLog(srv)
	release := srv.deps.GHClient.HoldExternalVerdictHeadForTest("o/r", 70, externalVerdictRouteHead)
	body := strings.Replace(externalVerdictRouteBody(t, "o/r", 70, externalVerdictRouteReport("o/r", 70, "correctness")),
		`{`, `{"instance":"w-7",`, 1)

	// The caller's own deadline has passed: the wait ends at once.
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	w := postExternalVerdictThroughGuard(gone, srv, body)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body=%s", w.Code, w.Body.String())
	}
	resp := decodeExternalVerdictResponse(t, w)
	if resp["status"] != string(ghpkg.ExternalVerdictOverloaded) || resp["ok"] != false || resp["recorded"] != false {
		t.Fatalf("body = %v, want status overloaded and nothing recorded", resp)
	}
	secs, _ := resp[externalVerdictRetryAfterField].(float64)
	if secs < 1 || w.Header().Get("Retry-After") != strconv.Itoa(int(secs)) {
		t.Fatalf("Retry-After header %q and %s %v, want the same positive seconds", w.Header().Get("Retry-After"), externalVerdictRetryAfterField, resp[externalVerdictRetryAfterField])
	}
	if posted != 0 {
		t.Fatalf("an overloaded verdict posted %d reviews, want 0", posted)
	}
	failures := logs.failures(t)
	if len(failures) != 1 {
		t.Fatalf("logged %d 5xx lines, want 1: %v", len(failures), failures)
	}
	line := failures[0]
	if line["reason"] != string(ghpkg.ExternalVerdictOverloaded) || line["instance"] != "w-7" || line["login"] != "granted" ||
		line["route"] != "POST /api/contribute/review-verdict" {
		t.Fatalf("5xx log line = %v, want the route, reason overloaded, instance w-7 and the login", line)
	}

	// Once the head is free the same verdict is delivered, and a success
	// logs no 5xx line.
	release()
	if w := postExternalVerdictThroughGuard(context.Background(), srv, body); w.Code != http.StatusOK {
		t.Fatalf("after the head is free: status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	if posted != 1 {
		t.Fatalf("posted %d reviews, want 1", posted)
	}
	if got := len(logs.failures(t)); got != 1 {
		t.Fatalf("a delivered verdict logged a 5xx line (%d in all, want still 1)", got)
	}
}
