package dashboard

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
	"github.com/hivecommons/hive/pkg/review"
)

// hivecommons/hive#25981: workers behind one GitHub login saw HTTP 500 in
// short bursts on the presence and claim routes and nothing on the hive said
// why. These tests pin the hive's own share: no worker route answers a bare
// 500 for a condition that clears on its own, every 5xx it does answer is
// logged once with the route, instance, duration and reason, and a fleet
// calling in the same second costs one identity check and a bounded number
// of queue rebuilds.

// workerFleetSize is how many workers call at once in the concurrency tests:
// more than the thirty the issue names.
const workerFleetSize = 40

// workerTokenSeq makes each test token unique for the life of the process.
var workerTokenSeq atomic.Int64

// uniqueWorkerToken returns a token no other test, and no earlier run of the
// same test under -count, has presented: the token validation cache is
// process-wide, so a reused token is answered from another run's entry.
func uniqueWorkerToken(name string) string {
	return "ghp_25981_" + name + "_" + strconv.FormatInt(workerTokenSeq.Add(1), 10)
}

// workerRouteLogCapture collects the guard's log lines as JSON objects.
type workerRouteLogCapture struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *workerRouteLogCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Write(p)
}

func (c *workerRouteLogCapture) raw() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

// failures returns the "worker route answered 5xx" records.
func (c *workerRouteLogCapture) failures(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(c.raw()), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line is not JSON: %q", line)
		}
		if rec["msg"] == "worker route answered 5xx" {
			out = append(out, rec)
		}
	}
	return out
}

// captureWorkerRouteLog points the server's logger at a capture.
func captureWorkerRouteLog(s *Server) *workerRouteLogCapture {
	c := &workerRouteLogCapture{}
	s.logger = slog.New(slog.NewJSONHandler(c, &slog.HandlerOptions{Level: slog.LevelInfo}))
	return c
}

// identityStub is a GitHub /user stand-in whose answer the test switches.
type identityStub struct {
	srv    *httptest.Server
	hits   atomic.Int32
	status atomic.Int32
	// gate, when set, holds every answer until the test closes it: a slow
	// GitHub the test releases once the fleet has gathered behind it.
	gate    chan struct{}
	headers map[string]string
}

func newIdentityStub(t *testing.T, login string, gated bool) *identityStub {
	t.Helper()
	st := &identityStub{}
	if gated {
		st.gate = make(chan struct{})
		t.Cleanup(st.release)
	}
	st.status.Store(http.StatusOK)
	st.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st.hits.Add(1)
		if st.gate != nil {
			<-st.gate
		}
		for k, v := range st.headers {
			w.Header().Set(k, v)
		}
		status := int(st.status.Load())
		w.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = w.Write([]byte(`{"login":"` + login + `"}`))
		}
	}))
	t.Cleanup(st.srv.Close)
	return st
}

// release lets the gated answers through; safe to call more than once.
func (st *identityStub) release() {
	if st.gate == nil {
		return
	}
	select {
	case <-st.gate:
	default:
		close(st.gate)
	}
}

// fleetGatherTimeout bounds the wait for a fleet to gather behind one run.
const fleetGatherTimeout = 10 * time.Second

// releaseWhenFleetWaitsOnIdentity lets the gated identity answer through once
// every other worker is waiting on the one check in flight for token.
func releaseWhenFleetWaitsOnIdentity(t *testing.T, stub *identityStub, token string) {
	t.Helper()
	testutil.Eventually(t, fleetGatherTimeout, func() bool {
		return ghTokenChecks.waiting(ghTokenCacheKey(token)) == workerFleetSize-1
	}, "the fleet never gathered behind one identity check")
	stub.release()
}

// workerFleetServer is the reviewer-lane admission server with its identity
// check pointed at stub, so a bearer token resolves through the real
// validation path.
func workerFleetServer(t *testing.T, stub *identityStub) *Server {
	t.Helper()
	s := reviewerLaneAdmissionTestServer(t)
	s.deps.Config.GitHub.OAuthAPIURLOverride = stub.srv.URL
	return s
}

// workerCall sends one worker-route request through the mux with a bearer
// token, as a farm worker does.
func workerCall(s *Server, method, path, token string, body any) *httptest.ResponseRecorder {
	var reader *strings.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		reader = strings.NewReader(string(b))
	} else {
		reader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, reader)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	return rec
}

func decodeWorkerBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("body is not JSON (%d): %q", rec.Code, rec.Body.String())
	}
	return out
}

// fleet starts fn once per worker, all released together. The returned func
// waits for every worker and returns each one's answer.
func fleet(n int, fn func(i int) *httptest.ResponseRecorder) func() []*httptest.ResponseRecorder {
	out := make([]*httptest.ResponseRecorder, n)
	start := make(chan struct{})
	var ready, done sync.WaitGroup
	for i := 0; i < n; i++ {
		ready.Add(1)
		done.Add(1)
		go func(i int) {
			defer done.Done()
			ready.Done()
			<-start
			out[i] = fn(i)
		}(i)
	}
	ready.Wait()
	close(start)
	return func() []*httptest.ResponseRecorder {
		done.Wait()
		return out
	}
}

// workerRouteCases names every guarded route with a request that reaches its
// identity check.
func workerRouteCases() []struct {
	method, path string
	body         any
	instance     string
} {
	claim := map[string]any{"role": "reviewer", "repo": "myorg/repo1", "number": admissionPRGreen050, "instance": "w-1"}
	return []struct {
		method, path string
		body         any
		instance     string
	}{
		{http.MethodPost, "/api/contribute/worker-presence", map[string]any{"role": "reviewer", "instance": "w-1"}, "w-1"},
		{http.MethodGet, "/api/contribute/worker-presence", nil, ""},
		{http.MethodGet, "/api/contribute/role-work?role=reviewer", nil, ""},
		{http.MethodPost, "/api/contribute/role-work/claim", claim, "w-1"},
		{http.MethodPost, "/api/contribute/role-work/renew", claim, "w-1"},
		{http.MethodPost, "/api/contribute/role-work/release", claim, "w-1"},
	}
}

// A fleet of one login calling presence and claim in the same second, while
// the identity backend is slow: nobody gets a 5xx, GitHub is asked once, no
// claim rebuilds the queue (hivecommons/hive#26188), and each item ends with
// exactly one holder.
func TestWorkerFleetSameSecondCallsAgainstSlowIdentity(t *testing.T) {
	token := uniqueWorkerToken("fleet_slow_identity")
	stub := newIdentityStub(t, admissionReviewer, true)
	s := workerFleetServer(t, stub)
	logs := captureWorkerRouteLog(s)

	// The queue rebuild is held until the test lets it go, like the identity
	// check: a slow rebuild the whole fleet's listings arrive behind. A claim
	// answers for its one item and must never ask for a rebuild at all.
	var builds atomic.Int32
	buildGate := make(chan struct{})
	reviewQueueSnapshotBuilder = func(s *Server, now time.Time) (reviewQueueSnapshotResult, error) {
		builds.Add(1)
		<-buildGate
		return s.reviewQueueSnapshot(now)
	}
	t.Cleanup(func() { reviewQueueSnapshotBuilder = nil })

	instance := func(i int) string { return "w-" + strconv.Itoa(i) }
	waitPresence := fleet(workerFleetSize, func(i int) *httptest.ResponseRecorder {
		return workerCall(s, http.MethodPost, "/api/contribute/worker-presence", token,
			map[string]any{"role": "reviewer", "instance": instance(i)})
	})
	releaseWhenFleetWaitsOnIdentity(t, stub, token)
	presence := waitPresence()
	for i, rec := range presence {
		if rec.Code != http.StatusOK {
			t.Fatalf("presence from %s = %d, want 200: %s", instance(i), rec.Code, rec.Body.String())
		}
	}
	if got := stub.hits.Load(); got != 1 {
		t.Fatalf("GitHub /user called %d times for %d same-second workers on one token, want 1", got, workerFleetSize)
	}
	if rows := s.workerPresence().List(time.Now()); len(rows) != workerFleetSize {
		t.Fatalf("presence rows = %d, want one per instance (%d)", len(rows), workerFleetSize)
	}

	// Even workers claim one offered head, odd workers the other.
	target := func(i int) int {
		if i%2 == 0 {
			return admissionPRGreen050
		}
		return admissionPRPendingNoStage
	}
	waitClaims := fleet(workerFleetSize, func(i int) *httptest.ResponseRecorder {
		return workerCall(s, http.MethodPost, "/api/contribute/role-work/claim", token,
			map[string]any{"role": "reviewer", "repo": "myorg/repo1", "number": target(i), "instance": instance(i)})
	})
	claims := waitClaims()
	if got := builds.Load(); got != 0 {
		t.Fatalf("review queue rebuilt %d times for %d same-second claims, want 0", got, workerFleetSize)
	}

	// The same fleet reading the lane in one second shares one rebuild.
	waitListings := fleet(workerFleetSize, func(i int) *httptest.ResponseRecorder {
		return workerCall(s, http.MethodGet, "/api/contribute/role-work?role=reviewer", token, nil)
	})
	testutil.Eventually(t, fleetGatherTimeout, func() bool {
		return reviewQueueBuilds.waiting(fmt.Sprintf("%p", s)) == workerFleetSize-1
	}, "the fleet never gathered behind one review queue rebuild")
	close(buildGate)
	for i, rec := range waitListings() {
		if rec.Code != http.StatusOK {
			t.Fatalf("listing from %s = %d, want 200: %s", instance(i), rec.Code, rec.Body.String())
		}
	}
	if got := builds.Load(); got != 1 {
		t.Fatalf("review queue rebuilt %d times for %d same-second listings, want 1", got, workerFleetSize)
	}
	winners := map[int][]string{}
	for i, rec := range claims {
		switch rec.Code {
		case http.StatusOK:
			if decodeWorkerBody(t, rec)["status"] != "claimed" {
				t.Fatalf("claim from %s = 200 %s, want status claimed", instance(i), rec.Body.String())
			}
			winners[target(i)] = append(winners[target(i)], instance(i))
		case http.StatusConflict:
			if decodeWorkerBody(t, rec)["status"] != "held" {
				t.Fatalf("losing claim from %s = 409 %s, want status held", instance(i), rec.Body.String())
			}
		default:
			t.Fatalf("claim from %s = %d, want 200 or 409: %s", instance(i), rec.Code, rec.Body.String())
		}
	}
	for _, n := range []int{admissionPRGreen050, admissionPRPendingNoStage} {
		if len(winners[n]) != 1 {
			t.Fatalf("PR #%d has %d holders %v, want exactly 1", n, len(winners[n]), winners[n])
		}
		claim, held := s.clankerLaneClaims().liveClaim("reviewer", "myorg/repo1", n)
		if !held || claim.Holder != admissionReviewer+"#"+winners[n][0] {
			t.Fatalf("PR #%d live claim = %+v (held=%v), want holder %s#%s", n, claim, held, admissionReviewer, winners[n][0])
		}
	}
	if got := stub.hits.Load(); got != 1 {
		t.Fatalf("GitHub /user called %d times after the claims, want still 1", got)
	}
	if got := logs.failures(t); len(got) != 0 {
		t.Fatalf("a healthy burst logged %d 5xx lines: %v", len(got), got)
	}
}

// While the identity backend is briefly failing, the whole fleet is told to
// retry (503, Retry-After, a reason) from ONE upstream call, nobody is let
// in, and the same token works again once the failure has aged out.
func TestWorkerFleetIdentityOutageAnswersRetryNotFiveHundred(t *testing.T) {
	token := uniqueWorkerToken("fleet_identity_outage")
	stub := newIdentityStub(t, admissionReviewer, true)
	stub.status.Store(http.StatusBadGateway)
	s := workerFleetServer(t, stub)
	logs := captureWorkerRouteLog(s)
	wantRetry := strconv.Itoa(int(ghTokenRetryTTL / time.Second))

	waitOut := fleet(workerFleetSize, func(i int) *httptest.ResponseRecorder {
		if i%2 == 0 {
			return workerCall(s, http.MethodPost, "/api/contribute/worker-presence", token,
				map[string]any{"role": "reviewer", "instance": "w-" + strconv.Itoa(i)})
		}
		return workerCall(s, http.MethodPost, "/api/contribute/role-work/claim", token,
			map[string]any{"role": "reviewer", "repo": "myorg/repo1", "number": admissionPRGreen050, "instance": "w-" + strconv.Itoa(i)})
	})
	releaseWhenFleetWaitsOnIdentity(t, stub, token)
	out := waitOut()
	for i, rec := range out {
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("worker %d = %d, want 503: %s", i, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Retry-After"); got != wantRetry {
			t.Fatalf("worker %d Retry-After = %q, want %q", i, got, wantRetry)
		}
		body := decodeWorkerBody(t, rec)
		if body[workerRouteReasonField] != workerRouteReasonIdentityUnavailable || body["ok"] != false {
			t.Fatalf("worker %d body = %v, want reason_code %s", i, body, workerRouteReasonIdentityUnavailable)
		}
		if body[workerRouteRetryAfterField] != float64(ghTokenRetryTTL/time.Second) {
			t.Fatalf("worker %d retry_after_s = %v, want %v", i, body[workerRouteRetryAfterField], ghTokenRetryTTL/time.Second)
		}
	}
	if got := stub.hits.Load(); got != 1 {
		t.Fatalf("GitHub /user called %d times during the outage, want 1", got)
	}
	// Authentication is not loosened: nothing was announced or claimed.
	if rows := s.workerPresence().List(time.Now()); len(rows) != 0 {
		t.Fatalf("an unverified caller announced %d presence rows", len(rows))
	}
	if _, held := s.clankerLaneClaims().liveClaim("reviewer", "myorg/repo1", admissionPRGreen050); held {
		t.Fatal("an unverified caller took a claim")
	}
	// Every 503 is logged once, with its route, instance and reason, and
	// never with the credential.
	failures := logs.failures(t)
	if len(failures) != workerFleetSize {
		t.Fatalf("logged %d 5xx lines for %d refused calls, want one each", len(failures), workerFleetSize)
	}
	seen := map[string]bool{}
	for _, rec := range failures {
		if rec["reason"] != workerRouteReasonIdentityUnavailable || rec["status"] != float64(http.StatusServiceUnavailable) || rec["level"] != "ERROR" {
			t.Fatalf("log line = %v, want an ERROR 503 with reason %s", rec, workerRouteReasonIdentityUnavailable)
		}
		if _, ok := rec["duration_ms"].(float64); !ok {
			t.Fatalf("log line has no duration_ms: %v", rec)
		}
		route, _ := rec["route"].(string)
		if route != "POST /api/contribute/worker-presence" && route != "POST /api/contribute/role-work/claim" {
			t.Fatalf("log line route = %q", route)
		}
		instance, _ := rec["instance"].(string)
		if seen[instance] {
			t.Fatalf("instance %s logged twice", instance)
		}
		seen[instance] = true
	}
	if len(seen) != workerFleetSize || !seen["w-0"] || !seen["w-"+strconv.Itoa(workerFleetSize-1)] {
		t.Fatalf("logged instances = %v, want every worker's", seen)
	}
	if strings.Contains(logs.raw(), token) {
		t.Fatal("the bearer token reached the log")
	}

	// GitHub recovers and the short failure entry ages out: the same token
	// is accepted again without a restart.
	stub.status.Store(http.StatusOK)
	expireTokenCacheEntry(token)
	rec := workerCall(s, http.MethodPost, "/api/contribute/worker-presence", token,
		map[string]any{"role": "reviewer", "instance": "w-0"})
	if rec.Code != http.StatusOK {
		t.Fatalf("presence after recovery = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

// Every guarded route answers a rate-limited identity check with 429 and a
// Retry-After, an unreachable one with 503, and a rejected or missing
// credential with the same 401 as before.
func TestWorkerRoutesNameWhyIdentityCouldNotBeChecked(t *testing.T) {
	wantRetry := strconv.Itoa(int(ghTokenRetryTTL / time.Second))
	for i, tc := range workerRouteCases() {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			stub := newIdentityStub(t, admissionReviewer, false)
			s := workerFleetServer(t, stub)
			logs := captureWorkerRouteLog(s)
			suffix := strconv.Itoa(i)

			stub.status.Store(http.StatusForbidden)
			stub.headers = map[string]string{"X-RateLimit-Remaining": "0"}
			rec := workerCall(s, tc.method, tc.path, uniqueWorkerToken("route_limited_"+suffix), tc.body)
			if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != wantRetry {
				t.Fatalf("rate-limited identity = %d Retry-After %q, want 429 %s: %s", rec.Code, rec.Header().Get("Retry-After"), wantRetry, rec.Body.String())
			}
			if body := decodeWorkerBody(t, rec); body[workerRouteReasonField] != workerRouteReasonIdentityRateLimited {
				t.Fatalf("rate-limited body = %v", body)
			}
			if got := logs.failures(t); len(got) != 0 {
				t.Fatalf("a 429 was logged as a 5xx: %v", got)
			}

			stub.status.Store(http.StatusInternalServerError)
			stub.headers = nil
			rec = workerCall(s, tc.method, tc.path, uniqueWorkerToken("route_down_"+suffix), tc.body)
			if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != wantRetry {
				t.Fatalf("unreachable identity = %d Retry-After %q, want 503 %s: %s", rec.Code, rec.Header().Get("Retry-After"), wantRetry, rec.Body.String())
			}
			if body := decodeWorkerBody(t, rec); body[workerRouteReasonField] != workerRouteReasonIdentityUnavailable {
				t.Fatalf("unreachable body = %v", body)
			}
			failures := logs.failures(t)
			if len(failures) != 1 {
				t.Fatalf("logged %d 5xx lines, want 1: %v", len(failures), failures)
			}
			wantRoute := tc.method + " " + strings.SplitN(tc.path, "?", 2)[0]
			if failures[0]["route"] != wantRoute || failures[0]["instance"] != tc.instance {
				t.Fatalf("log line = %v, want route %q instance %q", failures[0], wantRoute, tc.instance)
			}

			stub.status.Store(http.StatusUnauthorized)
			rec = workerCall(s, tc.method, tc.path, uniqueWorkerToken("route_revoked_"+suffix), tc.body)
			if rec.Code != http.StatusUnauthorized || rec.Header().Get("Retry-After") != "" {
				t.Fatalf("rejected credential = %d Retry-After %q, want a plain 401: %s", rec.Code, rec.Header().Get("Retry-After"), rec.Body.String())
			}
			if _, has := decodeWorkerBody(t, rec)[workerRouteReasonField]; has {
				t.Fatalf("a rejected credential was given a retry reason: %s", rec.Body.String())
			}
			rec = workerCall(s, tc.method, tc.path, "", tc.body)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("no credential = %d, want 401: %s", rec.Code, rec.Body.String())
			}
			if got := logs.failures(t); len(got) != 1 {
				t.Fatalf("a 401 was logged as a 5xx: %v", got)
			}
		})
	}
}

// An unreadable review state is a fault on the hive: the listing names it,
// and the claim reports it instead of calling the item "not in the lane".
func TestReviewerLaneUnreadableStateIsNamedNotHidden(t *testing.T) {
	s := reviewerLaneAdmissionTestServer(t)
	logs := captureWorkerRouteLog(s)
	if err := os.WriteFile(review.ReviewVerdictsPath, []byte("{not json"), 0o600); err != nil {
		t.Fatalf("corrupt verdicts: %v", err)
	}

	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=reviewer", admissionReviewer)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("listing = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	body := decodeWorkerBody(t, rec)
	if body[workerRouteReasonField] != workerRouteReasonReviewStateUnreadable || !strings.Contains(body["error"].(string), "review verdicts unreadable") {
		t.Fatalf("listing body = %v", body)
	}
	if rec.Header().Get("Retry-After") != "" {
		t.Fatalf("a fault that does not clear on its own carried Retry-After %q", rec.Header().Get("Retry-After"))
	}

	rec = roleWorkPost(t, s, "/api/contribute/role-work/claim", admissionReviewer,
		map[string]any{"role": "reviewer", "repo": "myorg/repo1", "number": admissionPRGreen050, "instance": "w-9"})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("claim = %d, want 500 (not a 409 not_in_lane): %s", rec.Code, rec.Body.String())
	}
	body = decodeWorkerBody(t, rec)
	if body[workerRouteReasonField] != workerRouteReasonReviewStateUnreadable || body["status"] != nil {
		t.Fatalf("claim body = %v", body)
	}
	// The claim answer names the fault, not the hive's file path: the
	// underlying error is for the log only.
	if strings.Contains(rec.Body.String(), "review verdicts unreadable") || strings.Contains(rec.Body.String(), review.ReviewVerdictsPath) {
		t.Fatalf("claim answer carried the underlying error: %s", rec.Body.String())
	}
	if _, held := s.clankerLaneClaims().liveClaim("reviewer", "myorg/repo1", admissionPRGreen050); held {
		t.Fatal("a claim was taken from a lane that could not be read")
	}

	failures := logs.failures(t)
	if len(failures) != 2 {
		t.Fatalf("logged %d 5xx lines, want 2: %v", len(failures), failures)
	}
	if failures[0]["route"] != "GET /api/contribute/role-work" || failures[0]["login"] != admissionReviewer ||
		!strings.Contains(failures[0]["detail"].(string), "review verdicts unreadable") {
		t.Fatalf("listing log line = %v", failures[0])
	}
	if failures[1]["route"] != "POST /api/contribute/role-work/claim" || failures[1]["instance"] != "w-9" ||
		failures[1]["reason"] != workerRouteReasonReviewStateUnreadable {
		t.Fatalf("claim log line = %v", failures[1])
	}
}

func TestWorkerRouteGuardAnswersAPanicAsAReasoned500(t *testing.T) {
	s := NewServer(0, nil)
	logs := captureWorkerRouteLog(s)
	h := s.workerRoute(func(w http.ResponseWriter, r *http.Request) {
		noteWorkerRouteInstance(r, "w-3")
		panic(errors.New("nil lane store"))
	})
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodPost, "/api/contribute/role-work/claim", nil))
	if rec.Code != http.StatusInternalServerError || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("panic answered %d %q, want a JSON 500", rec.Code, rec.Header().Get("Content-Type"))
	}
	if body := decodeWorkerBody(t, rec); body[workerRouteReasonField] != workerRouteReasonInternalError || body["ok"] != false {
		t.Fatalf("panic body = %v", body)
	}
	if strings.Contains(rec.Body.String(), "nil lane store") {
		t.Fatal("the panic text was sent to the caller")
	}
	failures := logs.failures(t)
	if len(failures) != 1 || failures[0]["reason"] != workerRouteReasonInternalError ||
		failures[0]["detail"] != "panic: nil lane store" || failures[0]["instance"] != "w-3" {
		t.Fatalf("panic log = %v", failures)
	}

	// A string panic and any other value are both rendered for the log.
	if got := panicText("boom"); got != "boom" {
		t.Fatalf("panicText(string) = %q", got)
	}
	if got := panicText(42); got != "non-error panic value" {
		t.Fatalf("panicText(int) = %q", got)
	}
}

// A handler that panics after it began its answer keeps the status it sent:
// the guard logs the panic but cannot rewrite the response.
func TestWorkerRouteGuardPanicAfterTheAnswerBegan(t *testing.T) {
	s := NewServer(0, nil)
	logs := captureWorkerRouteLog(s)
	h := s.workerRoute(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		panic("late")
	})
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/api/contribute/role-work", nil))
	if rec.Code != http.StatusBadGateway || rec.Body.Len() != 0 {
		t.Fatalf("late panic rewrote the answer: %d %q", rec.Code, rec.Body.String())
	}
	failures := logs.failures(t)
	if len(failures) != 1 || failures[0]["detail"] != "panic: late" || failures[0]["status"] != float64(http.StatusBadGateway) {
		t.Fatalf("late panic log = %v", failures)
	}
}

// http.ErrAbortHandler is the server's own signal, not a fault: the guard
// passes it on and neither answers nor names it an internal error.
func TestWorkerRouteGuardPassesAbortHandlerThrough(t *testing.T) {
	s := NewServer(0, nil)
	logs := captureWorkerRouteLog(s)
	h := s.workerRoute(func(w http.ResponseWriter, r *http.Request) { panic(http.ErrAbortHandler) })
	rec := httptest.NewRecorder()
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		h(rec, httptest.NewRequest(http.MethodGet, "/api/contribute/role-work", nil))
	}()
	if recovered != http.ErrAbortHandler {
		t.Fatalf("recovered %v, want http.ErrAbortHandler passed through", recovered)
	}
	if rec.Body.Len() != 0 || len(logs.failures(t)) != 0 {
		t.Fatalf("an aborted handler was answered or logged: %q %v", rec.Body.String(), logs.failures(t))
	}
}

func TestWorkerRouteGuardLogsOnlyFiveHundreds(t *testing.T) {
	s := NewServer(0, nil)
	logs := captureWorkerRouteLog(s)
	answer := func(status int, instance string) {
		h := s.workerRoute(func(w http.ResponseWriter, r *http.Request) {
			noteWorkerRouteInstance(r, instance)
			if status == http.StatusOK {
				_, _ = w.Write([]byte(`{}`))
				return
			}
			jsonError(w, "x", status)
		})
		h(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/contribute/worker-presence", nil))
	}
	answer(http.StatusOK, "w-1")
	answer(http.StatusConflict, "w-1")
	answer(http.StatusInternalServerError-1, "w-1")
	if got := logs.failures(t); len(got) != 0 {
		t.Fatalf("answers below 500 were logged: %v", got)
	}
	// A 5xx whose handler named no reason is still logged, and says so. An
	// instance that is not a plain name never reaches the log.
	answer(http.StatusInternalServerError, "w 1\ninjected")
	failures := logs.failures(t)
	if len(failures) != 1 || failures[0]["reason"] != workerRouteReasonUnnamed || failures[0]["instance"] != workerRouteLogInstanceInvalid {
		t.Fatalf("unnamed 5xx log = %v", failures)
	}
	if strings.Contains(logs.raw(), "injected") {
		t.Fatal("caller-supplied instance text reached the log")
	}
}

// The note helpers and the failure writer work without the guard (a handler
// called directly), and a sub-second retry is rounded up, never sent as 0.
func TestWorkerRouteFailureWriterWithoutTheGuard(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/contribute/worker-presence", nil)
	noteWorkerRouteInstance(req, "w-1")
	noteWorkerRouteLogin(req, "alice")
	noteWorkerRouteInstance(nil, "w-1")

	rec := httptest.NewRecorder()
	writeWorkerRouteFailure(rec, req, http.StatusServiceUnavailable, "some_reason", "try again", "detail", 300*time.Millisecond)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "1" {
		t.Fatalf("answer = %d Retry-After %q, want 503 with Retry-After 1", rec.Code, rec.Header().Get("Retry-After"))
	}
	body := decodeWorkerBody(t, rec)
	if body[workerRouteReasonField] != "some_reason" || body["error"] != "try again" || body[workerRouteRetryAfterField] != float64(1) {
		t.Fatalf("body = %v", body)
	}
	if strings.Contains(rec.Body.String(), "detail") {
		t.Fatal("the log-only detail was sent to the caller")
	}

	rec = httptest.NewRecorder()
	writeWorkerRouteFailure(rec, req, http.StatusInternalServerError, "fault", "broken", "", 0)
	if rec.Header().Get("Retry-After") != "" {
		t.Fatal("a failure with no retry carried Retry-After")
	}
	if _, has := decodeWorkerBody(t, rec)[workerRouteRetryAfterField]; has {
		t.Fatal("a failure with no retry carried retry_after_s")
	}

	// A missing or rejected credential is not answered here.
	rec = httptest.NewRecorder()
	if refuseWorkerRouteIdentity(rec, req, ghTokenFailureRejected, "p") || refuseWorkerRouteIdentity(rec, req, ghTokenFailureMissing, "p") {
		t.Fatal("a rejected or missing credential was answered as retryable")
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("refuseWorkerRouteIdentity wrote %q for a credential it does not answer", rec.Body.String())
	}
}

func TestInflightGroupSharesOneRunPerKey(t *testing.T) {
	var g inflightGroup[int]
	var runs atomic.Int32
	release := make(chan struct{})
	results := make([]int, workerFleetSize)
	shared := make([]bool, workerFleetSize)
	var done sync.WaitGroup
	for i := 0; i < workerFleetSize; i++ {
		done.Add(1)
		go func(i int) {
			defer done.Done()
			results[i], shared[i] = g.do("k", func() int {
				runs.Add(1)
				<-release
				return 7
			})
		}(i)
	}
	// Hold the run until every other caller is waiting on it.
	testutil.Eventually(t, fleetGatherTimeout, func() bool { return g.waiting("k") == workerFleetSize-1 },
		"the callers never gathered behind one run")
	close(release)
	done.Wait()

	if got := runs.Load(); got != 1 {
		t.Fatalf("fn ran %d times for %d simultaneous callers, want 1", got, workerFleetSize)
	}
	if got := g.waiting("k"); got != 0 {
		t.Fatalf("%d callers still counted as waiting after the run ended", got)
	}
	sharedCount := 0
	for i := range results {
		if results[i] != 7 {
			t.Fatalf("caller %d got %d, want 7", i, results[i])
		}
		if shared[i] {
			sharedCount++
		}
	}
	if sharedCount != workerFleetSize-int(runs.Load()) {
		t.Fatalf("%d callers reported a shared answer, want %d", sharedCount, workerFleetSize-int(runs.Load()))
	}

	// Nothing is remembered after the run, and keys do not share.
	if v, wasShared := g.do("k", func() int { return 8 }); v != 8 || wasShared {
		t.Fatalf("a later call = (%d, %v), want a fresh run", v, wasShared)
	}
	inner, _ := g.do("a", func() int {
		v, _ := g.do("b", func() int { return 2 })
		return v + 1
	})
	if inner != 3 {
		t.Fatalf("distinct keys shared a run: %d", inner)
	}
}

// A waiter must not take the zero value for an answer when the run it waited
// on panicked: an empty queue or a login-less identity would pass for one.
func TestInflightGroupWaitersFailWhenTheRunPanics(t *testing.T) {
	var g inflightGroup[int]
	started := make(chan struct{})
	release := make(chan struct{})
	leader := make(chan any, 1)
	go func() {
		defer func() { leader <- recover() }()
		g.do("k", func() int {
			close(started)
			<-release
			panic("boom")
		})
	}()
	<-started
	waiter := make(chan any, 1)
	go func() {
		defer func() { waiter <- recover() }()
		g.do("k", func() int { return 1 })
	}()
	testutil.Eventually(t, fleetGatherTimeout, func() bool { return g.waiting("k") == 1 },
		"the waiter never joined the run")
	close(release)
	if got := <-leader; got != "boom" {
		t.Fatalf("leader recovered %v, want its own panic", got)
	}
	if got := <-waiter; got != inflightSharedPanic {
		t.Fatalf("waiter recovered %v, want %q", got, inflightSharedPanic)
	}
	// The key is free again.
	if v, _ := g.do("k", func() int { return 5 }); v != 5 {
		t.Fatalf("after a panicked run = %d, want 5", v)
	}
}

// The token cache alone let every caller that missed it make its own GET
// /user. Same-second callers on one token share one check, for a success and
// for a failure alike.
func TestValidateGitHubTokenSharesOneCheckAmongSimultaneousCallers(t *testing.T) {
	for _, tc := range []struct {
		name, token string
		status      int
		wantLogin   string
		wantFailure string
	}{
		{"success", "shared_success", http.StatusOK, "octo-fleet", ""},
		{"failure", "shared_failure", http.StatusBadGateway, "", ghTokenFailureUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := newIdentityStub(t, "octo-fleet", true)
			tc.token = uniqueWorkerToken(tc.token)
			stub.status.Store(int32(tc.status))
			type answer struct{ login, failure string }
			answers := make([]answer, workerFleetSize)
			start := make(chan struct{})
			var done sync.WaitGroup
			for i := 0; i < workerFleetSize; i++ {
				done.Add(1)
				go func(i int) {
					defer done.Done()
					<-start
					login, failure := validateGitHubTokenDetail(tc.token, stub.srv.URL)
					answers[i] = answer{login, failure}
				}(i)
			}
			close(start)
			releaseWhenFleetWaitsOnIdentity(t, stub, tc.token)
			done.Wait()
			for i, got := range answers {
				if got.login != tc.wantLogin || got.failure != tc.wantFailure {
					t.Fatalf("caller %d = (%q, %q), want (%q, %q)", i, got.login, got.failure, tc.wantLogin, tc.wantFailure)
				}
			}
			if got := stub.hits.Load(); got != 1 {
				t.Fatalf("GitHub /user called %d times for %d simultaneous callers, want 1", got, workerFleetSize)
			}
			// The answer was cached under its usual TTL, so revocation is
			// noticed exactly as before.
			entry, ok := tokenCacheEntry(tc.token)
			wantTTL := ghTokenSuccessTTL
			if tc.wantFailure != "" {
				wantTTL = ghTokenRetryTTL
			}
			if remaining := time.Until(entry.expiresAt); !ok || remaining > wantTTL || remaining < wantTTL-time.Minute {
				t.Fatalf("cached entry TTL remaining = %v (cached=%v), want about %v", remaining, ok, wantTTL)
			}
		})
	}
}
