package config

import (
	"encoding/json"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// review.spare_ci_pending (hivecommons/hive#21829) decides whether a review
// slot that would otherwise go unused this cycle is spent on a PR head whose
// CI is still running. Such a head is the one most likely to be pushed
// again, so on a hive that pays by token or subscription the review is often
// wasted, while an idle slot costs nothing.
//
//	spare_ci_pending: always                     # default: spend the spare slot
//	spare_ci_pending: never                      # keep the slot idle
//	spare_ci_pending:
//	  when_headroom_above: 40                    # only while the lowest provider headroom is above 40%
//
// A held head is still reviewed once its CI settles, through the normal
// priority bands.
const (
	ReviewSpareCIPendingAlways            = "always"
	ReviewSpareCIPendingNever             = "never"
	ReviewSpareCIPendingWhenHeadroomAbove = "when_headroom_above"
)

// ReviewSpareCIPending is review.spare_ci_pending. The zero value means
// always. In YAML and JSON it is the string "always" or "never", or the
// object {when_headroom_above: <pct>}.
type ReviewSpareCIPending struct {
	Mode string
	// HeadroomAbovePct is the when_headroom_above threshold: the lowest
	// provider headroom (percent of quota remaining) must be strictly above
	// it for a CI-pending head to take a spare slot.
	HeadroomAbovePct float64
}

type reviewSpareCIPendingObject struct {
	WhenHeadroomAbove *float64 `yaml:"when_headroom_above" json:"when_headroom_above"`
}

// EffectiveMode is the mode with the default applied.
func (s ReviewSpareCIPending) EffectiveMode() string {
	mode := strings.ToLower(strings.TrimSpace(s.Mode))
	if mode == "" {
		return ReviewSpareCIPendingAlways
	}
	return mode
}

// IsZero lets yaml omitempty drop an unset value.
func (s ReviewSpareCIPending) IsZero() bool {
	return strings.TrimSpace(s.Mode) == "" && s.HeadroomAbovePct == 0
}

// Validate rejects an unknown mode or a threshold outside 0-100.
func (s ReviewSpareCIPending) Validate() error {
	switch s.EffectiveMode() {
	case ReviewSpareCIPendingAlways, ReviewSpareCIPendingNever:
		return nil
	case ReviewSpareCIPendingWhenHeadroomAbove:
		if s.HeadroomAbovePct < 0 || s.HeadroomAbovePct >= 100 {
			return fmt.Errorf("review: spare_ci_pending.when_headroom_above %v out of range (0-99)", s.HeadroomAbovePct)
		}
		return nil
	default:
		return fmt.Errorf("review: spare_ci_pending %q must be always, never or {when_headroom_above: <pct>}", s.Mode)
	}
}

// Allows reports whether a spare slot may go to a CI-pending head this
// cycle. lowestHeadroomPct is the lowest provider headroom the reviewer
// autoscaler reads (lowestProviderHeadroom); a negative value means no
// provider has a reading, which when_headroom_above treats as not above the
// threshold, so an unknown gauge never spends tokens the operator asked to
// keep.
func (s ReviewSpareCIPending) Allows(lowestHeadroomPct float64) bool {
	switch s.EffectiveMode() {
	case ReviewSpareCIPendingNever:
		return false
	case ReviewSpareCIPendingWhenHeadroomAbove:
		return lowestHeadroomPct >= 0 && lowestHeadroomPct > s.HeadroomAbovePct
	default:
		return true
	}
}

// SpareCIPendingAllows resolves review.spare_ci_pending; unset means always.
func (r ReviewConfig) SpareCIPendingAllows(lowestHeadroomPct float64) bool {
	if r.SpareCIPending == nil {
		return true
	}
	return r.SpareCIPending.Allows(lowestHeadroomPct)
}

// ValidateSpareCIPending rejects a malformed review.spare_ci_pending.
func (r ReviewConfig) ValidateSpareCIPending() error {
	if r.SpareCIPending == nil {
		return nil
	}
	return r.SpareCIPending.Validate()
}

func (s ReviewSpareCIPending) MarshalYAML() (interface{}, error) {
	if s.EffectiveMode() == ReviewSpareCIPendingWhenHeadroomAbove {
		pct := s.HeadroomAbovePct
		return reviewSpareCIPendingObject{WhenHeadroomAbove: &pct}, nil
	}
	return s.EffectiveMode(), nil
}

func (s *ReviewSpareCIPending) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.ScalarNode {
		*s = ReviewSpareCIPending{Mode: strings.ToLower(strings.TrimSpace(value.Value))}
		return nil
	}
	var obj reviewSpareCIPendingObject
	if err := value.Decode(&obj); err != nil {
		return fmt.Errorf("review: spare_ci_pending: %w", err)
	}
	return s.fromObject(obj)
}

func (s ReviewSpareCIPending) MarshalJSON() ([]byte, error) {
	v, err := s.MarshalYAML()
	if err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

func (s *ReviewSpareCIPending) UnmarshalJSON(data []byte) error {
	var mode string
	if err := json.Unmarshal(data, &mode); err == nil {
		*s = ReviewSpareCIPending{Mode: strings.ToLower(strings.TrimSpace(mode))}
		return nil
	}
	var obj reviewSpareCIPendingObject
	if err := json.Unmarshal(data, &obj); err != nil {
		return fmt.Errorf("review: spare_ci_pending must be always, never or {\"when_headroom_above\": <pct>}")
	}
	return s.fromObject(obj)
}

func (s *ReviewSpareCIPending) fromObject(obj reviewSpareCIPendingObject) error {
	if obj.WhenHeadroomAbove == nil {
		return fmt.Errorf("review: spare_ci_pending object must set when_headroom_above")
	}
	*s = ReviewSpareCIPending{Mode: ReviewSpareCIPendingWhenHeadroomAbove, HeadroomAbovePct: *obj.WhenHeadroomAbove}
	return nil
}
