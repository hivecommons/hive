package skin

import (
	"strconv"
	"strings"
)

// CompareVersions orders two semantic versions (the metadata.version format
// Check validates): negative when a < b, 0 when equal, positive when a > b.
// Prerelease and build suffixes are compared lexically after the numeric
// triple, which is enough for marketplace update decisions — the hub and the
// spoke only need "is this published version newer than the installed one",
// not full semver precedence for exotic tags. Unparseable versions sort as
// equal to anything (CompareVersions(a, b) == 0), so a malformed version never
// triggers an update; Validate rejects those before they can be published.
func CompareVersions(a, b string) int {
	pa, sa := splitVersion(a)
	pb, sb := splitVersion(b)
	for i := 0; i < 3; i++ {
		if d := pa[i] - pb[i]; d != 0 {
			return d
		}
	}
	switch {
	case sa == sb:
		return 0
	case sa == "":
		return 1 // a release outranks its prerelease
	case sb == "":
		return -1
	default:
		return strings.Compare(sa, sb)
	}
}

// splitVersion returns the major/minor/patch triple and the raw suffix
// (prerelease or build) of v, or three -1 values when v is not a version.
func splitVersion(v string) ([3]int, string) {
	var out [3]int
	core, suffix, _ := strings.Cut(v, "-")
	core, build, hasBuild := strings.Cut(core, "+")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return [3]int{-1, -1, -1}, ""
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || (len(p) > 1 && p[0] == '0') {
			return [3]int{-1, -1, -1}, ""
		}
		out[i] = n
	}
	if hasBuild {
		if suffix != "" {
			suffix += "-" + build
		} else {
			suffix = build
		}
	}
	return out, suffix
}
