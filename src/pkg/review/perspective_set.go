package review

import (
	"github.com/hivecommons/hive/pkg/perspectives"
)

// The perspective vocabulary -- which perspectives exist, their focus text,
// and the rules a selection must satisfy -- lives in pkg/perspectives, a leaf
// package below both pkg/review and pkg/workflowmodel. The workflow compiler
// validates a bundle's spec.review.perspectives against it (#28661); it cannot
// ask pkg/review, because review imports pkg/config, config imports
// pkg/stageengine and stageengine imports pkg/workflowmodel, so that edge
// would close an import cycle.
//
// The aliases below keep this package's own names (review.Perspective,
// review.PerspectiveSet, review.PerspectiveSecurity, ...) working for every
// caller, so the move changed no call site outside this file.
type (
	Perspective    = perspectives.Perspective
	PerspectiveSet = perspectives.PerspectiveSet
)

const (
	PerspectiveCorrectness     = perspectives.PerspectiveCorrectness
	PerspectiveSecurity        = perspectives.PerspectiveSecurity
	PerspectiveIntentAlignment = perspectives.PerspectiveIntentAlignment
	PerspectiveStyle           = perspectives.PerspectiveStyle
	PerspectiveDocsCurrency    = perspectives.PerspectiveDocsCurrency
	PerspectivePlanMatch       = perspectives.PerspectivePlanMatch
	PerspectiveFinalReview     = perspectives.PerspectiveFinalReview

	MaxPerspectiveNameLen = perspectives.MaxPerspectiveNameLen
	MaxFocusLen           = perspectives.MaxFocusLen
	MaxPerspectives       = perspectives.MaxPerspectives
)

var DefaultPerspectives = perspectives.DefaultPerspectives

// NewPerspectiveSet resolves a configured selection and focus overrides; see
// perspectives.NewPerspectiveSet.
func NewPerspectiveSet(names []string, focus map[string]string) (PerspectiveSet, error) {
	return perspectives.NewPerspectiveSet(names, focus)
}

// DefaultFocus returns the built-in focus line for one perspective; see
// perspectives.DefaultFocus.
func DefaultFocus(p Perspective) string { return perspectives.DefaultFocus(p) }

// DefaultFocusAll returns the focus line of every perspective in the default
// set; see perspectives.DefaultFocusAll.
func DefaultFocusAll() map[Perspective]string { return perspectives.DefaultFocusAll() }

// isBuiltinPerspective reports whether the perspective is one the engine
// defines itself, accepted without focus text.
func isBuiltinPerspective(p Perspective) bool { return perspectives.IsBuiltin(p) }

// holdFinalReview drops final_review from the perspectives a head still
// needs asked until every other perspective in the set has reported approve
// for this head (delivered holds the reports of an incomplete aggregate, and
// is nil until every report so far approved). A pending or missing
// perspective, or any other verdict, keeps it held: the final pass runs only
// on a head the regular review approved, once per head, and a fixed head
// waits for the regular review to approve it again (hivecommons/hive#21582).
func holdFinalReview(missing []Perspective, set PerspectiveSet, delivered map[Perspective]Verdict) []Perspective {
	held := -1
	for i, p := range missing {
		if p == PerspectiveFinalReview {
			held = i
			break
		}
	}
	if held < 0 {
		return missing
	}
	ready := true
	for _, p := range set.List() {
		if p != PerspectiveFinalReview && delivered[p] != VerdictApprove {
			ready = false
			break
		}
	}
	if ready {
		return missing
	}
	out := make([]Perspective, 0, len(missing)-1)
	out = append(out, missing[:held]...)
	return append(out, missing[held+1:]...)
}
