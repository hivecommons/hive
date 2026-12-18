package github

import (
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAPIBudgetModeHysteresisAndReset(t *testing.T) {
	now := time.Date(2026, 10, 8, 20, 0, 0, 0, time.UTC)
	resetRESTAccountingForTest(t, now)
	var log strings.Builder
	c := &Client{logger: slog.New(slog.NewTextHandler(&log, nil))}
	c.rateLimits.now = func() time.Time { return now }
	c.SetAPIBudgetThresholds(800, 250)
	reset := now.Add(time.Hour)
	observe := func(remaining int) APIBudgetMode {
		c.rateLimits.mu.Lock()
		if c.rateLimits.windows == nil {
			c.rateLimits.windows = map[string]rateLimitWindow{}
		}
		c.rateLimits.windows[githubCoreRateLimitResource] = rateLimitWindow{limit: 5000, remaining: remaining, reset: reset, observedAt: now}
		c.rateLimits.mu.Unlock()
		mode, _ := c.APIBudgetMode()
		return mode
	}
	if got := observe(900); got != APIBudgetNormal {
		t.Fatalf("mode at 900 = %v, want normal", got)
	}
	if got := observe(700); got != APIBudgetConserve {
		t.Fatalf("mode at 700 = %v, want conserve", got)
	}
	if got := observe(850); got != APIBudgetConserve {
		t.Fatalf("mode at 850 = %v, want conserve due hysteresis", got)
	}
	if got := observe(920); got != APIBudgetNormal {
		t.Fatalf("mode at 920 = %v, want normal after hysteresis", got)
	}
	if got := observe(200); got != APIBudgetCritical {
		t.Fatalf("mode at 200 = %v, want critical", got)
	}
	if got := observe(320); got != APIBudgetCritical {
		t.Fatalf("mode at 320 = %v, want critical due hysteresis", got)
	}
	now = reset.Add(time.Second)
	if got, snap := c.APIBudgetMode(); got != APIBudgetNormal || snap.Mode != "normal" {
		t.Fatalf("mode after reset = %v/%s, want normal", got, snap.Mode)
	}
	if count := strings.Count(log.String(), "github api budget mode changed"); count != 4 {
		t.Fatalf("transition log count = %d, want 4; log=%s", count, log.String())
	}
}

func TestAPIBudgetSnapshotCarriesSkippedSteps(t *testing.T) {
	c := &Client{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	c.RecordAPIBudgetSkippedSteps([]string{"review_threads"})
	_, snap := c.APIBudgetMode()
	if len(snap.SkippedSteps) != 1 || snap.SkippedSteps[0] != "review_threads" {
		t.Fatalf("skipped steps = %#v", snap.SkippedSteps)
	}
}

// Recent keeps each conserve and critical stretch after the mode has moved
// on, newest first, and lets go of finished ones after a day.
func TestAPIBudgetSnapshotKeepsRecentModeHistory(t *testing.T) {
	t0 := time.Date(2026, 10, 8, 20, 0, 0, 0, time.UTC)
	now := t0
	resetRESTAccountingForTest(t, now)
	c := &Client{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	c.rateLimits.now = func() time.Time { return now }
	c.SetAPIBudgetThresholds(800, 250)
	observe := func(at time.Duration, remaining int) APIBudgetSnapshot {
		now = t0.Add(at)
		c.rateLimits.mu.Lock()
		if c.rateLimits.windows == nil {
			c.rateLimits.windows = map[string]rateLimitWindow{}
		}
		c.rateLimits.windows[githubCoreRateLimitResource] = rateLimitWindow{limit: 5000, remaining: remaining, reset: now.Add(time.Hour), observedAt: now}
		c.rateLimits.mu.Unlock()
		_, snap := c.APIBudgetMode()
		return snap
	}
	if snap := observe(0, 900); snap.Recent != nil {
		t.Fatalf("recent before the budget ran low = %+v, want none", snap.Recent)
	}
	observe(time.Minute, 700)
	observe(2*time.Minute, 200)
	observe(3*time.Minute, 500)
	if snap := observe(4*time.Minute, 950); snap.Mode != "normal" || len(snap.Recent) != 3 {
		t.Fatalf("back to %s with recent %+v, want normal with three stretches", snap.Mode, snap.Recent)
	}
	observe(5*time.Minute, 700)
	snap := observe(6*time.Minute, 700)
	type span struct {
		mode               string
		entered, left      time.Duration // left < 0: still open
		duration, remained int
	}
	want := []span{
		{"conserve", 5 * time.Minute, -1, 60, 700},
		{"conserve", 3 * time.Minute, 4 * time.Minute, 60, 500},
		{"critical", 2 * time.Minute, 3 * time.Minute, 60, 200},
		{"conserve", time.Minute, 2 * time.Minute, 60, 700},
	}
	if len(snap.Recent) != len(want) {
		t.Fatalf("recent = %+v, want %d stretches", snap.Recent, len(want))
	}
	for i, w := range want {
		got := snap.Recent[i]
		open := w.left < 0
		if got.Mode != w.mode || !got.Entered.Equal(t0.Add(w.entered)) || got.DurationS != w.duration || got.Remaining != w.remained ||
			(open != (got.Left == nil)) || (!open && !got.Left.Equal(t0.Add(w.left))) {
			t.Fatalf("recent[%d] = %+v, want %+v", i, got, w)
		}
	}

	// A day after the last one closed, only the still-open stretch is left,
	// its duration still counting.
	snap = observe(24*time.Hour+4*time.Minute+time.Second, 700)
	if len(snap.Recent) != 1 || snap.Recent[0].Left != nil || snap.Recent[0].DurationS != int((24*time.Hour-time.Minute+time.Second)/time.Second) {
		t.Fatalf("recent a day later = %+v, want only the open conserve stretch", snap.Recent)
	}

	// At most apiBudgetModeHistoryMax stretches are kept, the newest.
	var s apiBudgetState
	for i := range apiBudgetModeHistoryMax + 5 {
		at := t0.Add(time.Duration(i) * time.Minute)
		s.history = append(s.history, apiBudgetModeStretch{mode: APIBudgetConserve, entered: at, left: at.Add(30 * time.Second), remaining: i})
	}
	s.pruneHistoryLocked(t0.Add(time.Hour))
	if len(s.history) != apiBudgetModeHistoryMax || s.history[0].remaining != 5 {
		t.Fatalf("kept %d stretches starting at %d, want %d starting at 5", len(s.history), s.history[0].remaining, apiBudgetModeHistoryMax)
	}
}

func TestAPIBudgetNilAndUnknownBucketDefaults(t *testing.T) {
	resetRESTAccountingForTest(t, time.Date(2026, 10, 8, 20, 30, 0, 0, time.UTC))
	var c *Client
	c.SetAPIBudgetThresholds(1, 1)
	c.RecordAPIBudgetSkippedSteps([]string{"x"})
	if mode, snap := c.APIBudgetMode(); mode != APIBudgetNormal || snap.Mode != "normal" {
		t.Fatalf("nil client mode = %v/%s", mode, snap.Mode)
	}
	live := &Client{}
	live.SetAPIBudgetThresholds(0, 0)
	if mode, snap := live.APIBudgetMode(); mode != APIBudgetNormal || snap.Mode != "normal" || snap.Limit != 0 {
		t.Fatalf("unknown bucket mode = %v snapshot=%+v", mode, snap)
	}
}

func TestAPIBudgetCriticalCanRelaxToConserve(t *testing.T) {
	now := time.Date(2026, 10, 8, 21, 0, 0, 0, time.UTC)
	resetRESTAccountingForTest(t, now)
	c := &Client{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	c.rateLimits.now = func() time.Time { return now }
	c.SetAPIBudgetThresholds(800, 250)
	set := func(remaining int) APIBudgetMode {
		c.rateLimits.mu.Lock()
		if c.rateLimits.windows == nil {
			c.rateLimits.windows = map[string]rateLimitWindow{}
		}
		c.rateLimits.windows[githubCoreRateLimitResource] = rateLimitWindow{limit: 5000, remaining: remaining, reset: now.Add(time.Hour), observedAt: now}
		c.rateLimits.mu.Unlock()
		mode, _ := c.APIBudgetMode()
		return mode
	}
	if got := set(100); got != APIBudgetCritical {
		t.Fatalf("mode at 100 = %v", got)
	}
	if got := set(400); got != APIBudgetConserve {
		t.Fatalf("mode at 400 = %v, want conserve", got)
	}
}

func TestAPIBudgetModeUsesResponseHeaders(t *testing.T) {
	now := time.Date(2026, 10, 12, 0, 20, 0, 0, time.UTC)
	trackerReset := now.Add(40 * time.Minute)
	cases := []struct {
		name          string
		header        bool
		remaining     string
		reset         time.Time
		wantMode      APIBudgetMode
		wantRemaining int
	}{
		{"lower remaining critical", true, "0", now.Add(20 * time.Minute), APIBudgetCritical, 0},
		{"lower remaining conserve later reset", true, "600", now.Add(60 * time.Minute), APIBudgetConserve, 600},
		{"higher remaining in the same window ignored", true, "4999", trackerReset, APIBudgetNormal, 4908},
		// The tracker's reading came from /rate_limit; the hive's own
		// responses say a different window is current, and they win.
		{"other window from responses replaces the rate_limit reading", true, "4999", now.Add(20 * time.Minute), APIBudgetNormal, 4999},
		{"past reset ignored", true, "0", now.Add(-time.Minute), APIBudgetNormal, 4908},
		{"no header snapshot", false, "", time.Time{}, APIBudgetNormal, 4908},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetRESTAccountingForTest(t, now)
			if tc.header {
				h := http.Header{}
				h.Set("X-RateLimit-Resource", githubCoreRateLimitResource)
				h.Set("X-RateLimit-Remaining", tc.remaining)
				h.Set("X-RateLimit-Reset", strconv.FormatInt(tc.reset.Unix(), 10))
				RecordRESTRequest("hive", http.MethodGet, "/repos/hivecommons/hive/issues", http.StatusOK, h)
			}
			c := &Client{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
			c.rateLimits.now = func() time.Time { return now }
			c.SetAPIBudgetThresholds(800, 250)
			c.rateLimits.mu.Lock()
			c.rateLimits.windows = map[string]rateLimitWindow{
				githubCoreRateLimitResource: {limit: 5000, remaining: 4908, reset: trackerReset, observedAt: now},
			}
			c.rateLimits.mu.Unlock()
			mode, snap := c.APIBudgetMode()
			if mode != tc.wantMode || snap.Remaining != tc.wantRemaining {
				t.Fatalf("mode/remaining = %v/%d, want %v/%d", mode, snap.Remaining, tc.wantMode, tc.wantRemaining)
			}
		})
	}
}
