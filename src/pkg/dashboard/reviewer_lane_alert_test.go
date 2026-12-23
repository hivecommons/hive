package dashboard

import (
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/review/autoscale"
)

// reviewerLaneTestServer builds a server whose dispatch cache answers state
// without touching the file, with the banner's clock pinned to now.
func reviewerLaneTestServer(t *testing.T, now time.Time, cfg *config.Config, state review.DispatchState, loadErr error) *Server {
	t.Helper()
	s := NewServer(0, slog.Default())
	s.deps = &Dependencies{Config: cfg}
	s.cardDispatch.load = func() (review.DispatchState, time.Time, error) {
		return state, now, loadErr
	}
	prev := reviewerLaneAlertNow
	reviewerLaneAlertNow = func() time.Time { return now }
	t.Cleanup(func() { reviewerLaneAlertNow = prev })
	return s
}

func reviewerLaneTestConfig(replicas int) *config.Config {
	return &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{
		Agents: map[string]config.AgentConfig{
			"reviewer": {ID: "reviewer", Enabled: true, Role: "reviewer", Replicas: replicas, ReplicaCount: replicas},
		},
	}}
}

// starvedReviewerWaitsFixture is two heads the planner left waiting for a
// free reviewer past the starvation threshold, the eldest for 45 minutes.
func starvedReviewerWaitsFixture(now time.Time) []review.ReviewWaitRecord {
	return []review.ReviewWaitRecord{
		{Repo: "acme/widget", Number: 8149, HeadSHA: "a", Reason: review.ReviewWaitNoFreeReviewer, Cycles: 3, FirstAt: now.Add(-20 * time.Minute), LastAt: now},
		{Repo: "acme/widget", Number: 26355, HeadSHA: "b", Reason: review.ReviewWaitNoFreeReviewer, Cycles: 5, FirstAt: now.Add(-45 * time.Minute), LastAt: now},
	}
}

// A fixed single-reviewer lane with starved heads raises the banner and
// names both remedies: the static pool and the autoscaler (hivecommons/hive
// #26493 — the reporting operator had to file a bug to learn these existed).
func TestReviewerLaneAlertFixedPoolNamesRemedy(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	s := reviewerLaneTestServer(t, now, reviewerLaneTestConfig(1),
		review.DispatchState{Waits: starvedReviewerWaitsFixture(now)}, nil)

	s.reconcileReviewerLaneAlert()
	a := systemAlertByID(s, reviewerLaneWaitingAlertID)
	if a == nil || a.Severity != reviewerLaneAlertSeverity {
		t.Fatalf("banner = %+v", a)
	}
	for _, want := range []string{
		"2 PRs have waited up to 45m0s for a free reviewer",
		"fixed pool of 1 replica of 'reviewer'",
		"review.reviewers.autoscale is off",
		"agents.reviewer.replicas",
		"review.reviewers.autoscale",
	} {
		if !strings.Contains(a.Message, want) {
			t.Errorf("message missing %q: %s", want, a.Message)
		}
	}
}

// Only the lane-capacity wait counts, and only once the planner itself calls
// the head starved: a parallel-slot wait or a single busy cycle raises
// nothing.
func TestReviewerLaneAlertIgnoresOtherWaitsAndUnstarvedCycles(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	state := review.DispatchState{Waits: []review.ReviewWaitRecord{
		{Repo: "acme/widget", Number: 1, Reason: review.ReviewWaitNoParallelSlot, Cycles: 9, FirstAt: now.Add(-2 * time.Hour)},
		{Repo: "acme/widget", Number: 2, Reason: review.ReviewWaitNoFreeReviewer, Cycles: review.ReviewWaitStarvationCycles - 1, FirstAt: now.Add(-10 * time.Minute)},
	}}
	s := reviewerLaneTestServer(t, now, reviewerLaneTestConfig(1), state, nil)

	s.reconcileReviewerLaneAlert()
	if a := systemAlertByID(s, reviewerLaneWaitingAlertID); a != nil {
		t.Fatalf("banner raised for non-lane waits: %+v", a)
	}
}

// The banner is level-triggered: it clears once the queue drains.
func TestReviewerLaneAlertClearsWhenWaitsDrain(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	s := reviewerLaneTestServer(t, now, reviewerLaneTestConfig(1),
		review.DispatchState{Waits: starvedReviewerWaitsFixture(now)}, nil)

	s.reconcileReviewerLaneAlert()
	if a := systemAlertByID(s, reviewerLaneWaitingAlertID); a == nil {
		t.Fatal("banner not raised with starved waits")
	}
	// The reviewers caught up: swap the cached state for a quiet one and
	// reconcile again (within the cache TTL, so the cache answers as-is).
	s.cardDispatchMu.Lock()
	s.cardDispatch.state = review.DispatchState{}
	s.cardDispatch.loaded = true
	s.cardDispatchMu.Unlock()

	s.reconcileReviewerLaneAlert()
	if a := systemAlertByID(s, reviewerLaneWaitingAlertID); a != nil {
		t.Fatalf("banner not cleared: %+v", a)
	}
}

// A lane the autoscaler can still grow answers the backlog itself; the
// banner would only repeat what the autoscaler's decision log already says.
func TestReviewerLaneAlertQuietWhileAutoscaleCanGrow(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	s := reviewerLaneTestServer(t, now, reviewerLaneTestConfig(1),
		review.DispatchState{Waits: starvedReviewerWaitsFixture(now)}, nil)
	s.deps.ReviewerAutoscaleStatus = func() autoscale.Status {
		return autoscale.Status{Enabled: true, Min: 1, Max: 4, Current: 2, Target: 3}
	}

	s.reconcileReviewerLaneAlert()
	if a := systemAlertByID(s, reviewerLaneWaitingAlertID); a != nil {
		t.Fatalf("banner raised while the lane can grow: %+v", a)
	}
}

// A lane already at its autoscale max cannot grow: the banner says so and
// names the max knob.
func TestReviewerLaneAlertAtAutoscaleMaxNamesMax(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	s := reviewerLaneTestServer(t, now, reviewerLaneTestConfig(1),
		review.DispatchState{Waits: starvedReviewerWaitsFixture(now)}, nil)
	s.deps.ReviewerAutoscaleStatus = func() autoscale.Status {
		return autoscale.Status{Enabled: true, Min: 1, Max: 4, Current: 4, Target: 4}
	}

	s.reconcileReviewerLaneAlert()
	a := systemAlertByID(s, reviewerLaneWaitingAlertID)
	if a == nil {
		t.Fatal("banner not raised at autoscale max")
	}
	for _, want := range []string{
		"at its autoscale max (4 replicas of 4 replicas)",
		"review.reviewers.autoscale.max",
	} {
		if !strings.Contains(a.Message, want) {
			t.Errorf("message missing %q: %s", want, a.Message)
		}
	}
}

// No dispatch state to read (the sweep has not written one yet) says nothing
// about the lane; an unreadable state must not raise a banner.
func TestReviewerLaneAlertQuietWithoutDispatchState(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	s := reviewerLaneTestServer(t, now, reviewerLaneTestConfig(1), review.DispatchState{}, errors.New("state file unreadable"))

	s.reconcileReviewerLaneAlert()
	if a := systemAlertByID(s, reviewerLaneWaitingAlertID); a != nil {
		t.Fatalf("banner raised without dispatch state: %+v", a)
	}
}

// A frozen dispatch state (planner stopped) keeps its wait records; the
// banner ignores records whose LastAt is stale instead of staying raised.
func TestReviewerLaneAlertIgnoresStaleWaitRecords(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	waits := starvedReviewerWaitsFixture(now)
	for i := range waits {
		waits[i].LastAt = now.Add(-reviewerLaneWaitStaleAfter - time.Minute)
	}
	s := reviewerLaneTestServer(t, now, reviewerLaneTestConfig(1), review.DispatchState{Waits: waits}, nil)

	s.reconcileReviewerLaneAlert()
	if a := systemAlertByID(s, reviewerLaneWaitingAlertID); a != nil {
		t.Fatalf("banner raised from stale wait records: %+v", a)
	}
}

// Autoscale enabled with an unset (zero) max is not "at max": the banner
// must not claim "N of 0 replicas".
func TestReviewerLaneAlertAutoscaleZeroMaxFallsBackToFixedPool(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	s := reviewerLaneTestServer(t, now, reviewerLaneTestConfig(1),
		review.DispatchState{Waits: starvedReviewerWaitsFixture(now)}, nil)
	s.deps.ReviewerAutoscaleStatus = func() autoscale.Status {
		return autoscale.Status{Enabled: true, Max: 0, Current: 1}
	}

	s.reconcileReviewerLaneAlert()
	a := systemAlertByID(s, reviewerLaneWaitingAlertID)
	if a == nil {
		t.Fatal("banner not raised")
	}
	if strings.Contains(a.Message, "of 0 replicas") || !strings.Contains(a.Message, "fixed pool") {
		t.Errorf("unexpected message: %s", a.Message)
	}
}
