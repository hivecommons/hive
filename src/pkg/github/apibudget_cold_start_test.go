package github

import (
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
