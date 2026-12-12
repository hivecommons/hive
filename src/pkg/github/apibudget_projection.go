package github

import (
	"fmt"
	"math"
	"sort"
	"time"
)

// The API budget projection (#23151) answers "when does the hive run out at
// its current pace": the charged core calls per minute over the last
// apiBudgetPacingBurnSpan, from every caller that spends the hive's own core
// bucket (agents going through the proxy included), carried forward from
// core.remaining to the conserve and critical thresholds and to zero.
//
// It reads only the in-memory REST accounting, so it costs no GitHub call
// and is computed whether or not governor.api_budget_pacing is on. Pacing
// keeps its own narrower rate (chargedBurn), which leaves agent calls out
// because pacing can only slow the hive's own loop.
const (
	// apiBudgetProjectionTopBurners is how many callers top_burners lists.
	apiBudgetProjectionTopBurners = 5

	apiBudgetProjectionBasis = "charged core calls from every caller on the hive's own bucket, agent:* proxy calls included; search, GraphQL, the reviewer App and the unauthenticated bucket left out"

	apiBudgetProjectionNoReading = "no GitHub rate-limit reading yet"
	apiBudgetProjectionReset     = "the rate-limit window has reset; waiting for a reading from the new one"
)

// apiBudgetProjectionNoHistory says why there is no burn rate yet.
var apiBudgetProjectionNoHistory = fmt.Sprintf("not enough GitHub call history yet: a burn rate needs %d min of recorded calls",
	int(apiBudgetPacingMinHistory/time.Minute))

// APIBudgetProjection is the core budget carried forward at the measured burn.
type APIBudgetProjection struct {
	// BurnPerMin is the charged core calls per minute over BurnSpanS.
	BurnPerMin float64 `json:"burn_per_min"`
	// BurnSpanS is the span the rate covers: apiBudgetPacingBurnSpan, or the
	// recorded history when that is shorter.
	BurnSpanS int `json:"burn_span_s"`
	// Basis says in words which calls the rate counts.
	Basis string `json:"basis"`
	// CallsToConserve and CallsToCritical are the calls left before
	// core.remaining falls below github.api_reserve and github.api_critical;
	// 0 once it already has.
	CallsToConserve int `json:"calls_to_conserve"`
	CallsToCritical int `json:"calls_to_critical"`
	// ConserveAt, CriticalAt and ExhaustedAt are when the burn reaches the
	// reserve, the critical floor and zero. Each is null when that threshold
	// is already crossed, when nothing is being spent, or when it would be
	// reached only at or after core.reset.
	ConserveAt  *time.Time `json:"conserve_at"`
	CriticalAt  *time.Time `json:"critical_at"`
	ExhaustedAt *time.Time `json:"exhausted_at"`
	// LastsUntilReset is true when calls are left and the burn reaches no
	// further threshold before core.reset.
	LastsUntilReset bool `json:"lasts_until_reset"`
	// TopBurners are the callers spending the most over BurnSpanS.
	TopBurners []APIBudgetBurner `json:"top_burners"`
}

// APIBudgetBurner is one caller's share of the projected burn.
type APIBudgetBurner struct {
	Caller string  `json:"caller"`
	PerMin float64 `json:"per_min"`
}

// apiBudgetBurn is the measured rate behind a projection.
type apiBudgetBurn struct {
	calls int
	span  time.Duration
	// byCaller is each caller's charged calls over span.
	byCaller map[string]int
}

func (b apiBudgetBurn) perMin() float64 {
	if b.span <= 0 {
		return 0
	}
	return float64(b.calls) / b.span.Minutes()
}

// top returns the n callers with the most calls, ties by name.
func (b apiBudgetBurn) top(n int) []APIBudgetBurner {
	out := make([]APIBudgetBurner, 0, len(b.byCaller))
	for caller, calls := range b.byCaller {
		out = append(out, APIBudgetBurner{Caller: caller, PerMin: apiBudgetPacingRound(float64(calls) / b.span.Minutes())})
	}
	sort.Slice(out, func(i, j int) bool {
		if b.byCaller[out[i].Caller] != b.byCaller[out[j].Caller] {
			return b.byCaller[out[i].Caller] > b.byCaller[out[j].Caller]
		}
		return out[i].Caller < out[j].Caller
	})
	if len(out) > n {
		out = out[:n]
	}
	return out
}

// projectionBurn measures the charged core calls over the last span that
// spend the hive's own bucket, from every caller. It reports false until the
// store holds minHistory of calls.
func (s *restAccountingStore) projectionBurn(now time.Time, span, minHistory time.Duration) (apiBudgetBurn, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)
	span, ok := s.burnSpanLocked(now, span, minHistory)
	if !ok {
		return apiBudgetBurn{}, false
	}
	burn := apiBudgetBurn{span: span, byCaller: map[string]int{}}
	cutoff := now.Add(-span)
	for i := len(s.events) - 1; i >= 0 && !s.events[i].at.Before(cutoff); i-- {
		ev := s.events[i]
		if ev.charged && ev.core && !ev.otherBucket {
			burn.calls++
			burn.byCaller[ev.caller]++
		}
	}
	return burn, true
}

// apiBudgetProjectionFor carries core forward at burn. It returns nil and the
// reason in words when there is nothing to project from: no reading, a
// window that has already reset, or too little call history (hasBurn false).
func apiBudgetProjectionFor(core RateLimitEntry, reserve, critical int, now time.Time, burn apiBudgetBurn, hasBurn bool) (*APIBudgetProjection, string) {
	if core.Limit <= 0 || core.Reset.IsZero() {
		return nil, apiBudgetProjectionNoReading
	}
	if !now.Before(core.Reset) {
		return nil, apiBudgetProjectionReset
	}
	if !hasBurn || burn.span <= 0 {
		return nil, apiBudgetProjectionNoHistory
	}
	rate := burn.perMin()
	p := &APIBudgetProjection{
		BurnPerMin:      apiBudgetPacingRound(rate),
		BurnSpanS:       int(burn.span / time.Second),
		Basis:           apiBudgetProjectionBasis,
		CallsToConserve: max(core.Remaining-reserve, 0),
		CallsToCritical: max(core.Remaining-critical, 0),
		TopBurners:      burn.top(apiBudgetProjectionTopBurners),
	}
	reach := func(calls int) *time.Time {
		if calls <= 0 || rate <= 0 {
			return nil
		}
		// Whole seconds, rounded, so 2000 calls at 96 a minute is 20m50s
		// rather than a float's 20m49.999s.
		at := now.Add(time.Duration(math.Round(float64(calls)/rate*60)) * time.Second).Truncate(time.Second)
		if !at.Before(core.Reset) {
			return nil
		}
		return &at
	}
	p.ConserveAt = reach(p.CallsToConserve)
	p.CriticalAt = reach(p.CallsToCritical)
	p.ExhaustedAt = reach(core.Remaining)
	p.LastsUntilReset = core.Remaining > 0 && p.ConserveAt == nil && p.CriticalAt == nil && p.ExhaustedAt == nil
	return p, ""
}

// apiBudgetProjection projects core against this client's API budget
// thresholds at the burn the shared accounting measured.
func (c *Client) apiBudgetProjection(core RateLimitEntry) (*APIBudgetProjection, string) {
	now := c.rateLimits.clock()
	reserve, critical := c.apiBudgetThresholds()
	burn, ok := sharedRESTAccounting().projectionBurn(now, apiBudgetPacingBurnSpan, apiBudgetPacingMinHistory)
	return apiBudgetProjectionFor(core, reserve, critical, now, burn, ok)
}
