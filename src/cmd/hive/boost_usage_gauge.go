package main

import (
	"github.com/hivecommons/hive/pkg/rotation"
)

// boostUsageGauge is the governor's stand-in for the token budget when
// governor.budget.total_tokens is 0: the percent of subscription plan usage
// consumed, from whichever provider-headroom reporter this hive runs. It
// reports false when no provider has a reading.
func (b *boot) boostUsageGauge() (float64, bool) {
	var reporter rotation.HeadroomReporter
	switch {
	case b.rotationMgr != nil:
		reporter = b.rotationMgr
	case b.quotaReadingPublisher != nil:
		reporter = b.quotaReadingPublisher
	default:
		return 0, false
	}
	return usageGaugeFromHeadroom(reporter.HeadroomResponse())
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
