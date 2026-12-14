package github

import (
	"fmt"
	"regexp"
	"strings"
)

// Maintainer bundle directives (hivecommons/hive#22364).
//
// A maintainer may rule how a decomposed root's children are grouped at
// dispatch time: consolidated into one work package regardless of computed
// file overlap, or kept as separate packages even when the overlap rule
// would bundle them. The canonical form is a typed marker in the root's body,
// the same marker style the owner-step proposal uses:
//
//	<!-- hive:bundle consolidate -->
//	<!-- hive:bundle separate -->
//
// The plain-language form a maintainer already writes by hand is also
// honored, so a ruling like the effective-models family's on #22310
// ("Dispatch directive for the ... family: CONSOLIDATE. ... Implement them
// as ONE PR PER ROOT") works without reformatting once it is on the root.
// Anything else - no directive, a malformed marker, or prose naming both
// instructions - leaves the default rule (primary-file overlap) in force.

const (
	// BundleDirectiveConsolidate: the root's children form ONE work package.
	BundleDirectiveConsolidate = "consolidate"
	// BundleDirectiveSeparate: no child of the root is bundled.
	BundleDirectiveSeparate = "separate"
)

// bundleDirectiveMarkerRe matches the typed grouping markers. Exactly the
// two canonical instructions parse; anything else is not a directive.
var bundleDirectiveMarkerRe = regexp.MustCompile(`<!--\s*hive:bundle\s+(consolidate|separate)\s*-->`)

// BundleDirectiveMarker returns the typed root-body marker for directive
// (BundleDirectiveConsolidate or BundleDirectiveSeparate), or "" for any
// other value. The decomposition path writes exactly this marker on the
// root when it files the children, so a decomposed family carries the
// consolidator's instruction from the moment the children exist.
func BundleDirectiveMarker(directive string) string {
	switch directive {
	case BundleDirectiveConsolidate, BundleDirectiveSeparate:
		return "<!-- hive:bundle " + directive + " -->"
	default:
		return ""
	}
}

// NormalizeBundleDirective maps a decompose request's grouping instruction
// onto the canonical directives: "consolidate" stays consolidate, while
// "separate" and its author-facing synonym "parallel" (deliberately
// parallel concerns get one PR each) both mean separate. Any other value is
// an error the relay refuses before touching GitHub.
func NormalizeBundleDirective(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case BundleDirectiveConsolidate:
		return BundleDirectiveConsolidate, nil
	case BundleDirectiveSeparate, "parallel":
		return BundleDirectiveSeparate, nil
	default:
		return "", fmt.Errorf("bundle_directive must be consolidate or separate (parallel is accepted as separate), got %q", raw)
	}
}

// ParseBundleDirective returns the maintainer's grouping instruction for a
// decomposed root: BundleDirectiveConsolidate, BundleDirectiveSeparate, or
// "" when the root's text carries no directive and the default overlap rule
// decides. The LAST typed marker wins, the same precedence a newer claim
// marker has: a maintainer changing the ruling appends the new marker. The
// prose form is read only when no marker is present, and only when it names
// exactly one instruction.
func ParseBundleDirective(body string) string {
	if body == "" {
		return ""
	}
	markers := bundleDirectiveMarkerRe.FindAllStringSubmatch(body, -1)
	if len(markers) > 0 {
		return markers[len(markers)-1][1]
	}
	if !strings.Contains(strings.ToLower(body), "dispatch directive") {
		return ""
	}
	lower := strings.ToLower(body)
	consolidate := strings.Contains(lower, BundleDirectiveConsolidate) || strings.Contains(lower, "one pr per root")
	separate := strings.Contains(lower, BundleDirectiveSeparate) || strings.Contains(lower, "one pr per child")
	switch {
	case consolidate && !separate:
		return BundleDirectiveConsolidate
	case separate && !consolidate:
		return BundleDirectiveSeparate
	}
	return ""
}

// Bundle freeze (hivecommons/hive#22411).
//
// A held bundle is a living work package: it is re-evaluated at every lease
// renewal and late children of its root join it. A maintainer stops that
// growth with a freeze marker on the root:
//
//	<!-- hive:bundle freeze -->
//
// A frozen bundle keeps the children already delivered to its holder; a
// child filed after the freeze is offered as its own work instead. The
// marker is orthogonal to consolidate/separate, so a root can carry both.
// A later `<!-- hive:bundle unfreeze -->` lifts it: the last marker wins.

// BundleDirectiveFreeze is the maintainer instruction that stops a held
// bundle from growing.
const BundleDirectiveFreeze = "freeze"

var bundleFreezeMarkerRe = regexp.MustCompile(`<!--\s*hive:bundle\s+(freeze|unfreeze)\s*-->`)

// ParseBundleFreeze reports whether the root's text freezes its held bundle:
// true when the last freeze/unfreeze marker is a freeze.
func ParseBundleFreeze(body string) bool {
	markers := bundleFreezeMarkerRe.FindAllStringSubmatch(body, -1)
	if len(markers) == 0 {
		return false
	}
	return markers[len(markers)-1][1] == BundleDirectiveFreeze
}
