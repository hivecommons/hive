package contributorqueue

import (
	"errors"
	"fmt"
	"regexp"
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

// MaxAgentIDLen bounds an agent identity.
const MaxAgentIDLen = 100

// agentIDPattern is the documented `<sponsor>/<name>` shape: two
// GitHub-login-like segments, no whitespace, colons or comment delimiters,
// so an identity can neither close the ledger marker early nor collide
// with another identity at ParseMarker's first colon.
var agentIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*/[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// ErrBadAgentID is an agent identity outside the `<sponsor>/<name>` shape.
var ErrBadAgentID = errors.New("contributorqueue: agent id must be <sponsor>/<name> using letters, digits, '.', '_' and '-'")

// ValidAgentID reports whether id has the `<sponsor>/<name>` shape every
// ledger marker and label write assumes.
func ValidAgentID(id string) bool {
	return len(id) <= MaxAgentIDLen && agentIDPattern.MatchString(id)
}

// Marker renders the ledger marker for agent with the given expiry.
func Marker(agent string, expiry time.Time) string {
	return fmt.Sprintf("%s %s:%s %s", MarkerPrefix, agent, expiry.UTC().Format(time.RFC3339), issueclaim.MarkerSuffix)
}

// ParseMarker reads the first ledger marker in body. The agent identity is
// `<sponsor>/<name>` (ValidAgentID); the expiry follows the first colon. A
// marker whose identity is malformed does not parse, so it can neither hold
// nor release an issue.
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
	if colon <= 0 || !ValidAgentID(record[:colon]) {
		return "", time.Time{}, false
	}
	expiry, err := time.Parse(time.RFC3339, strings.TrimSpace(record[colon+1:]))
	if err != nil {
		return "", time.Time{}, false
	}
	return record[:colon], expiry.UTC(), true
}

// ledgerStatus is the outcome a ledger comment records.
type ledgerStatus string

const (
	statusClaimed   ledgerStatus = "claimed"
	statusHeartbeat ledgerStatus = "heartbeat"
	statusSubmitted ledgerStatus = "submitted"
	statusReleased  ledgerStatus = "released"
	statusBlocked   ledgerStatus = "blocked"
	statusExpired   ledgerStatus = "expired"
)

// live reports whether the status describes a claim that still stands.
func (s ledgerStatus) live() bool { return s == statusClaimed || s == statusHeartbeat }

var markerDelimiters = strings.NewReplacer("<!--", "&lt;!--", "-->", "--&gt;")

// neutralise escapes HTML comment delimiters in caller-supplied text so a
// note, summary or reason spliced into a ledger comment cannot forge a
// `<!-- hive:claim -->` or contributor-claim marker that holder would then
// believe. The text still reads the same once GitHub renders it.
func neutralise(text string) string {
	return markerDelimiters.Replace(text)
}

// ledgerBody renders the ledger comment: the marker, then one line a person
// can read, then the agent's own words (note), when any, with comment
// delimiters neutralised.
func ledgerBody(agent string, expiry time.Time, status ledgerStatus, note string) string {
	var b strings.Builder
	b.WriteString(Marker(agent, expiry))
	b.WriteString("\n")
	if status.live() {
		fmt.Fprintf(&b, "🔒 Claimed by external agent `%s` through the contributor MCP. The claim lasts until %s and renews on heartbeat.",
			agent, expiry.UTC().Format(time.RFC3339))
	} else {
		fmt.Fprintf(&b, "🔓 Claim by external agent `%s` ended (%s) at %s.", agent, status, expiry.UTC().Format(time.RFC3339))
	}
	if note = strings.TrimSpace(neutralise(note)); note != "" {
		b.WriteString("\n\n")
		b.WriteString(note)
	}
	return b.String()
}

// holder returns who holds the issue at now: the newest live
// contributor-claim marker, the latest live `<!-- hive:claim -->` marker
// (issueclaim.Resolve), or an assignee, who parks the issue for as long as
// the assignment stands. ledgerID is the comment carrying the contributor
// marker, when the holder is an external agent. Ended markers are skipped,
// not stopped at: a race loser's withdrawn comment is newer than the
// winner's live one and must not shadow it.
func holder(is Issue, ttl time.Duration, now time.Time) (who string, ledgerID int64, ok bool) {
	for i := len(is.Comments) - 1; i >= 0; i-- {
		if agent, expiry, found := ParseMarker(is.Comments[i].Body); found && now.Before(expiry) {
			return agent, is.Comments[i].ID, true
		}
	}
	bodies := make([]string, 0, len(is.Comments)+1)
	bodies = append(bodies, is.Body)
	for _, c := range is.Comments {
		bodies = append(bodies, c.Body)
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

// staleClaim recognises an issue a writer that no longer runs left behind:
// it carries stage/020-claimed and the claimed-by label, its newest claim
// record is a contributor-claim marker, and no holder of any kind is live.
// A lapsed human or hive claim that wears the same label is not this
// package's to expire. The returned Claim names that marker (expired) so
// the caller can write the expiry into its ledger comment.
func staleClaim(is Issue, ttl time.Duration, now time.Time) (Claim, bool) {
	if Stage(is.Labels) != StageClaimed || !hasLabel(is.Labels, ClaimedByLabel) {
		return Claim{}, false
	}
	if _, _, held := holder(is, ttl, now); held {
		return Claim{}, false
	}
	for i := len(is.Comments) - 1; i >= 0; i-- {
		body := is.Comments[i].Body
		if agent, expiry, found := ParseMarker(body); found {
			return Claim{Ref: is.Ref, Agent: agent, ExpiresAt: expiry, LedgerID: is.Comments[i].ID}, true
		}
		if _, hive := issueclaim.ParseMarker(body); hive {
			// The newest claim record is the hive's own: not ours.
			return Claim{}, false
		}
	}
	return Claim{}, false
}
