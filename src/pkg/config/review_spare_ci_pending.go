package config

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// review.spare_ci_pending (hivecommons/hive#21829) decides whether the review
// planner may spend an otherwise idle slot on a PR head whose CI is still
// running (review.ReviewPriorityCIPendingSpare). That head is the one most
// likely to be pushed again, so on a hive that pays per token or per
// subscription window the spare review is not free. The same setting decides
// whether ClankeR reviewers are offered such a head (hivecommons/hive#27819).
const (
	// SpareCIPendingAlways spends spare slots on CI-pending heads.
	SpareCIPendingAlways = "always"
	// SpareCIPendingNever leaves CI-pending heads until their CI settles. It
	// is the default, and what unset means: a review of a head whose checks
	// are running is wasted when they fail or the author pushes again.
	SpareCIPendingNever = "never"
	// SpareCIPendingWhenHeadroomAbove spends spare slots on CI-pending heads
	// only while the lowest provider headroom is above a percentage.
	SpareCIPendingWhenHeadroomAbove = "when_headroom_above"
)

// SpareCIPending is review.spare_ci_pending: never (also when empty), always,
// or when_headroom_above:<pct> with pct from 0 to 100. YAML also accepts the
// mapping form {when_headroom_above: <pct>}, stored as the compact string, so
// JSON (dashboard, API) always carries a string.
type SpareCIPending string

// UnmarshalYAML accepts a scalar or the {when_headroom_above: <pct>} mapping.
// The loader's Validate checks the value.
func (s *SpareCIPending) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.ScalarNode {
		*s = SpareCIPending(strings.TrimSpace(value.Value))
		return nil
	}
	var obj map[string]float64
	pct, ok := 0.0, false
	if value.Decode(&obj) == nil && len(obj) == 1 {
		pct, ok = obj[SpareCIPendingWhenHeadroomAbove]
	}
	if !ok {
		return fmt.Errorf("review: spare_ci_pending must be always, never or {when_headroom_above: <pct>}")
	}
	*s = SpareCIPending(SpareCIPendingWhenHeadroomAbove + ":" + strconv.FormatFloat(pct, 'f', -1, 64))
	return nil
}

// parse resolves the setting to its mode and, for when_headroom_above, its
// percentage. An invalid value returns an empty mode and an error naming it.
func (s SpareCIPending) parse() (string, float64, error) {
	raw := strings.ToLower(strings.TrimSpace(string(s)))
	if raw == "" || raw == SpareCIPendingNever {
		return SpareCIPendingNever, 0, nil
	}
	if raw == SpareCIPendingAlways {
		return SpareCIPendingAlways, 0, nil
	}
	key, val, _ := strings.Cut(raw, ":")
	if strings.TrimSpace(key) != SpareCIPendingWhenHeadroomAbove {
		return "", 0, fmt.Errorf("review: spare_ci_pending %q must be always, never or when_headroom_above: <pct>", string(s))
	}
	val = strings.TrimSpace(val)
	pct, err := strconv.ParseFloat(val, 64)
	if err != nil || math.IsNaN(pct) || pct < 0 || pct > 100 {
		return "", 0, fmt.Errorf("review: spare_ci_pending when_headroom_above %q must be a percentage from 0 to 100", val)
	}
	return SpareCIPendingWhenHeadroomAbove, pct, nil
}

// Validate rejects anything but always, never or when_headroom_above with a
// percentage from 0 to 100. Empty is valid and means never.
func (s SpareCIPending) Validate() error {
	_, _, err := s.parse()
	return err
}

// ParseSpareCIPending validates raw and returns the value to store: empty for
// never (the default, so the file stays clean), always, or
// when_headroom_above:<pct>.
func ParseSpareCIPending(raw string) (SpareCIPending, error) {
	mode, pct, err := SpareCIPending(raw).parse()
	if err != nil {
		return "", err
	}
	if mode == SpareCIPendingWhenHeadroomAbove {
		return SpareCIPending(mode + ":" + strconv.FormatFloat(pct, 'f', -1, 64)), nil
	}
	if mode == SpareCIPendingAlways {
		return SpareCIPendingAlways, nil
	}
	return "", nil
}

// AllowsSpareReview reports whether a spare review slot may go to a PR head
// whose CI is still running, given the lowest provider headroom percentage.
// headroomPct is negative when no provider has a reading, and a negative
// figure is never above a 0-100 threshold: a hive that cannot see its quota
// does not spend it on heads likely to change. An invalid value, which the
// loader refuses, withholds like the default.
func (s SpareCIPending) AllowsSpareReview(headroomPct float64) bool {
	mode, pct, _ := s.parse()
	if mode == SpareCIPendingWhenHeadroomAbove {
		return headroomPct > pct
	}
	return mode == SpareCIPendingAlways
}

const (
	// DefaultChecksMaxWait is review.checks_max_wait when unset. A required
	// check that never reports (a path filter, a label trigger) must not keep
	// a pull request from review for good.
	DefaultChecksMaxWait = 2 * time.Hour
	// DefaultNoChecksWait is review.no_checks_wait when unset: long enough
	// for CI to register its checks after a push.
	DefaultNoChecksWait = 10 * time.Minute
)

// EffectiveChecksMaxWait is review.checks_max_wait: unset, "0" or unparsable
// means the default, and a negative duration means no limit (returned as 0).
func (r ReviewConfig) EffectiveChecksMaxWait() time.Duration {
	return max(0, reviewWaitOr(r.ChecksMaxWait, DefaultChecksMaxWait))
}

// EffectiveNoChecksWait is review.no_checks_wait: unset, "0" or unparsable
// means the default, and a negative duration means no wait (returned as 0).
func (r ReviewConfig) EffectiveNoChecksWait() time.Duration {
	return max(0, reviewWaitOr(r.NoChecksWait, DefaultNoChecksWait))
}

func reviewWaitOr(raw string, def time.Duration) time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil || d == 0 {
		return def
	}
	return d
}

// ValidateChecksWaits rejects a wait that is not a Go duration.
func (r ReviewConfig) ValidateChecksWaits() error {
	for _, f := range []struct{ key, raw string }{{"checks_max_wait", r.ChecksMaxWait}, {"no_checks_wait", r.NoChecksWait}} {
		if raw := strings.TrimSpace(f.raw); raw != "" {
			if _, err := time.ParseDuration(raw); err != nil {
				return fmt.Errorf("review: %s %q is not a duration (e.g. 30m)", f.key, f.raw)
			}
		}
	}
	return nil
}
