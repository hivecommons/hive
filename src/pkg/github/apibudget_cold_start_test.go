package github

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// The cold-start rule compares what is left above the reserve with the
// window's share. The share has to leave the reserve out too: a hive that
// spent nothing at all is not behind. Observed 2026-12-29 on the hivecommons
// hive (v6): a restart 192 s into the window, with 14339 of 15000 calls left,
// was paced, and no relay got any work for nine minutes.
func TestColdStartPaceIgnoresTheReserveNobodySpends(t *testing.T) {
	now := time.Date(2026, 12, 29, 0, 55, 32, 0, time.UTC)
	const reserve = 800
	for _, c := range []struct {
		name             string
		remaining, limit int
		toReset          time.Duration
		want             bool
	}{
		{"nothing spent yet", 15000, 15000, 59 * time.Minute, false},
		{"661 of 15000 spent after 192 s", 14339, 15000, 3408 * time.Second, false},
		{"exactly the share", reserve + 3200, 7200, 30 * time.Minute, false},
		{"one call below the share", reserve + 3199, 7200, 30 * time.Minute, true},
		{"far behind", 7000, 15000, 50 * time.Minute, true},
		{"the reserve is the whole limit and is touched", 799, 800, 50 * time.Minute, true},
	} {
		ev := RateLimitEntry{Limit: c.limit, Remaining: c.remaining, Reset: now.Add(c.toReset)}
		if _, got := coldStartPaceUntil(ev, reserve, now, 10*time.Minute); got != c.want {
			t.Errorf("%s: pace = %v, want %v", c.name, got, c.want)
		}
	}
}

// The cold start is spaced so that the calls left last until the reset, not as
// slowly as after a refusal. Observed 2026-12-29 on the hivecommons hive (v6):
// 8749 of 15000 calls left 2401 s before the reset were spent at about 24 a
// minute, and the first listing took more than a quarter of an hour
// (hivecommons/hive#28250).
func TestColdStartGapFollowsTheBudget(t *testing.T) {
	now := time.Date(2026, 12, 29, 19, 12, 38, 0, time.UTC)
	const reserve = 800
	for _, c := range []struct {
		name      string
		remaining int
		toReset   time.Duration
		want      time.Duration
	}{
		{"the observed start", 8749, 2401 * time.Second, 2401 * time.Second / 7949},
		{"little left", reserve + 1200, 20 * time.Minute, time.Second},
		{"hardly anything left", reserve + 10, 20 * time.Minute, slowStartGap},
		{"nothing above the reserve", reserve, 20 * time.Minute, slowStartGap},
		{"plenty left is still no burst", 14000, time.Minute, coldStartGapMin},
		{"the reset has passed", 8749, -time.Second, slowStartGap},
	} {
		ev := RateLimitEntry{Limit: 15000, Remaining: c.remaining, Reset: now.Add(c.toReset)}
		if got := coldStartGap(ev, reserve, now, slowStartGap); got != c.want {
			t.Errorf("%s: gap = %v, want %v", c.name, got, c.want)
		}
	}
}

// A refusal during the cold start brings back the full spacing for the rest of
// the window, also when its own window would end sooner.
func TestARefusalEndsTheColdStartSpacing(t *testing.T) {
	st := pacedState(2*time.Second, time.Millisecond)
	st.cautiousUntil, st.cautionKind, st.coldStartGap = time.Now().Add(time.Hour), pacingReasonColdStart, 300*time.Millisecond
	if h := st.health(time.Now()); h.GapMs != 300 {
		t.Fatalf("cold-start gap = %d ms, want 300", h.GapMs)
	}
	inner := &limitRoundTripper{refuse: 1, h: http.Header{"Retry-After": {"1"}}}
	pacedGet(t, &slowStartTransport{inner: inner, state: st})
	if h := st.health(time.Now()); h.Reason != "secondary" || h.GapMs != 2000 || time.Until(h.CautionUntil) < 50*time.Minute {
		t.Fatalf("health after a refusal = %+v, want the full gap until the window ends", h)
	}
}

// A webhook's re-read of one item goes to GitHub during the cold start, which
// refused nothing.
func TestColdStartLetsAWebhookReadAnItem(t *testing.T) {
	resetRESTAccountingForTest(t, time.Date(2026, 12, 29, 19, 12, 38, 0, time.UTC))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"number":42,"state":"open","title":"x","head":{"sha":"abc"}}`))
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv, "org", []string{"repo"})
	t.Cleanup(ResetRateLimitPacingForTest)
	engage := func(kind string) {
		sharedSlowStartState.mu.Lock()
		sharedSlowStartState.cautiousUntil, sharedSlowStartState.cautionKind = time.Now().Add(time.Hour), kind
		sharedSlowStartState.mu.Unlock()
	}
	engage(pacingReasonColdStart)
	if snap, err := c.FetchWebhookItemSnapshot(context.Background(), "repo", 42, true); err != nil || snap.Title != "x" {
		t.Fatalf("snapshot = %+v, err = %v, want the item", snap, err)
	}
	engage("secondary")
	if _, err := c.FetchWebhookItemSnapshot(context.Background(), "repo", 42, true); !errors.Is(err, ErrRateLimitCaution) {
		t.Fatalf("err after a refusal = %v, want ErrRateLimitCaution", err)
	}
}
