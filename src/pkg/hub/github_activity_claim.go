package hub

import (
	"strings"

	"github.com/hivecommons/hive/pkg/issueclaim"
)

// issueBodyHasClaimMarker reports whether an issue body carries the hive's
// claim marker: the canonical `hive:claim` comment (issueclaim.MarkerPrefix)
// or the legacy positional marker. The GitHub activity feed's snapshot flags
// claimed issues through it, so it reads the one shared literal instead of a
// hand copy (hivecommons/hive#29271). It lives here, not in
// github_activity.go, so that file stays inside its line-count ratchet
// baseline.
func issueBodyHasClaimMarker(body string) bool {
	return strings.Contains(body, issueclaim.MarkerPrefix) || strings.Contains(body, issueclaim.LegacyMarkerPrefix)
}
