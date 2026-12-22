package dashboard

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

// externalVerdictRouteBodyWithInstance is the route body a reviewer-farm
// worker sends: the same shape as externalVerdictRouteBody plus the worker
// instance whose login#instance window the admission is counted against.
func externalVerdictRouteBodyWithInstance(t *testing.T, repo string, number int, instance, perspective string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"repo":     repo,
		"number":   number,
		"head_sha": externalVerdictRouteHead,
		"body":     "Reviewed the change.",
		"instance": instance,
		"report":   externalVerdictRouteReport(repo, number, perspective),
	})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	return string(raw)
}

// A rate-limited verdict answers 429 with how long to wait: the HTTP-standard
// Retry-After header and a retry_after_s field, so a delivery client can hold
// the finished verdict and redeliver it instead of discarding the review
// (hivecommons/hive#25951). The per-worker window is keyed on the instance
// the submission names, so a refusal under a login's aggregate names the
// login limit, never a worker's own budget it is far below.
func TestExternalReviewVerdictRateLimitAnswersRetryAfter(t *testing.T) {
	posted := 0
	srv := newExternalVerdictRouteServer(t, &posted)
	// An explicit per-login aggregate of two admissions per hour: small
	// enough to reach in three submissions, with every worker's own budget
	// (the default 30) far above it, so the aggregate is what refuses.
	loginLimit := 2
	srv.deps.Config.Review.ExternalVerdicts.LoginLimitPerHour = &loginLimit

	// Two farm workers of the granted login each record one perspective on
	// their own PR: both land inside the login's budget.
	for i, instance := range []string{"worker-1", "worker-2"} {
		w := postExternalVerdictAsReviewer(srv, externalVerdictRouteBodyWithInstance(t, "o/r", 70+i, instance, "correctness"))
		if w.Code != http.StatusOK {
			t.Fatalf("%s status = %d, want %d; body=%s", instance, w.Code, http.StatusOK, w.Body.String())
		}
	}

	// A third submission, from a worker whose own window holds one of
	// thirty, is refused by the login's aggregate of two.
	w := postExternalVerdictAsReviewer(srv, externalVerdictRouteBodyWithInstance(t, "o/r", 72, "worker-1", "style"))
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("over-budget status = %d, want %d; body=%s", w.Code, http.StatusTooManyRequests, w.Body.String())
	}
	resp := decodeExternalVerdictResponse(t, w)
	if resp["status"] != "rate_limited" {
		t.Fatalf("over-budget status field = %v, want rate_limited", resp["status"])
	}
	reason, _ := resp["reason"].(string)
	if !strings.Contains(reason, "external_verdict_login_limit") {
		t.Fatalf("reason does not name the login limit: %q", reason)
	}
	if !strings.Contains(reason, "review.external_verdicts.login_limit_per_hour") {
		t.Fatalf("reason does not name the config field to raise: %q", reason)
	}
	// The wait is carried twice: as seconds in the body and as the standard
	// header, so a client reading either can redeliver after it.
	retryAfter, ok := resp["retry_after_s"].(float64)
	if !ok || retryAfter <= 0 || retryAfter > 3600 {
		t.Fatalf("retry_after_s = %v, want a positive wait of at most the one-hour window", resp["retry_after_s"])
	}
	header := w.Header().Get("Retry-After")
	if header == "" {
		t.Fatal("the 429 answer carries no Retry-After header")
	}
	headerSeconds, err := strconv.Atoi(header)
	if err != nil {
		t.Fatalf("Retry-After header = %q, want an integer second count", header)
	}
	if headerSeconds != int(retryAfter) {
		t.Fatalf("Retry-After header = %d, want the same wait as retry_after_s (%d)", headerSeconds, int(retryAfter))
	}
}
