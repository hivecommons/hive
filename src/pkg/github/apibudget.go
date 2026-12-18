package github

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

const apiBudgetHysteresis = 100

type APIBudgetMode int

const (
	APIBudgetNormal APIBudgetMode = iota
	APIBudgetConserve
	APIBudgetCritical
)

func (m APIBudgetMode) String() string {
	switch m {
	case APIBudgetConserve:
		return "conserve"
	case APIBudgetCritical:
		return "critical"
	default:
		return "normal"
	}
}

type APIBudgetSnapshot struct {
	Mode         string    `json:"mode"`
	Remaining    int       `json:"remaining"`
	Limit        int       `json:"limit"`
	Reset        time.Time `json:"reset"`
	Since        time.Time `json:"since"`
	SkippedSteps []string  `json:"skipped_steps,omitempty"`
	// Recent lists the stretches spent in conserve or critical over the last
	// apiBudgetModeHistorySpan, newest first. It is held in memory, so it
	// starts empty when the hive restarts.
	Recent []APIBudgetModeSpan `json:"recent,omitempty"`
}

// APIBudgetModeSpan is one stretch the API budget spent in conserve or
// critical mode (#23151), so a reader can answer "did we run low today"
// after api_budget.since has moved on.
type APIBudgetModeSpan struct {
	Mode    string    `json:"mode"`
	Entered time.Time `json:"entered"`
	// Left is when the mode ended; null while it is still the current mode.
	Left *time.Time `json:"left"`
	// DurationS is how long the mode lasted, or has lasted so far.
	DurationS int `json:"duration_s"`
	// Remaining is core.remaining when the mode was entered.
	Remaining int `json:"remaining"`
}

const (
	// apiBudgetModeHistorySpan is how long a finished conserve or critical
	// stretch stays in APIBudgetSnapshot.Recent.
	apiBudgetModeHistorySpan = 24 * time.Hour
	// apiBudgetModeHistoryMax bounds the stretches kept, newest kept.
	apiBudgetModeHistoryMax = 50
	// apiBudgetDefaultReserve and apiBudgetDefaultCritical apply when
	// github.api_reserve or github.api_critical is unset.
	apiBudgetDefaultReserve  = 800
	apiBudgetDefaultCritical = 250
)

// apiBudgetModeStretch is one APIBudgetModeSpan as held; left is zero while
// it is open.
type apiBudgetModeStretch struct {
	mode      APIBudgetMode
	entered   time.Time
	left      time.Time
	remaining int
}

type apiBudgetState struct {
	mu       sync.Mutex
	reserve  int
	critical int
	mode     APIBudgetMode
	since    time.Time
	skipped  []string
	history  []apiBudgetModeStretch
}

func (c *Client) SetAPIBudgetThresholds(reserve, critical int) {
	if c == nil {
		return
	}
	c.apiBudget.mu.Lock()
	defer c.apiBudget.mu.Unlock()
	c.apiBudget.reserve = reserve
	c.apiBudget.critical = critical
}

func (c *Client) RecordAPIBudgetSkippedSteps(steps []string) {
	if c == nil {
		return
	}
	c.apiBudget.mu.Lock()
	defer c.apiBudget.mu.Unlock()
	c.apiBudget.skipped = append([]string(nil), steps...)
}

func (c *Client) APIBudgetMode() (APIBudgetMode, APIBudgetSnapshot) {
	if c == nil {
		return APIBudgetNormal, APIBudgetSnapshot{Mode: APIBudgetNormal.String()}
	}
	entry := c.rateLimits.snapshot(githubCoreRateLimitResource)
	now := c.rateLimits.clock()
	// Per-response evidence picks the window (see rateLimitTracker.adopt): a
	// /rate_limit reading from another window must not hold the mode, and the
	// evidence itself is keyed by window so a stray response cannot flip it
	// (restAccountingStore.coreEvidenceLocked).
	if ev, ok := coreRateLimitEvidence(); ok && now.Before(ev.Reset) {
		entry = c.rateLimits.adopt(githubCoreRateLimitResource, ev)
		if entry.Limit <= 0 {
			entry.Limit = 5000
		}
	}
	c.apiBudget.mu.Lock()
	defer c.apiBudget.mu.Unlock()
	reserve, critical := c.apiBudget.thresholdsLocked()
	old := c.apiBudget.mode
	mode := old
	if entry.Limit <= 0 {
		mode = APIBudgetNormal
	} else if now.After(entry.Reset) || now.Equal(entry.Reset) {
		mode = APIBudgetNormal
	} else {
		switch old {
		case APIBudgetCritical:
			if entry.Remaining > critical+apiBudgetHysteresis {
				if entry.Remaining < reserve {
					mode = APIBudgetConserve
				} else {
					mode = APIBudgetNormal
				}
			}
		case APIBudgetConserve:
			if entry.Remaining < critical {
				mode = APIBudgetCritical
			} else if entry.Remaining > reserve+apiBudgetHysteresis {
				mode = APIBudgetNormal
			}
		default:
			if entry.Remaining < critical {
				mode = APIBudgetCritical
			} else if entry.Remaining < reserve {
				mode = APIBudgetConserve
			}
		}
	}
	if mode != old || c.apiBudget.since.IsZero() {
		if mode != old {
			c.apiBudget.recordModeChangeLocked(old, mode, entry.Remaining, now)
		}
		c.apiBudget.mode = mode
		c.apiBudget.since = now
		if mode != old && c.logger != nil {
			level := slog.LevelInfo
			if mode == APIBudgetCritical {
				level = slog.LevelWarn
			}
			c.logger.LogAttrs(context.Background(), level, "github api budget mode changed",
				slog.String("from", old.String()), slog.String("to", mode.String()),
				slog.Int("remaining", entry.Remaining), slog.Duration("reset_in", entry.Reset.Sub(now)))
		}
	}
	return c.apiBudget.mode, APIBudgetSnapshot{
		Mode:         c.apiBudget.mode.String(),
		Remaining:    entry.Remaining,
		Limit:        entry.Limit,
		Reset:        entry.Reset,
		Since:        c.apiBudget.since,
		SkippedSteps: append([]string(nil), c.apiBudget.skipped...),
		Recent:       c.apiBudget.recentLocked(now),
	}
}

// thresholdsLocked returns github.api_reserve and github.api_critical, or
// their defaults when unset. The caller holds s.mu.
func (s *apiBudgetState) thresholdsLocked() (reserve, critical int) {
	reserve, critical = s.reserve, s.critical
	if reserve <= 0 {
		reserve = apiBudgetDefaultReserve
	}
	if critical <= 0 {
		critical = apiBudgetDefaultCritical
	}
	return reserve, critical
}

// apiBudgetThresholds is thresholdsLocked for readers outside APIBudgetMode.
func (c *Client) apiBudgetThresholds() (reserve, critical int) {
	if c == nil {
		return apiBudgetDefaultReserve, apiBudgetDefaultCritical
	}
	c.apiBudget.mu.Lock()
	defer c.apiBudget.mu.Unlock()
	return c.apiBudget.thresholdsLocked()
}

// recordModeChangeLocked closes the open conserve or critical stretch and
// opens one for the new mode unless it is normal. The caller holds s.mu.
func (s *apiBudgetState) recordModeChangeLocked(from, to APIBudgetMode, remaining int, now time.Time) {
	if n := len(s.history); n > 0 && s.history[n-1].left.IsZero() && s.history[n-1].mode == from {
		s.history[n-1].left = now
	}
	if to != APIBudgetNormal {
		s.history = append(s.history, apiBudgetModeStretch{mode: to, entered: now, remaining: remaining})
	}
	s.pruneHistoryLocked(now)
}

// pruneHistoryLocked drops stretches that ended more than
// apiBudgetModeHistorySpan ago and keeps at most apiBudgetModeHistoryMax.
func (s *apiBudgetState) pruneHistoryLocked(now time.Time) {
	cutoff := now.Add(-apiBudgetModeHistorySpan)
	kept := s.history[:0]
	for _, st := range s.history {
		if !st.left.IsZero() && st.left.Before(cutoff) {
			continue
		}
		kept = append(kept, st)
	}
	if len(kept) > apiBudgetModeHistoryMax {
		kept = append(kept[:0], kept[len(kept)-apiBudgetModeHistoryMax:]...)
	}
	s.history = kept
}

// recentLocked returns the kept stretches newest first, with an open one's
// duration counted up to now. The caller holds s.mu.
func (s *apiBudgetState) recentLocked(now time.Time) []APIBudgetModeSpan {
	s.pruneHistoryLocked(now)
	if len(s.history) == 0 {
		return nil
	}
	out := make([]APIBudgetModeSpan, 0, len(s.history))
	for i := len(s.history) - 1; i >= 0; i-- {
		st := s.history[i]
		span := APIBudgetModeSpan{Mode: st.mode.String(), Entered: st.entered, Remaining: st.remaining}
		end := now
		if !st.left.IsZero() {
			left := st.left
			span.Left, end = &left, left
		}
		if d := end.Sub(st.entered); d > 0 {
			span.DurationS = int(d / time.Second)
		}
		out = append(out, span)
	}
	return out
}

// APIBudgetUnstickSteps are the eval steps that unstick stuck items; they are
// skipped only in critical mode. APIBudgetEnrichmentSteps are skipped in
// conserve and critical (and off-cadence in normal).
var (
	APIBudgetUnstickSteps = []string{
		"sha_hold",
		"supersession_sweep",
		"shared_ci_rerun",
		"escalation",
		"stale_red_base_refresh",
		"missing_check_base_refresh",
	}
	APIBudgetEnrichmentSteps = []string{
		"advisory_ensure",
		"recommendations",
		"duplicate_guard",
		"review_enrichment",
		"review_threads",
		"attribution_collectors",
		"cost_collectors",
		"pr_issue_counts_collectors",
		"bead_synth",
	}
)
