package github

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

// apiBudgetProjectionCall records one charged core call at the store's
// current time with an X-RateLimit-Limit of limit (none when 0).
func apiBudgetProjectionCall(record func(caller, method, path string, status int, h http.Header), caller string, limit int) {
	h := http.Header{}
	if limit > 0 {
		h.Set("X-RateLimit-Limit", strconv.Itoa(limit))
		h.Set("X-RateLimit-Remaining", "2000")
		h.Set("X-RateLimit-Reset", strconv.FormatInt(apiBudgetPacingT0.Add(time.Hour).Unix(), 10))
		h.Set("X-RateLimit-Resource", "core")
	}
	record(caller, http.MethodGet, "/repos/acme/widgets/pulls", http.StatusOK, h)
}

func apiBudgetProjectionTime(t *testing.T, what string, got *time.Time, want time.Time) {
	t.Helper()
	if got == nil || !got.Equal(want) {
		t.Fatalf("%s = %v, want %v", what, got, want)
	}
}

// The projection counts every charged core call on the hive's own bucket,
// agents going through the proxy included, which the pacing rate leaves out.
// Calls billed elsewhere are left out of both.
func TestAPIBudgetProjectionCountsAgentCallsAndLeavesOtherBucketsOut(t *testing.T) {
	now := apiBudgetPacingT0
	advance := resetRESTAccountingForTest(t, now)
	appJWT := restAccountingWrapAppJWT(roundTripFunc(func(*http.Request) (*http.Response, error) {
		h := http.Header{}
		h.Set("X-RateLimit-Limit", "5000")
		return &http.Response{StatusCode: http.StatusCreated, Header: h, Body: http.NoBody}, nil
	}))
	// Ten minutes: the hive 60 a minute, an agent through the proxy with the
	// installation token 30 a minute and one with the injected credential 6.
	for i := range 600 {
		advance(now.Add(time.Duration(i) * time.Second))
		apiBudgetProjectionCall(RecordRESTRequest, "hive:eval_cycle", 7000)
		if i%2 == 0 {
			apiBudgetProjectionCall(RecordRESTRequest, "agent:scanner", 7000)
		}
		if i%10 == 0 {
			apiBudgetProjectionCall(RecordInjectedRESTRequest, "agent:worker", 0)
			// None of these spend the hive's bucket.
			apiBudgetProjectionCall(RecordRESTRequest, reviewerRESTCallerPrefix+"acme", 15000)
			apiBudgetProjectionCall(RecordRESTRequest, "agent:anonymous", unauthenticatedCoreRateLimit)
			apiBudgetProjectionCall(RecordRESTRequest, "agent:own-token", 5000)
			req := httptest.NewRequest(http.MethodPost, "https://api.github.com/app/installations/1/access_tokens", nil)
			if _, err := appJWT.RoundTrip(req); err != nil {
				t.Fatal(err)
			}
			apiBudgetPacingRecord("hive:metrics_collector", "/search/issues", http.StatusOK, 29, now.Add(time.Hour), "search")
			// Nor do a 304 or GET /rate_limit.
			apiBudgetPacingRecord("hive:eval_cycle", "/repos/acme/widgets/issues", http.StatusNotModified, 2000, now.Add(time.Hour), "core")
			apiBudgetPacingRecord("agent:scanner", "/rate_limit", http.StatusOK, 2000, now.Add(time.Hour), "")
		}
	}
	at := now.Add(10 * time.Minute)
	advance(at)

	c := &Client{}
	c.rateLimits.now = func() time.Time { return at }
	c.SetAPIBudgetThresholds(800, 250)
	core := RateLimitEntry{Limit: 7000, Remaining: 2000, Reset: at.Add(30 * time.Minute)}
	p, reason := c.apiBudgetProjection(core)
	if p == nil || reason != "" {
		t.Fatalf("projection = %v reason = %q", p, reason)
	}
	// 600 + 300 + 60 calls over ten minutes.
	if p.BurnPerMin != 96 || p.BurnSpanS != 600 || p.Basis == "" {
		t.Fatalf("burn = %v over %ds (%q), want 96 a minute over 600s", p.BurnPerMin, p.BurnSpanS, p.Basis)
	}
	if p.CallsToConserve != 1200 || p.CallsToCritical != 1750 {
		t.Fatalf("calls to conserve/critical = %d/%d, want 1200/1750", p.CallsToConserve, p.CallsToCritical)
	}
	// 1200/96 min is 750s, 1750/96 is 1093.75s and 2000/96 is 1250s.
	apiBudgetProjectionTime(t, "conserve_at", p.ConserveAt, at.Add(12*time.Minute+30*time.Second))
	apiBudgetProjectionTime(t, "critical_at", p.CriticalAt, at.Add(18*time.Minute+14*time.Second))
	apiBudgetProjectionTime(t, "exhausted_at", p.ExhaustedAt, at.Add(20*time.Minute+50*time.Second))
	if p.LastsUntilReset {
		t.Fatal("a budget that runs out before the reset was reported as lasting")
	}
	want := []APIBudgetBurner{{"hive:eval_cycle", 60}, {"agent:scanner", 30}, {"agent:worker", 6}}
	if len(p.TopBurners) != len(want) {
		t.Fatalf("top burners = %+v, want %+v", p.TopBurners, want)
	}
	for i := range want {
		if p.TopBurners[i] != want[i] {
			t.Fatalf("top burners = %+v, want %+v", p.TopBurners, want)
		}
	}
}

// A threshold reached only after the reset, or already crossed, has no time;
// the budget lasts when no threshold is reached before the reset.
func TestAPIBudgetProjectionTimesOnlyBeforeTheReset(t *testing.T) {
	now := apiBudgetPacingT0
	burn := func(perMin int) apiBudgetBurn {
		b := apiBudgetBurn{calls: perMin * 10, span: 10 * time.Minute, byCaller: map[string]int{}}
		if perMin > 0 {
			b.byCaller["hive:eval_cycle"] = perMin * 10
		}
		return b
	}
	reset := now.Add(30 * time.Minute)

	// 4200 calls to conserve at 96 a minute is 43.75 minutes: after the reset.
	p, _ := apiBudgetProjectionFor(RateLimitEntry{Limit: 7000, Remaining: 5000, Reset: reset}, 800, 250, now, burn(96), true)
	if p.ConserveAt != nil || p.CriticalAt != nil || p.ExhaustedAt != nil || !p.LastsUntilReset || p.CallsToConserve != 4200 {
		t.Fatalf("projection = %+v, want no times and lasts_until_reset", p)
	}

	// Already below the reserve: no conserve time, critical in 25 minutes,
	// zero only after the reset.
	p, _ = apiBudgetProjectionFor(RateLimitEntry{Limit: 7000, Remaining: 500, Reset: reset}, 800, 250, now, burn(10), true)
	if p.CallsToConserve != 0 || p.ConserveAt != nil || p.ExhaustedAt != nil || p.LastsUntilReset {
		t.Fatalf("projection = %+v", p)
	}
	apiBudgetProjectionTime(t, "critical_at", p.CriticalAt, now.Add(25*time.Minute))

	// Nothing spent: no times, and what is left lasts.
	p, _ = apiBudgetProjectionFor(RateLimitEntry{Limit: 7000, Remaining: 500, Reset: reset}, 800, 250, now, burn(0), true)
	if p.BurnPerMin != 0 || p.CriticalAt != nil || !p.LastsUntilReset || len(p.TopBurners) != 0 {
		t.Fatalf("idle projection = %+v", p)
	}
	// Nothing left does not last.
	p, _ = apiBudgetProjectionFor(RateLimitEntry{Limit: 7000, Remaining: 0, Reset: reset}, 800, 250, now, burn(0), true)
	if p.LastsUntilReset || p.CallsToCritical != 0 {
		t.Fatalf("exhausted projection = %+v", p)
	}
}

func TestAPIBudgetProjectionIsNullWithAReason(t *testing.T) {
	now := apiBudgetPacingT0
	burn := apiBudgetBurn{calls: 100, span: 10 * time.Minute}
	for _, tc := range []struct {
		name    string
		core    RateLimitEntry
		hasBurn bool
		want    string
	}{
		{"no reading", RateLimitEntry{}, true, apiBudgetProjectionNoReading},
		{"reset passed", RateLimitEntry{Limit: 7000, Remaining: 10, Reset: now}, true, apiBudgetProjectionReset},
		{"no history", RateLimitEntry{Limit: 7000, Remaining: 10, Reset: now.Add(time.Hour)}, false, apiBudgetProjectionNoHistory},
	} {
		if p, reason := apiBudgetProjectionFor(tc.core, 800, 250, now, burn, tc.hasBurn); p != nil || reason != tc.want {
			t.Errorf("%s: projection = %+v reason = %q, want nil and %q", tc.name, p, reason, tc.want)
		}
	}

	// Four minutes of calls is not enough history.
	advance := resetRESTAccountingForTest(t, now)
	apiBudgetProjectionCall(RecordRESTRequest, "hive:eval_cycle", 7000)
	at := now.Add(4 * time.Minute)
	advance(at)
	c := &Client{}
	c.rateLimits.now = func() time.Time { return at }
	if p, reason := c.apiBudgetProjection(RateLimitEntry{Limit: 7000, Remaining: 6000, Reset: at.Add(time.Hour)}); p != nil || reason != apiBudgetProjectionNoHistory {
		t.Fatalf("projection = %+v reason = %q", p, reason)
	}
}

// top_burners lists the five biggest callers, ties by name.
func TestAPIBudgetProjectionTopBurnersAreCut(t *testing.T) {
	burn := apiBudgetBurn{calls: 0, span: 10 * time.Minute, byCaller: map[string]int{}}
	for i, caller := range []string{"a", "b", "c", "d", "e", "f", "g"} {
		burn.byCaller[caller] = 10 * (i % 3)
		burn.calls += 10 * (i % 3)
	}
	got := burn.top(apiBudgetProjectionTopBurners)
	want := []APIBudgetBurner{{"c", 2}, {"f", 2}, {"b", 1}, {"e", 1}, {"a", 0}}
	if len(got) != len(want) {
		t.Fatalf("top = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("top = %+v, want %+v", got, want)
		}
	}
}
