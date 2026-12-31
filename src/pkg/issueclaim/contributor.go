package issueclaim

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// The contributor MCP's claim ledger marker (hivecommons/hive#29271):
//
//	<!-- contributor-claim: <agent>:<expiry RFC3339> -->
//
// pkg/contributorqueue writes it and pkg/hivelitequeue reads it back to decide
// what is still offerable, so the two must share one prefix and one parser.
// contributorqueue imports hivelitequeue, so neither can own the format;
// this leaf package, which both already import for MarkerSuffix, does.

// ContributorMarkerPrefix opens the contributor MCP's claim ledger marker.
// The ledger is one comment per claim, edited in place: a heartbeat moves the
// expiry forward, and an ended claim is written with its end time as the
// expiry so the marker reads as not live without a second marker format.
const ContributorMarkerPrefix = "<!-- contributor-claim:"

// MaxContributorAgentIDLen bounds a contributor agent identity.
const MaxContributorAgentIDLen = 100

// contributorAgentIDPattern is the documented `<sponsor>/<name>` shape: two
// GitHub-login-like segments, no whitespace, colons or comment delimiters,
// so an identity can neither close the ledger marker early nor collide with
// another identity at ParseContributorMarker's first colon.
var contributorAgentIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*/[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// ValidContributorAgentID reports whether id has the `<sponsor>/<name>`
// shape every contributor ledger marker and label write assumes.
func ValidContributorAgentID(id string) bool {
	return len(id) <= MaxContributorAgentIDLen && contributorAgentIDPattern.MatchString(id)
}

// ContributorMarker renders the contributor ledger marker for agent with the
// given expiry.
func ContributorMarker(agent string, expiry time.Time) string {
	return fmt.Sprintf("%s %s:%s %s", ContributorMarkerPrefix, agent, expiry.UTC().Format(time.RFC3339), MarkerSuffix)
}

// ParseContributorMarker reads the first contributor ledger marker in body.
// The agent identity is `<sponsor>/<name>` (ValidContributorAgentID); the
// expiry follows the first colon. A marker whose identity is malformed does
// not parse, so it can neither hold nor release an issue — for the writer
// and every reader alike.
func ParseContributorMarker(body string) (agent string, expiry time.Time, ok bool) {
	start := strings.Index(body, ContributorMarkerPrefix)
	if start < 0 {
		return "", time.Time{}, false
	}
	rest := body[start+len(ContributorMarkerPrefix):]
	end := strings.Index(rest, MarkerSuffix)
	if end < 0 {
		return "", time.Time{}, false
	}
	record := strings.TrimSpace(rest[:end])
	colon := strings.Index(record, ":")
	if colon <= 0 || !ValidContributorAgentID(record[:colon]) {
		return "", time.Time{}, false
	}
	expiry, err := time.Parse(time.RFC3339, strings.TrimSpace(record[colon+1:]))
	if err != nil {
		return "", time.Time{}, false
	}
	return record[:colon], expiry.UTC(), true
}
