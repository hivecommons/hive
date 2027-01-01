package perspectives

import (
	"fmt"
	"strings"
)

// PerspectiveSet is the resolved, ordered set of perspectives one hive reviews
// with, together with the focus text for each.
//
// The zero value is valid and means the built-in default set, so every caller
// not yet taught about configuration keeps working unchanged.
type PerspectiveSet struct {
	order []Perspective
	focus map[Perspective]string
}

// NewPerspectiveSet resolves a configured selection and focus overrides.
//
// names selects which perspectives run, in the order given, and may name
// built-ins or hive-defined perspectives. focus supplies or overrides the focus
// text, keyed by perspective name.
//
// A name that is neither built in nor given focus text is an error rather than
// a silent drop. A typo'd "sekurity" that quietly disappeared would leave an
// operator believing security review was on: the setting reads as enabled
// everywhere it is displayed, and nothing reviews it. That is the worst
// possible outcome of a config mistake, so it fails loudly at load instead.
func NewPerspectiveSet(names []string, focus map[string]string) (PerspectiveSet, error) {
	resolvedFocus, err := parseFocusOverrides(focus)
	if err != nil {
		return PerspectiveSet{}, err
	}

	// No explicit selection: run the built-ins, honouring focus overrides, plus
	// any perspective the hive defined purely by giving it focus text. Defining
	// one and having it silently not run would be its own trap.
	if len(trimmedNames(names)) == 0 {
		order := append([]Perspective(nil), DefaultPerspectives...)
		for _, p := range sortedPerspectiveKeys(resolvedFocus) {
			if !IsBuiltin(p) {
				order = append(order, p)
			}
		}
		if len(order) > MaxPerspectives {
			return PerspectiveSet{}, fmt.Errorf("%d review perspectives defined, over the limit of %d", len(order), MaxPerspectives)
		}
		return PerspectiveSet{order: order, focus: resolvedFocus}, nil
	}

	order := make([]Perspective, 0, len(names))
	seen := map[Perspective]bool{}
	for _, raw := range names {
		name := Perspective(strings.ToLower(strings.TrimSpace(raw)))
		if name == "" || seen[name] {
			continue
		}
		if !IsBuiltin(name) {
			if err := validateCustomName(name); err != nil {
				return PerspectiveSet{}, err
			}
			// A hive-defined perspective with no focus text is a name and
			// nothing else. The reviewer would be told to judge the PR from a
			// perspective never described to it, and would invent one --
			// precisely the ungrounded reviewing this path exists to stop.
			if strings.TrimSpace(resolvedFocus[name]) == "" {
				return PerspectiveSet{}, fmt.Errorf("review perspective %q is not built in and has no focus text: define what it should look for, or remove it", name)
			}
		}
		seen[name] = true
		order = append(order, name)
	}
	if len(order) == 0 {
		return PerspectiveSet{}, nil
	}
	if len(order) > MaxPerspectives {
		return PerspectiveSet{}, fmt.Errorf("%d review perspectives selected, over the limit of %d", len(order), MaxPerspectives)
	}
	return PerspectiveSet{order: order, focus: resolvedFocus}, nil
}

// List returns the perspectives to review with, in dispatch order. Dispatch
// spends its slot budget in list order, so this order is load-bearing: it
// decides which perspective a capped hive runs first.
func (s PerspectiveSet) List() []Perspective {
	if len(s.order) == 0 {
		return DefaultPerspectives
	}
	return s.order
}

// Len is how many perspectives a PR is eligible to receive.
func (s PerspectiveSet) Len() int { return len(s.List()) }

// Focus returns what the reviewer is told to look for.
//
// A blank override falls back to the built-in rather than producing "Focus ONLY
// on ." -- a cleared textarea in the settings dialog is how an operator says
// "use the default", and it is indistinguishable at this layer from a key that
// was never set.
func (s PerspectiveSet) Focus(p Perspective) string {
	if custom := strings.TrimSpace(s.focus[p]); custom != "" {
		return custom
	}
	if builtin := defaultFocus[p]; builtin != "" {
		return builtin
	}
	return "the named review perspective"
}

// Known reports whether the reviewing side defines the perspective.
//
// This is the authority behind verdict validation, and it is deliberately the
// SELECTED set rather than every name that has ever existed. A verdict naming
// a perspective the hive does not review is not a routing input: nothing
// dispatched it and nothing is waiting on it, so accepting it would let a
// reviewer manufacture a judgment no one asked for.
func (s PerspectiveSet) Known(p Perspective) bool {
	for _, known := range s.List() {
		if known == p {
			return true
		}
	}
	return false
}

// Names renders the set for an error message or a prompt.
func (s PerspectiveSet) Names() string { return JoinPerspectives(s.List()) }

// Overrides returns the focus text this hive customised, for display and
// export. Built-in defaults are excluded: the point of an export is what THIS
// hive changed.
func (s PerspectiveSet) Overrides() map[Perspective]string {
	out := make(map[Perspective]string, len(s.focus))
	for p, f := range s.focus {
		out[p] = f
	}
	return out
}

// WithPlanMatch returns the set with plan_match appended, if it is not already
// selected. It is how review.plan_match.enabled reaches the set: the toggle is
// a separate switch from review.perspectives so that turning the perspective
// on does not require an operator to spell out the whole selection.
//
// A set already at MaxPerspectives is returned unchanged: the cap is a
// reminder that every perspective costs every review, and the toggle does not
// get to exceed it silently.
func (s PerspectiveSet) WithPlanMatch() PerspectiveSet {
	if s.Known(PerspectivePlanMatch) || s.Len() >= MaxPerspectives {
		return s
	}
	order := append(append([]Perspective(nil), s.List()...), PerspectivePlanMatch)
	return PerspectiveSet{order: order, focus: s.focus}
}

// WithFinalReview returns the set with final_review last, which is how
// review.final_review.enabled reaches the set (hivecommons/hive#21582). It is
// moved to the end if the selection already names it, so it is also the last
// perspective listed in a prompt.
//
// Unlike WithPlanMatch it is added even at MaxPerspectives: final_review is
// a merge gate the operator turned on, and dropping it silently at the cap
// would read as enabled while nothing held the merge. It costs a session
// only on a head every other perspective already approved.
func (s PerspectiveSet) WithFinalReview() PerspectiveSet {
	order := make([]Perspective, 0, s.Len()+1)
	for _, p := range s.List() {
		if p != PerspectiveFinalReview {
			order = append(order, p)
		}
	}
	order = append(order, PerspectiveFinalReview)
	return PerspectiveSet{order: order, focus: s.focus}
}

// AcceptingBuiltins widens the set to every built-in perspective plus the
// hive's own selection, for validating reports already written to disk. It is
// deliberately not what the relay validates against: a live verdict must name
// a perspective the hive actually dispatched.
func (s PerspectiveSet) AcceptingBuiltins() PerspectiveSet {
	order := append([]Perspective(nil), builtinPerspectives...)
	for _, p := range s.List() {
		if !IsBuiltin(p) {
			order = append(order, p)
		}
	}
	return PerspectiveSet{order: order, focus: s.focus}
}

// AcceptingExtra widens the set further by perspectives the planner already
// asked for on a head, so a report recorded before the selection changed still
// validates (hivecommons/hive#28661).
func (s PerspectiveSet) AcceptingExtra(extra ...Perspective) PerspectiveSet {
	base := s.AcceptingBuiltins()
	if len(extra) == 0 {
		return base
	}
	order := append([]Perspective(nil), base.order...)
	seen := make(map[Perspective]bool, len(order))
	for _, p := range order {
		seen[p] = true
	}
	for _, p := range extra {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		order = append(order, p)
	}
	return PerspectiveSet{order: order, focus: base.focus}
}
