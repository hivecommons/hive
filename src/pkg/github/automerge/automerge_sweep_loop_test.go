package automerge

// Open-PR listing retry (hivecommons/hive#29269): a transient transport
// failure on the sweep's shared /pulls listing must not fail the fork-pr
// automation sweep — and every other lane sharing the listing — for a whole
// tick. One timeout awaiting headers self-reported 31 failed passes in 10
// minutes; the listing now rides out a transient failure the way the open-PR
// guard's does (hivecommons/hive#24857).

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	hgithub "github.com/hivecommons/hive/pkg/github"
)

// shrinkAutoMergeListRetry shrinks the listing retry backoff for one test so
// a failing listing does not pay the production pause.
func shrinkAutoMergeListRetry(t *testing.T) {
	t.Helper()
	prev := autoMergeListRetryBackoff
	autoMergeListRetryBackoff = time.Millisecond
	t.Cleanup(func() { autoMergeListRetryBackoff = prev })
}

// sweepListPR is the one open PR the listing tests serve.
func sweepListPR() map[string]any {
	return map[string]any{
		"number": 7,
		"state":  "open",
		"user":   map[string]any{"login": "bob", "type": "User"},
		"head":   map[string]any{"sha": "sha7", "repo": map[string]any{"full_name": "acme/widget"}},
		"base":   map[string]any{"ref": "main", "repo": map[string]any{"full_name": "acme/widget"}},
	}
}

// newSweepListServer serves /repos/acme/widget/pulls, failing the first
// fail calls with status (plus Retry-After when the status is 429) and
// answering the PR from then on. calls counts the listing requests seen.
func newSweepListServer(t *testing.T, fail int, status int, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widget/pulls" {
			http.NotFound(w, r)
			return
		}
		if n := calls.Add(1); fail > 0 && int(n) <= fail {
			if status == http.StatusTooManyRequests {
				w.Header().Set("Retry-After", "1")
			}
			http.Error(w, "list error", status)
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{sweepListPR()})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestListOpenPullRequestsRetriesTransientFailure pins the reported defect
// (hivecommons/hive#29269): two 502s on the listing must not fail the pass
// when the third attempt answers.
func TestListOpenPullRequestsRetriesTransientFailure(t *testing.T) {
	shrinkAutoMergeListRetry(t)
	var calls atomic.Int32
	api := newSweepListServer(t, 2, http.StatusBadGateway, &calls)
	e := newAutoMergeSweepClient(api.URL)
	prs, err := e.listOpenPullRequests(context.Background(), "acme", "widget")
	if err != nil || len(prs) != 1 {
		t.Fatalf("listOpenPullRequests = %v, %v; want the PR after riding out two 502s", prs, err)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("pulls calls = %d, want 3 (first attempt plus %d retries)", got, autoMergeListRetries)
	}
}

// TestListOpenPullRequestsRetryExhaustedStillFails keeps the failure
// observable: a listing that keeps failing returns the error after the
// bounded retries, so the sweep's WARN and its transient classification are
// unchanged.
func TestListOpenPullRequestsRetryExhaustedStillFails(t *testing.T) {
	shrinkAutoMergeListRetry(t)
	var calls atomic.Int32
	api := newSweepListServer(t, 1<<20, http.StatusBadGateway, &calls)
	e := newAutoMergeSweepClient(api.URL)
	prs, err := e.listOpenPullRequests(context.Background(), "acme", "widget")
	if err == nil || prs != nil {
		t.Fatalf("listOpenPullRequests = %v, %v; want the error once the retries are spent", prs, err)
	}
	if got := calls.Load(); got != 1+autoMergeListRetries {
		t.Fatalf("pulls calls = %d, want %d (first attempt plus every retry)", got, 1+autoMergeListRetries)
	}
}

// TestListOpenPullRequestsQuotaRefusalNotRetried: a 429 answers for quota
// the client's pacing has already backed off for; retrying it within the
// backoff's seconds cannot succeed, so it fails at once.
func TestListOpenPullRequestsQuotaRefusalNotRetried(t *testing.T) {
	t.Cleanup(hgithub.ResetRateLimitPacingForTest)
	shrinkAutoMergeListRetry(t)
	var calls atomic.Int32
	api := newSweepListServer(t, 1<<20, http.StatusTooManyRequests, &calls)
	e := newAutoMergeSweepClient(api.URL)
	if _, err := e.listOpenPullRequests(context.Background(), "acme", "widget"); err == nil {
		t.Fatal("listOpenPullRequests succeeded; want the quota refusal returned")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("pulls calls = %d, want 1: a quota refusal is not retried", got)
	}
}

// TestListOpenPullRequestsSpentDeadlineNotRetried: the caller's spent
// deadline leaves no budget for an immediate retry, so the listing fails at
// once (counted through the retry pauses, since an expired context refuses
// before the request is sent).
func TestListOpenPullRequestsSpentDeadlineNotRetried(t *testing.T) {
	shrinkAutoMergeListRetry(t)
	var sleeps atomic.Int32
	prevSleep := autoMergeListRetrySleep
	autoMergeListRetrySleep = func(ctx context.Context, d time.Duration) error {
		sleeps.Add(1)
		return prevSleep(ctx, d)
	}
	t.Cleanup(func() { autoMergeListRetrySleep = prevSleep })
	var calls atomic.Int32
	api := newSweepListServer(t, 1<<20, http.StatusBadGateway, &calls)
	e := newAutoMergeSweepClient(api.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 0)
	defer cancel()
	_, err := e.listOpenPullRequests(ctx, "acme", "widget")
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("listOpenPullRequests = %v; want the spent deadline", err)
	}
	if got := sleeps.Load(); got != 0 {
		t.Fatalf("retry pauses = %d, want 0: a spent deadline is not retried", got)
	}
}

// TestSweepForkPRAutomationRidesOutTransientListingFailure walks the
// reported symptom end to end: one 502 on the fork-pr automation sweep's
// open-PR listing must not fail the pass (it self-reported as
// github_fetch_transient 31 times in 10 minutes, hivecommons/hive#29269).
func TestSweepForkPRAutomationRidesOutTransientListingFailure(t *testing.T) {
	shrinkAutoMergeListRetry(t)
	fx := validContributorFixture()
	fx.headRepo = "karibhou/widget" // PR 7 comes from a fork
	backend := newContributorLaneAPI(t, &fx)
	backendURL, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatalf("parse test backend URL: %v", err)
	}
	proxy := httputil.NewSingleHostReverseProxy(backendURL)
	var pullsCalls atomic.Int32
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls" &&
			r.URL.Query().Get("state") == "open" && pullsCalls.Add(1) == 1 {
			http.Error(w, "list error", http.StatusBadGateway)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	engine := newContributorLaneEngine(front.URL, ContributorLanePolicy{}, nil, Options{
		ForkPRAutomation: func() ForkPRAutomationPolicy {
			return ForkPRAutomationPolicy{OKToTestEnabled: true, OKToTestMinAge: time.Minute}
		},
	})
	if _, err := engine.SweepForkPRAutomation(context.Background(), nil); err != nil {
		t.Fatalf("SweepForkPRAutomation = %v; want the pass to ride out one transient listing failure", err)
	}
	if got := pullsCalls.Load(); got != 2 {
		t.Fatalf("pulls calls = %d, want 2 (failed attempt plus one retry)", got)
	}
}
