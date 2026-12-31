// Package perspectives holds the review-perspective vocabulary: which
// perspectives exist, what each one is told to look for, and the rules a
// configured selection must satisfy.
//
// It is a leaf package on purpose. The vocabulary is shared by the whole
// engine: pkg/review resolves a hive's selection into a PerspectiveSet and
// validates verdicts against it, and pkg/workflowmodel validates a workflow
// bundle's spec.review.perspectives at compile time. pkg/workflowmodel cannot
// import pkg/review for that -- pkg/review imports pkg/config, which imports
// pkg/stageengine, which imports pkg/workflowmodel, so the edge would close an
// import cycle -- so the vocabulary lives here where both reach it without a
// cycle, and pkg/review re-exports it under its own names for callers written
// against review.Perspective and friends.
//
// Which perspectives run, what each is told to look for, and -- eventually --
// which perspectives EXIST are the questions an operator is best placed to
// answer and the code is worst placed to guess. A hive reviewing infrastructure
// repos wants security on every PR; a docs fleet wants docs-currency and little
// else; a Kubernetes operator repo may want an "api-compatibility" perspective
// this package has never heard of.
//
// All three were hardcoded once: the set was a package var, the focus line was
// a map literal inside the prompt builder, and the vocabulary of valid names
// was that same var reused as a validation check. Adding a perspective meant a
// code change, a release, and a fleet rollout, for what is a per-hive editorial
// choice. PerspectiveSet makes all three configurable without loosening the one
// thing that must stay strict: a verdict may only claim a perspective the
// reviewing side actually defines. The set is the single authority for that
// question, resolved once from configuration rather than re-derived at each
// call site.
package perspectives

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// customNamePattern bounds what a hive may invent as a perspective name.
//
// The name is not merely a label. It is interpolated into the review kick, used
// as a map key for routing, and forms part of the verdict filename the relay
// writes on the hive's own filesystem. Lowercase alphanumerics with internal
// dashes are safe and readable in all three without three separate escaping
// rules -- and the relay's verdictSlug stays as the belt to this braces,
// because config is not the only way a name can reach a filename.
var customNamePattern = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

// MaxPerspectiveNameLen bounds a perspective name. Names appear in the kick, in
// comment headings, and in filenames; a long one is unreadable in all three and
// serves no purpose the focus text does not serve better.
const MaxPerspectiveNameLen = 40

// MaxFocusLen bounds one perspective's focus text. The focus line names what to
// look for; the kick around it carries the method. A bound this generous
// rejects only a pasted document, which would crowd out the read and publish
// instructions that make a review usable.
const MaxFocusLen = 2000

// MaxPerspectives bounds how many a hive may define.
//
// Every perspective is a judgment the reviewer must form and a verdict that can
// independently withhold approval, so the cost is paid on every PR, on every
// review. The limit is not a storage concern -- it is a reminder that a
// reviewer asked twenty questions answers all of them worse than one asked
// five.
const MaxPerspectives = 12

// Perspective names one point of view a PR is reviewed from.
type Perspective string

const (
	PerspectiveCorrectness     Perspective = "correctness"
	PerspectiveSecurity        Perspective = "security"
	PerspectiveIntentAlignment Perspective = "intent-alignment"
	PerspectiveStyle           Perspective = "style"
	PerspectiveDocsCurrency    Perspective = "docs-currency"
	// PerspectivePlanMatch scores a PR against the approved plan wave it
	// claims to implement (hivecommons/hive#8317). Built in but NOT in
	// DefaultPerspectives: it runs only when review.plan_match.enabled is set,
	// because it needs the run trailers (#8310) and a plan to compare against,
	// and a hive without either would pay a perspective for nothing.
	PerspectivePlanMatch Perspective = "plan_match"
	// PerspectiveFinalReview is the opt-in last pass before merge
	// (review.final_review, hivecommons/hive#21582). Built in but NOT in
	// DefaultPerspectives. The swarm holds it back until every other
	// perspective has approved the head, and an aggregate is approve only once
	// it has approved too.
	PerspectiveFinalReview Perspective = "final_review"
)

// DefaultPerspectives is the set a hive that configures nothing reviews with.
var DefaultPerspectives = []Perspective{
	PerspectiveCorrectness,
	PerspectiveSecurity,
	PerspectiveIntentAlignment,
	PerspectiveStyle,
	PerspectiveDocsCurrency,
}

// builtinPerspectives is every perspective this package defines. It is
// DefaultPerspectives plus the opt-in ones: a name here is accepted without
// focus text and validated as a built-in, whether or not it runs by default.
var builtinPerspectives = append(append([]Perspective(nil), DefaultPerspectives...), PerspectivePlanMatch, PerspectiveFinalReview)

// defaultFocus is what each built-in perspective is told to look for.
var defaultFocus = map[Perspective]string{
	PerspectiveCorrectness:     "correctness, regressions, edge cases, data races, and test adequacy",
	PerspectiveSecurity:        "exploitable vulnerabilities, unsafe permissions, injection, secrets, and trust-boundary regressions",
	PerspectiveIntentAlignment: "whether the diff solves the linked issue without unrelated scope creep",
	PerspectiveStyle:           "maintainability, conventions, readability, and repository idioms",
	PerspectiveDocsCurrency:    "documentation, examples, generated docs, and operator-facing text that must change with behavior",
	PerspectivePlanMatch:       "whether the diff implements the approved plan wave named by its Hive-Run / Hive-Plan trailers: files or behaviour the plan never asked for (scope creep), and planned items the diff leaves out",
	PerspectiveFinalReview:     "a final whole-PR check before merge, run after every other perspective approved this head: correctness, regressions, security, and whether the diff does what the linked issue asks. Request changes only for a concrete, cited defect; do not restate the earlier perspectives' findings",
}

// IsBuiltin reports whether the perspective is one this package defines, so it
// is accepted without focus text whether or not it runs by default.
func IsBuiltin(p Perspective) bool {
	for _, want := range builtinPerspectives {
		if p == want {
			return true
		}
	}
	return false
}

// DefaultFocus returns the built-in focus line, so the settings UI can show an
// operator what they are editing away from and offer a way back. Without it an
// override is a one-way door: nothing remembers what the default said. Empty
// for a hive-defined perspective, which has no default.
func DefaultFocus(p Perspective) string { return defaultFocus[p] }

// DefaultFocusAll returns the focus line of every perspective in the default
// set, for the settings UI. plan_match is deliberately absent: it is toggled
// from the Features panel (review.plan_match.enabled), not selected from this
// list, and listing it here would render it as on by default when it is not.
// DefaultFocus still answers for it.
func DefaultFocusAll() map[Perspective]string {
	out := make(map[Perspective]string, len(DefaultPerspectives))
	for _, p := range DefaultPerspectives {
		out[p] = defaultFocus[p]
	}
	return out
}

// JoinPerspectives renders a perspective list for an error message or a
// prompt.
func JoinPerspectives(ps []Perspective) string {
	parts := make([]string, 0, len(ps))
	for _, p := range ps {
		parts = append(parts, string(p))
	}
	return strings.Join(parts, ", ")
}

// validateCustomName checks a hive-defined perspective name against the
// pattern and length bounds.
func validateCustomName(p Perspective) error {
	name := string(p)
	if len(name) > MaxPerspectiveNameLen {
		return fmt.Errorf("review perspective %q is %d characters, over the %d limit", name, len(name), MaxPerspectiveNameLen)
	}
	if !customNamePattern.MatchString(name) {
		return fmt.Errorf("review perspective %q must be lowercase letters, digits and single dashes (e.g. api-compatibility)", name)
	}
	return nil
}

// parseFocusOverrides normalises focus overrides: keys are trimmed and
// lowercased, non-built-in keys are validated, cleared values are dropped, and
// each value is bounded.
func parseFocusOverrides(raw map[string]string) (map[Perspective]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make(map[Perspective]string, len(raw))
	for _, k := range sortedStringKeys(raw) {
		name := Perspective(strings.ToLower(strings.TrimSpace(k)))
		if name == "" {
			continue
		}
		if !IsBuiltin(name) {
			if err := validateCustomName(name); err != nil {
				return nil, err
			}
		}
		text := strings.TrimSpace(raw[k])
		if text == "" {
			// Cleared means "back to the default", so drop the key rather than
			// storing an empty override that renders as one.
			continue
		}
		if len(text) > MaxFocusLen {
			return nil, fmt.Errorf("focus for %q is %d characters, over the %d limit", name, len(text), MaxFocusLen)
		}
		out[name] = text
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func trimmedNames(names []string) []string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" {
			out = append(out, n)
		}
	}
	return out
}

func sortedPerspectiveKeys(m map[Perspective]string) []Perspective {
	out := make([]Perspective, 0, len(m))
	for p := range m {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func sortedStringKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
