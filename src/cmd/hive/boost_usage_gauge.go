package main

import (
	"time"

	"github.com/hivecommons/hive/pkg/governor"
	"github.com/hivecommons/hive/pkg/rotation"
)

// boostUsageGauge is the governor's stand-in for the token budget when
// governor.budget.total_tokens is 0: the percent of subscription plan usage
// consumed, from whichever provider-headroom reporter this hive runs. It
// reports false when no provider has a reading.
func (b *boot) boostUsageGauge() (float64, bool) {
	reporter := b.headroomReporter()
	if reporter == nil {
		return 0, false
	}
	return usageGaugeFromHeadroom(reporter.HeadroomResponse())
}

// headroomReporter is whichever provider-headroom reporter this hive runs, or
// nil.
func (b *boot) headroomReporter() rotation.HeadroomReporter {
	switch {
	case b.rotationMgr != nil:
		return b.rotationMgr
	case b.quotaReadingPublisher != nil:
		return b.quotaReadingPublisher
	}
	return nil
}

// paceUsageGauge is the subscription window the budget pace is measured
// against when governor.budget.total_tokens is 0.
func (b *boot) paceUsageGauge(now time.Time) (governor.PaceGaugeReading, bool) {
	reporter := b.headroomReporter()
	if reporter == nil {
		return governor.PaceGaugeReading{}, false
	}
	w, ok := reporter.HeadroomResponse().PaceWindow(now)
	if !ok {
		return governor.PaceGaugeReading{}, false
	}
	return governor.PaceGaugeReading{
		PctUsed:     float64(w.PercentUsed),
		WindowStart: w.ResetAt.Add(-time.Duration(w.DurationMins) * time.Minute),
		WindowEnd:   w.ResetAt,
	}, true
}

// usageGaugeFromHeadroom reads the most-used provider: the usage gauge shows
// one row per provider and the boost ends when the tightest plan is spent.
func usageGaugeFromHeadroom(resp rotation.HeadroomResponse) (float64, bool) {
	remaining := lowestProviderHeadroom(resp)
	if remaining < 0 {
		return 0, false
	}
	return 100 - remaining, true
}
