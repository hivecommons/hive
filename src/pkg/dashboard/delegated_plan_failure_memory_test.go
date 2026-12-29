package dashboard

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#27823: a preview gather that outlives its requester's
// preview budget and then fails is not answered "still reading" forever. The
// failure is recorded per item and answers the asks that follow — with its
// real reason, and without repeating the failed reads — until its window (or
// a decision, or a later successful gather) ends it.

// The record carries the last gather's terminal failure to later asks inside
// its window; a decision and a successful read both end it.
func TestDelegatedPlanFailureRecordStandsWhileInWindow(t *testing.T) {
	var c delegatedPlanCache
	now := time.Date(2026, 12, 29, 0, 45, 0, 0, time.UTC)
	err := errors.New("reading o/r#8: boom")
	c.recordFailure("o/r", 8, err, 3, 2*time.Minute, now)
	if rec, ok := c.failure("o/r", 8, now.Add(time.Minute)); !ok || rec.err != err || rec.attempts != 3 {
		t.Fatalf("failure = %+v ok=%v, want the recorded failure with its attempts", rec, ok)
	}
	if _, ok := c.failure("o/r", 8, now.Add(2*time.Minute)); ok {
		t.Fatal("a record past its window must not answer")
	}
	if _, ok := c.failure("o/r", 8, now.Add(time.Second)); ok {
		t.Fatal("an expired record is pruned by the read, not revived")
	}
	if _, ok := c.failure("o/r", 9, now.Add(time.Second)); ok {
		t.Fatal("another item has no record")
	}
	// A decision drops it, and so does a later successful gather.
	c.recordFailure("o/r", 8, err, 3, 2*time.Minute, now)
	c.forget("o/r", 8)
	if _, ok := c.failure("o/r", 8, now.Add(time.Second)); ok {
		t.Fatal("a recorded decision must drop the item's failure record")
	}
	c.recordFailure("o/r", 8, err, 3, 2*time.Minute, now)
	key := delegatedPlanCacheKey("o/r", 8, "pr", false, delegatedDecisionRequest{Head: "h"})
	if !c.keep("o/r", 8, c.epoch("o/r", 8), key, "a", &delegatedDecisionPlan{Number: 8}, now.Add(time.Second)) {
		t.Fatal("the plan must be kept")
	}
	if _, ok := c.failure("o/r", 8, now.Add(2*time.Second)); ok {
		t.Fatal("a successful gather must drop the item's failure record")
	}
	// Nothing is recorded without an error or a window.
	c.recordFailure("o/r", 8, nil, 1, time.Minute, now)
	c.recordFailure("o/r", 8, err, 1, 0, now)
	if _, ok := c.failure("o/r", 8, now.Add(time.Second)); ok {
		t.Fatal("a nil error or an empty window must not be recorded")
	}
}

// A forge whose reads fail: the ask that starts the gather is answered
// "still reading" inside its budget, the gather then fails with nobody
// watching, and the next ask is told why — without reading the item again —
// until the record's window ends and a fresh gather runs.
func TestDelegatedPlanGatherFailureAnswersTheNextAsk(t *testing.T) {
	github.ResetRateLimitPacingForTest()
	t.Cleanup(github.ResetRateLimitPacingForTest)
	forge := &planLatencyForge{failAll: true}
	srv := newPlanLatencyServer(t, forge)
	srv.deps.Config.Decisions.Delegate.PreviewBudget = "60ms"
	// The board does not list item 77, so it cannot stand in: the reported
	// incident shape, where the only answer was "still reading".
	body := `{"type":"pr","reason":"needs-decision"}`

	first := postDelegatedPlan(t, srv, 77, "", body, planBoardHeaders(false))
	if first.Code != http.StatusFailedDependency {
		t.Fatalf("first preview code=%d body=%s", first.Code, first.Body.String())
	}
	var slow delegatedPlanFailure
	if err := json.Unmarshal(first.Body.Bytes(), &slow); err != nil {
		t.Fatal(err)
	}
	if slow.Reason != delegatedPlanReasonSlow || !slow.Retryable {
		t.Fatalf("first failure = %+v, want the slow answer inside the budget", slow)
	}
	waitPlanFlights(t, srv)
	calls := forge.calls.Load()
	if calls == 0 {
		t.Fatal("the gather must have read (and failed) the item")
	}

	// The gather failed after the request left: the next ask gets its
	// reason, and the item is not read again for it.
	second := postDelegatedPlan(t, srv, 77, "", body, planBoardHeaders(false))
	if second.Code != http.StatusFailedDependency {
		t.Fatalf("second preview code=%d body=%s", second.Code, second.Body.String())
	}
	var failure delegatedPlanFailure
	if err := json.Unmarshal(second.Body.Bytes(), &failure); err != nil {
		t.Fatal(err)
	}
	if failure.Reason != delegatedPlanReasonGitHub || !failure.Retryable || !strings.Contains(failure.Error, "testorg/testrepo#77") {
		t.Fatalf("remembered failure = %+v, want the gather's classified reason", failure)
	}
	if failure.Attempts != 1+delegatedPlanRetries {
		t.Fatalf("remembered failure attempts = %d, want the gather's %d", failure.Attempts, 1+delegatedPlanRetries)
	}
	if planTiming(t, second) != delegatedPlanCacheRemembered {
		t.Fatalf("Server-Timing = %q, want %q", second.Header().Get("Server-Timing"), delegatedPlanCacheRemembered)
	}
	if got := forge.calls.Load(); got != calls {
		t.Fatalf("the remembered failure re-read the item: %d more forge call(s)", got-calls)
	}

	// Past the record's window a fresh gather runs again.
	agePlanCache(srv, delegatedPlanFailureMemory)
	third := postDelegatedPlan(t, srv, 77, "", body, planBoardHeaders(false))
	if third.Code != http.StatusFailedDependency {
		t.Fatalf("third preview code=%d body=%s", third.Code, third.Body.String())
	}
	var again delegatedPlanFailure
	if err := json.Unmarshal(third.Body.Bytes(), &again); err != nil {
		t.Fatal(err)
	}
	if again.Reason != delegatedPlanReasonSlow || planTiming(t, third) != delegatedPlanCacheSlow {
		t.Fatalf("third failure = %+v timing=%q, want a fresh gather answered slow inside the budget", again, third.Header().Get("Server-Timing"))
	}
	if forge.calls.Load() == calls {
		t.Fatal("a fresh gather must read the item again")
	}
	waitPlanFlights(t, srv)
}

// A quota refusal is remembered for its own named wait: the asks that arrive
// before it lifts are answered with the wait, not with a fresh gather that
// cannot read anything either.
func TestDelegatedPlanQuotaFailureIsRememberedForItsWait(t *testing.T) {
	reset := time.Now().Add(21 * time.Minute).Truncate(time.Second)
	srv := newPlanLatencyServer(t, &planLatencyForge{})
	rateLimitPlanServer(t, srv, reset)

	// A prefetch keeps the failure (the board never answers a prefetch).
	first := postDelegatedPlan(t, srv, 8, "", planLatencyBody, planBoardHeaders(true))
	if first.Code != http.StatusTooManyRequests || !strings.Contains(first.Body.String(), "resets at ") {
		t.Fatalf("first preview code=%d body=%s, want 429 with the reset time", first.Code, first.Body.String())
	}
	waitPlanFlights(t, srv)

	second := postDelegatedPlan(t, srv, 8, "", planLatencyBody, planBoardHeaders(true))
	if second.Code != http.StatusTooManyRequests || !strings.Contains(second.Body.String(), "resets at ") {
		t.Fatalf("second preview code=%d body=%s, want the remembered 429 with the reset time", second.Code, second.Body.String())
	}
	if planTiming(t, second) != delegatedPlanCacheRemembered {
		t.Fatalf("Server-Timing = %q, want the remembered failure to answer", second.Header().Get("Server-Timing"))
	}
	if got := second.Header().Get("Retry-After"); got == "" {
		t.Fatal("the remembered quota failure must still name its wait")
	}

	// A click (not a prefetch) on an item the board lists is still answered
	// from the board while the refusal stands, exactly as a request that
	// waited for the failed gather would have been.
	click := postDelegatedPlan(t, srv, 8, "", planLatencyBody, planBoardHeaders(false))
	plan := decodeDelegatedPlan(t, click)
	if plan.Source != delegatedPlanSourceBoard || planTiming(t, click) != delegatedPlanCacheBoard {
		t.Fatalf("click source=%q timing=%q, want the board to stand in", plan.Source, click.Header().Get("Server-Timing"))
	}
	if !strings.Contains(plan.Unchecked, "rate limit") || !strings.Contains(plan.Unchecked, "resets at ") {
		t.Fatalf("Unchecked = %q, want the remembered refusal's cause", plan.Unchecked)
	}
}
