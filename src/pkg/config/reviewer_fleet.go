package config

import (
	"fmt"
	"strings"
	"time"
)

// Defaults of review.reviewers.fleet (hivecommons/hive#27875).
const (
	// DefaultReviewerFleetMinScanners is how many of a contributor's scanner
	// workers always stay on scanning.
	DefaultReviewerFleetMinScanners = 1
	// DefaultReviewerFleetMaxSharePercent is the largest share of a
	// contributor's scanner workers that may review at once.
	DefaultReviewerFleetMaxSharePercent = 50
	// DefaultReviewerFleetCheckEvery is how often the review backlog is
	// compared with the reviewers that are free: one cycle of the streaks.
	DefaultReviewerFleetCheckEvery = time.Minute
	// DefaultReviewerFleetMaxConcurrentReviews is how many reviews may be
	// running on the whole hive before no scanner worker is asked for one
	// more.
	DefaultReviewerFleetMaxConcurrentReviews = 20

	maxSharePercent = 100
)

// ReviewerFleetConfig is review.reviewers.fleet: whether idle ClankeR scanner
// workers take reviews while pull requests wait for a reviewer. It is off
// unless switched on. How many pull requests may wait per reviewer, how long
// a change must be wanted and the cooldown between changes come from
// review.reviewers.autoscale, so both ways of adding reviewers follow one set
// of numbers; that block's own switch and its min and max do not apply here.
type ReviewerFleetConfig struct {
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// MinScanners is how many of a contributor's scanner workers are never
	// asked to review.
	MinScanners int `yaml:"min_scanners,omitempty" json:"min_scanners,omitempty"`
	// MaxSharePercent is the largest share of a contributor's scanner
	// workers that may review at once, 1 to 100.
	MaxSharePercent int `yaml:"max_share_percent,omitempty" json:"max_share_percent,omitempty"`
	// CheckEvery is the length of one cycle, a Go duration.
	CheckEvery string `yaml:"check_every,omitempty" json:"check_every,omitempty"`
	// MaxConcurrentReviews bounds the reviews running on the hive at once, by
	// its own reviewers, ClankeR reviewers and lent scanners together: at the
	// bound no scanner is lent. It does not stop the other two.
	MaxConcurrentReviews int `yaml:"max_concurrent_reviews,omitempty" json:"max_concurrent_reviews,omitempty"`
}

// EffectiveMaxConcurrentReviews returns MaxConcurrentReviews or its default.
func (f ReviewerFleetConfig) EffectiveMaxConcurrentReviews() int {
	if f.MaxConcurrentReviews > 0 {
		return f.MaxConcurrentReviews
	}
	return DefaultReviewerFleetMaxConcurrentReviews
}

// EffectiveMinScanners returns MinScanners or its default.
func (f ReviewerFleetConfig) EffectiveMinScanners() int {
	if f.MinScanners > 0 {
		return f.MinScanners
	}
	return DefaultReviewerFleetMinScanners
}

// EffectiveMaxSharePercent returns MaxSharePercent or its default.
func (f ReviewerFleetConfig) EffectiveMaxSharePercent() int {
	if f.MaxSharePercent > 0 {
		return min(f.MaxSharePercent, maxSharePercent)
	}
	return DefaultReviewerFleetMaxSharePercent
}

// EffectiveCheckEvery returns CheckEvery or its default.
func (f ReviewerFleetConfig) EffectiveCheckEvery() time.Duration {
	if d, err := time.ParseDuration(strings.TrimSpace(f.CheckEvery)); err == nil && d > 0 {
		return d
	}
	return DefaultReviewerFleetCheckEvery
}

// Validate rejects values that cannot be honoured.
func (f ReviewerFleetConfig) Validate() error {
	if f.MinScanners < 0 {
		return fmt.Errorf("review.reviewers.fleet: min_scanners must not be negative")
	}
	if f.MaxConcurrentReviews < 0 {
		return fmt.Errorf("review.reviewers.fleet: max_concurrent_reviews must not be negative")
	}
	if f.MaxSharePercent < 0 || f.MaxSharePercent > maxSharePercent {
		return fmt.Errorf("review.reviewers.fleet: max_share_percent %d must be from 1 to %d (0 uses the default)", f.MaxSharePercent, maxSharePercent)
	}
	if raw := strings.TrimSpace(f.CheckEvery); raw != "" {
		if d, err := time.ParseDuration(raw); err != nil || d <= 0 {
			return fmt.Errorf("review.reviewers.fleet: check_every %q is not a positive duration (e.g. 1m)", f.CheckEvery)
		}
	}
	return nil
}
