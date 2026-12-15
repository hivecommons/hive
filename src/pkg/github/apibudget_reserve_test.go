package github

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// armAPIBudgetFloorsForTest arms the transport floors and disarms them, and
// the pacer, on cleanup.
func armAPIBudgetFloorsForTest(t *testing.T, reserve, critical int) {
	t.Helper()
	SetAPIBudgetFloors(reserve, critical)
	t.Cleanup(func() {
		SetAPIBudgetFloors(0, 0)
		ResetRateLimitPacingForTest()
	})
}

func coreRateLimitHeader(remaining, limit int, reset time.Time) http.Header {
	h := http.Header{}
	h.Set("X-RateLimit-Resource", githubCoreRateLimitResource)
	h.Set("X-RateLimit-Remaining", strconv.Itoa(remaining))
	h.Set("X-RateLimit-Limit", strconv.Itoa(limit))
	h.Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
	return h
}

func ownBucketTransport(inner http.RoundTripper) *slowStartTransport {
	st := newSlowStartState()
	st.ownBucket = true
	return &slowStartTransport{inner: inner, state: st}
}

// Below github.api_critical the core loops must stop spending: on knuckle
// (#22866) the stage-label, review-dispatch, automerge and contributor-lane
// loops spent the last 247 calls in 81 seconds and every enumeration then
// failed for all repos until the reset. Only the enumeration class may
// spend the reserve.
func TestAPIBudgetReserve_CriticalFloorStopsCoreLoopsNotEnumeration(t *testing.T) {
	now := time.Now()
	resetRESTAccountingForTest(t, now)
	armAPIBudgetFloorsForTest(t, 800, 250)
	reset := now.Add(30 * time.Minute)
	RecordRESTRequest("hive:eval_cycle", http.MethodGet, "/repos/o/r/issues", http.StatusOK, coreRateLimitHeader(247, 7200, reset))

	inner := &countingRoundTripper{}
	tr := ownBucketTransport(inner)
	// Only the reserve is under test here; keep the cold-start pacer out.
	tr.state.coldStartChecked = true
	do := func(ctx context.Context, path string) error {
		t.Helper()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://x"+path, nil)
		resp, err := tr.RoundTrip(req)
		if resp != nil {
			resp.Body.Close()
		}
		return err
	}

	for _, caller := range []string{"hive:stage_labels", "hive:automerge_sweep", "hive:contributor_lane_automerge_sweep", ""} {
		err := do(WithRESTCaller(context.Background(), caller), "/repos/o/r/pulls/1/reviews")
		if !errors.Is(err, ErrAPIBudgetReserve) || !errors.Is(err, ErrPacingShed) || !errors.Is(err, ErrAPIBudgetCritical) {
			t.Fatalf("caller %q below the critical floor: err = %v, want a reserve refusal", caller, err)
		}
	}
	if n := inner.calls.Load(); n != 0 {
		t.Fatalf("refused requests reached GitHub %d times, want 0", n)
	}

	// The enumeration class keeps the reserve; other buckets and agents'
	// own credentials are not the hive's core bucket.
	allowed := []struct {
		name string
		ctx  context.Context
		path string
	}{
		{"enumeration", WithPacingClass(WithRESTCaller(context.Background(), "hive:enumerate_actionable"), PacingHigh), "/repos/o/r/issues"},
		{"search bucket", context.Background(), "/search/issues"},
		{"graphql bucket", context.Background(), "/graphql"},
		{"rate_limit is free", context.Background(), "/rate_limit"},
		{"agent credential", WithRESTCaller(context.Background(), agentRESTCallerPrefix+"scanner"), "/repos/o/r/issues"},
		{"reviewer installation", WithRESTCaller(context.Background(), reviewerRESTCallerPrefix+"hive:review"), "/repos/o/r/pulls"},
	}
	for _, a := range allowed {
		before := inner.calls.Load()
		if err := do(a.ctx, a.path); err != nil {
			t.Fatalf("%s: err = %v, want it to reach GitHub", a.name, err)
		}
		if inner.calls.Load() != before+1 {
			t.Fatalf("%s did not reach GitHub", a.name)
		}
	}

	// At or above the floor, and with the floors disarmed, nothing is refused.
	resetRESTAccountingForTest(t, now)
	RecordRESTRequest("hive:eval_cycle", http.MethodGet, "/repos/o/r/issues", http.StatusOK, coreRateLimitHeader(250, 7200, reset))
	if err := do(WithRESTCaller(context.Background(), "hive:stage_labels"), "/repos/o/r/issues/1/labels"); err != nil {
		t.Fatalf("at the critical floor: err = %v, want nil", err)
	}
	RecordRESTRequest("hive:eval_cycle", http.MethodGet, "/repos/o/r/issues", http.StatusOK, coreRateLimitHeader(10, 7200, reset))
	SetAPIBudgetFloors(0, 0)
	if err := do(WithRESTCaller(context.Background(), "hive:stage_labels"), "/repos/o/r/issues/1/labels"); err != nil {
		t.Fatalf("floors disarmed: err = %v, want nil", err)
	}
}

// A reading from a window that has already reset says nothing about the
// current one, so it must not refuse anything.
func TestAPIBudgetReserve_ResetWindowDoesNotRefuse(t *testing.T) {
	now := time.Now()
	resetRESTAccountingForTest(t, now)
	armAPIBudgetFloorsForTest(t, 800, 250)
	req, _ := http.NewRequestWithContext(WithRESTCaller(context.Background(), "hive:stage_labels"), http.MethodGet, "http://x/repos/o/r/issues", nil)
	if err := apiBudgetReserveRefusal(req, now); err != nil {
		t.Fatalf("no reading: err = %v, want nil", err)
	}
	RecordRESTRequest("hive:eval_cycle", http.MethodGet, "/repos/o/r/issues", http.StatusOK, coreRateLimitHeader(0, 7200, now.Add(time.Minute)))
	if err := apiBudgetReserveRefusal(req, now.Add(2*time.Minute)); err != nil {
		t.Fatalf("after the reset: err = %v, want nil", err)
	}
}

func TestColdStartPaceUntil(t *testing.T) {
	now := time.Date(2026, 12, 9, 23, 27, 0, 0, time.UTC)
	span := 10 * time.Minute
	cases := []struct {
		name      string
		remaining int
		toReset   time.Duration
		want      bool
	}{
		// 12-09 11:27 PM start: 44 min to the reset, the window's share is
		// 5280 and 1600 left leaves 800 above the reserve.
		{"behind the window's share", 1600, 44 * time.Minute, true},
		{"ahead of the window's share", 7000, 30 * time.Minute, false},
		{"exactly the share", 800 + 3600, 30 * time.Minute, false},
		{"already below the reserve", 500, 5 * time.Minute, true},
		{"reset already passed", 100, -time.Minute, false},
	}
	for _, c := range cases {
		ev := RateLimitEntry{Limit: 7200, Remaining: c.remaining, Reset: now.Add(c.toReset)}
		until, got := coldStartPaceUntil(ev, 800, now, span)
		if got != c.want {
			t.Fatalf("%s: pace = %v, want %v", c.name, got, c.want)
		}
		if got && !until.Equal(now.Add(span)) {
			t.Fatalf("%s: until = %v, want %v", c.name, until, now.Add(span))
		}
	}
	if _, got := coldStartPaceUntil(RateLimitEntry{Remaining: 10, Reset: now.Add(time.Minute)}, 800, now, span); got {
		t.Fatal("a reading with no limit must not pace")
	}
}

type headerRoundTripper struct {
	h     http.Header
	calls atomic.Int32
}

func (r *headerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	r.calls.Add(1)
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: r.h.Clone(), Request: req}, nil
}

// After a restart the first core reading decides, once, whether the first
// pass is paced: a cold start that would spend past the window's share
// engages the caution window; one with room to spare does not.
func TestColdStartPacing_FirstReadingEngagesCautionOnce(t *testing.T) {
	cases := []struct {
		name      string
		remaining int
		want      bool
	}{
		{"cold start behind the window's share is paced", 1600, true},
		{"cold start with room to spare is not paced", 7000, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			now := time.Now()
			resetRESTAccountingForTest(t, now)
			armAPIBudgetFloorsForTest(t, 800, 250)
			inner := &headerRoundTripper{h: coreRateLimitHeader(c.remaining, 7200, now.Add(44*time.Minute))}
			tr := ownBucketTransport(restAccountingWrap(inner))
			req, _ := http.NewRequestWithContext(WithRESTCaller(context.Background(), "hive:eval_cycle"), http.MethodGet, "http://x/repos/o/r/issues", nil)
			resp, err := tr.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if got := tr.state.cautious(time.Now()); got != c.want {
				t.Fatalf("cautious after the first reading = %v, want %v", got, c.want)
			}
			tr.state.mu.Lock()
			checked := tr.state.coldStartChecked
			tr.state.mu.Unlock()
			if !checked {
				t.Fatal("the cold-start rule must be applied once, at the first reading")
			}
		})
	}

	// A ledger that is not the hive's own bucket (the hub's pollers) is
	// never paced by the cold-start rule.
	now := time.Now()
	resetRESTAccountingForTest(t, now)
	armAPIBudgetFloorsForTest(t, 800, 250)
	inner := &headerRoundTripper{h: coreRateLimitHeader(10, 7200, now.Add(44*time.Minute))}
	tr := &slowStartTransport{inner: restAccountingWrap(inner), state: newSlowStartState()}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://x/repos/o/r/issues", nil)
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if tr.state.cautious(time.Now()) {
		t.Fatal("a ledger outside the hive's own bucket must not be paced by the cold-start rule")
	}
}

// GET /app/installations/{id} is read once per InstallationInfoTTL by the
// cached probe, not on every dashboard build (#22866); ForgetInstallation
// makes the next probe read GitHub again.
func TestCachedInstallation_ReusesAnswerUntilForgotten(t *testing.T) {
	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":          2,
			"account":     map[string]any{"login": "hivecommons"},
			"permissions": map[string]any{"workflows": "write"},
		})
	}))
	defer server.Close()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	auth := &AppAuth{appID: 1, installationID: 2, key: key, logger: slog.New(slog.NewTextHandler(io.Discard, nil)), apiURL: server.URL}

	for range 5 {
		info, err := auth.CachedInstallation(context.Background(), InstallationInfoTTL)
		if err != nil {
			t.Fatalf("CachedInstallation: %v", err)
		}
		if !info.Granted("workflows", "write") {
			t.Fatalf("cached answer lost the grant: %+v", info)
		}
		// A caller mutating its copy must not change the cached answer.
		info.Permissions["workflows"] = "read"
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("installation reads = %d, want 1 within the TTL", n)
	}

	auth.ForgetInstallation()
	if _, err := auth.CachedInstallation(context.Background(), InstallationInfoTTL); err != nil {
		t.Fatal(err)
	}
	if n := reads.Load(); n != 2 {
		t.Fatalf("installation reads after ForgetInstallation = %d, want 2", n)
	}

	// An answer for another installation is never reused.
	auth.AdoptInstallationID(3)
	if _, err := auth.CachedInstallation(context.Background(), InstallationInfoTTL); err != nil {
		t.Fatal(err)
	}
	if n := reads.Load(); n != 3 {
		t.Fatalf("installation reads after adopting another installation = %d, want 3", n)
	}
	// An expired answer is read again.
	if _, err := auth.CachedInstallation(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	if n := reads.Load(); n != 4 {
		t.Fatalf("installation reads past maxAge = %d, want 4", n)
	}
}
