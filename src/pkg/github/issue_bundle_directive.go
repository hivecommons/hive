package github

import (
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
