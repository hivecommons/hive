package contributorqueue

import (
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/issueclaim"
)

// MarkerPrefix opens the contributor MCP's claim ledger marker,
// `<!-- contributor-claim: <agent>:<expiry RFC3339> -->`. The ledger is one
// comment per claim, edited in place: a heartbeat moves the expiry forward,
// and an ended claim is written with its end time as the expiry so the
// marker reads as not live without a second marker format.
const MarkerPrefix = "<!-- contributor-claim:"

// Marker renders the ledger marker for agent with the given expiry.
func Marker(agent string, expiry time.Time) string {
	return fmt.Sprintf("%s %s:%s %s", MarkerPrefix, agent, expiry.UTC().Format(time.RFC3339), issueclaim.MarkerSuffix)
}

// ParseMarker reads the first ledger marker in body. The agent identity is
// `<sponsor>/<name>` without whitespace or colons; the expiry follows the
// first colon.
func ParseMarker(body string) (agent string, expiry time.Time, ok bool) {
	start := strings.Index(body, MarkerPrefix)
	if start < 0 {
		return "", time.Time{}, false
	}
	rest := body[start+len(MarkerPrefix):]
	end := strings.Index(rest, issueclaim.MarkerSuffix)
	if end < 0 {
		return "", time.Time{}, false
	}
	record := strings.TrimSpace(rest[:end])
	colon := strings.Index(record, ":")
	if colon <= 0 || strings.ContainsAny(record[:colon], " \t\n") {
		return "", time.Time{}, false
	}
	expiry, err := time.Parse(time.RFC3339, strings.TrimSpace(record[colon+1:]))
	if err != nil {
		return "", time.Time{}, false
	}
	return record[:colon], expiry.UTC(), true
}

// ledgerBody renders the ledger comment: the marker, then one line a person
// can read. status is "claimed", "heartbeat", "submitted", "released",
// "blocked" or "expired"; note is the agent's own words, when any.
func ledgerBody(agent string, expiry time.Time, status, note string) string {
	var b strings.Builder
	b.WriteString(Marker(agent, expiry))
	b.WriteString("\n")
	switch status {
	case "claimed", "heartbeat":
		fmt.Fprintf(&b, "🔒 Claimed by external agent `%s` through the contributor MCP. The claim lasts until %s and renews on heartbeat.",
			agent, expiry.UTC().Format(time.RFC3339))
	default:
		fmt.Fprintf(&b, "🔓 Claim by external agent `%s` ended (%s) at %s.", agent, status, expiry.UTC().Format(time.RFC3339))
	}
	if note = strings.TrimSpace(note); note != "" {
		b.WriteString("\n\n")
		b.WriteString(note)
	}
	return b.String()
}

// holder returns who holds the issue at now: the latest live
// contributor-claim marker, the latest live `<!-- hive:claim -->` marker
// (issueclaim.Resolve), or an assignee, who parks the issue for as long as
// the assignment stands. ledgerID is the comment carrying the contributor
// marker, when the holder is an external agent.
func holder(is Issue, ttl time.Duration, now time.Time) (who string, ledgerID int64, ok bool) {
	bodies := make([]string, 0, len(is.Comments)+1)
	bodies = append(bodies, is.Body)
	for _, c := range is.Comments {
		bodies = append(bodies, c.Body)
	}
	for i := len(is.Comments) - 1; i >= 0; i-- {
		agent, expiry, found := ParseMarker(is.Comments[i].Body)
		if !found {
			continue
		}
		if now.Before(expiry) {
			return agent, is.Comments[i].ID, true
		}
		break
	}
	if c, live := issueclaim.Resolve(bodies, is.Assignees, is.UpdatedAt, ttl, now); live {
		return c.Identity, 0, true
	}
	for _, login := range is.Assignees {
		if login = strings.TrimSpace(login); login != "" {
			return login, 0, true
		}
	}
	return "", 0, false
}
