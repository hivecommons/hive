package contributorqueue

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/advisory"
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
	// statusWithdrawn is a race loser's comment: it never held the issue,
	// so it carries no hive:claim record at all (an ended record would be
	// newer than the winner's and shadow it in issueclaim.Latest).
	statusWithdrawn ledgerStatus = "withdrawn"
)

// live reports whether the status describes a claim that still stands.
func (s ledgerStatus) live() bool { return s == statusClaimed || s == statusHeartbeat }

var markerDelimiters = strings.NewReplacer("<!--", "&lt;!--", "-->", "--&gt;")

// neutralise escapes HTML comment delimiters in caller-supplied text so a
// note, summary or reason spliced into a ledger comment cannot forge a
// `<!-- hive:claim -->` or contributor-claim marker that holder would then
// believe. It also defuses @mentions: the hive's App posts the comment, so an
// agent's text must not notify a person or team under the App's name.
func neutralise(text string) string {
	return advisory.NeutralizeMentions(markerDelimiters.Replace(text))
}

// ledgerBody renders the ledger comment: the contributor-claim marker,
// the canonical `<!-- hive:claim kind=contributor -->` record the hive's
// own claim readers understand, then one line a person can read, then the
// agent's own words (note), when any, with comment delimiters and @mentions
// neutralised.
//
// The hive:claim record is what makes the claim visible to the rest of the
// hive: the issue stage reconciler (pkg/github issue_claims.go) builds its
// claim fact from that marker in App-authored comments, so without it a
// claim at stage/020 would be derived back to 010. A live claim records
// at=<this write> until=<expiry>, so the hive's TTL clamp (at + ttl) never
// shortens a heartbeated claim; an ended claim records until=at so it reads
// as lapsed and shadows any older record; a withdrawn race loser records
// none.
func ledgerBody(agent string, at, expiry time.Time, status ledgerStatus, note string) string {
	var b strings.Builder
	b.WriteString(Marker(agent, expiry))
	b.WriteString("\n")
	switch {
	case status.live():
		b.WriteString(hiveClaimRecord(agent, at, expiry))
		b.WriteString("\n")
		fmt.Fprintf(&b, "🔒 Claimed by external agent `%s` through the contributor MCP. The claim lasts until %s and renews on heartbeat.",
			agent, expiry.UTC().Format(time.RFC3339))
	case status == statusWithdrawn:
		fmt.Fprintf(&b, "🔓 Claim by external agent `%s` withdrawn at %s.", agent, expiry.UTC().Format(time.RFC3339))
	default:
		b.WriteString(hiveClaimRecord(agent, expiry, expiry))
		b.WriteString("\n")
		fmt.Fprintf(&b, "🔓 Claim by external agent `%s` ended (%s) at %s.", agent, status, expiry.UTC().Format(time.RFC3339))
	}
	if note = strings.TrimSpace(neutralise(note)); note != "" {
		b.WriteString("\n\n")
		b.WriteString(note)
	}
	return b.String()
}

// hiveClaimRecord is the canonical issueclaim marker for an external
// agent's claim. kind=contributor maps to hive/claimed-by-human in
// pkg/claims, the label Claim itself writes.
func hiveClaimRecord(agent string, at, until time.Time) string {
	return fmt.Sprintf("%s who=%s kind=contributor at=%s until=%s %s", issueclaim.MarkerPrefix, agent,
		at.UTC().Format(time.RFC3339), until.UTC().Format(time.RFC3339), issueclaim.MarkerSuffix)
}

// trustedLedgerComment reports whether c may carry a contributor marker: the
// relay posts the claim ledger, so a marker in anyone else's comment must not
// hold an issue or move its stage labels.
func trustedLedgerComment(c Comment, ledgerAuthor string) bool {
	if strings.TrimSpace(ledgerAuthor) == "" {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(c.Author), ledgerAuthor)
}

// ledgerStarted reads the start instant of the canonical hive:claim record
// embedded in a contributor ledger comment. It is the marker's own `at`,
// which every heartbeat rewrites, so it orders the claim against a person's
// claim written into the hive's single, edited-in-place ledger comment.
func ledgerStarted(body string) (time.Time, bool) {
	if m, ok := issueclaim.ParseMarker(body); ok {
		return m.StartedAt.UTC(), true
	}
	return time.Time{}, false
}

// holder returns who holds the issue at now: whichever is newer of the
// newest live contributor-claim marker the relay wrote and the latest live
// hive claim (issueclaim.Latest over the App-authored comments without a
// contributor marker), else an assignee, who parks the issue for as long as
// the assignment stands. ledgerID is the comment carrying the contributor
// marker, when the holder is an external agent.
//
// Ended markers are skipped, not stopped at: a race loser's withdrawn comment
// is newer than the winner's live one and must not shadow it.
//
// Claims are ordered by the marker's own start instant, not by comment
// position: the hive writes its claims by editing one long-lived ledger
// comment, so a person claiming after an agent keeps an older comment index
// and would otherwise be ranked older than the agent's newer ledger comment.
// Comment position is only the tie-break when both records start at the same
// instant, and the fallback when a contributor ledger comment carries no
// hive:claim record to read.
func holder(is Issue, ttl time.Duration, ledgerAuthor string, now time.Time) (who string, ledgerID int64, ok bool) {
	ledgerIdx := -1
	var ledgerAgent string
	var ledgerStart time.Time
	for i := len(is.Comments) - 1; i >= 0; i-- {
		c := is.Comments[i]
		if !trustedLedgerComment(c, ledgerAuthor) {
			continue
		}
		agent, expiry, found := ParseMarker(c.Body)
		if !found {
			continue
		}
		if start, ok := ledgerStarted(c.Body); ok {
			ledgerStart = start
			// The record's own start bounds the marker: no claim can name a
			// lifetime longer than the TTL measured from its last write, so
			// a far-future expiry on the marker cannot park the issue.
			if expiry.After(start.Add(ttl)) {
				expiry = start.Add(ttl)
			}
		}
		if now.Before(expiry) {
			ledgerIdx, ledgerAgent = i, agent
			break
		}
	}
	// Hive claims outside the contributor ledger, with the comment index
	// each sits at. Only comments by the hive's App bot (ledgerAuthor) are
	// read, as the hive's own claim reader does: every legitimate hive:claim
	// is App-authored, so one from any other account is a forgery that must
	// neither hold an issue nor displace a live claim. The issue body is
	// not read for the same reason (its author is whoever filed it). The
	// relay's own ledger comment is excluded: its embedded record is read
	// through the marker above, and counting it twice would let it outrank
	// a person's claim.
	var bodies []string
	var pos []int
	for i, c := range is.Comments {
		if !trustedLedgerComment(c, ledgerAuthor) {
			continue
		}
		if _, _, found := ParseMarker(c.Body); found {
			continue
		}
		bodies = append(bodies, c.Body)
		pos = append(pos, i)
	}
	if c, found := issueclaim.Latest(bodies, ttl); found && c.Live(now) {
		hivePos := -1
		for j := len(bodies) - 1; j >= 0; j-- {
			if m, ok := issueclaim.ParseMarker(bodies[j]); ok && m.Identity == c.Identity && m.StartedAt.Equal(c.StartedAt) {
				hivePos = pos[j]
				break
			}
		}
		switch {
		case ledgerIdx < 0:
			return c.Identity, 0, true
		case !ledgerStart.IsZero() && !c.StartedAt.Equal(ledgerStart):
			if c.StartedAt.After(ledgerStart) {
				return c.Identity, 0, true
			}
		case hivePos > ledgerIdx:
			return c.Identity, 0, true
		}
	}
	if ledgerIdx >= 0 {
		return ledgerAgent, is.Comments[ledgerIdx].ID, true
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
func staleClaim(is Issue, ttl time.Duration, ledgerAuthor string, now time.Time) (Claim, bool) {
	if Stage(is.Labels) != StageClaimed || !hasLabel(is.Labels, ClaimedByLabel) {
		return Claim{}, false
	}
	if _, _, held := holder(is, ttl, ledgerAuthor, now); held {
		return Claim{}, false
	}
	for i := len(is.Comments) - 1; i >= 0; i-- {
		body := is.Comments[i].Body
		if agent, expiry, found := ParseMarker(body); found {
			if !trustedLedgerComment(is.Comments[i], ledgerAuthor) {
				// A contributor marker only counts in the relay's own
				// comment; one forged by another account is ignored here as
				// it is in holder.
				continue
			}
			return Claim{Ref: is.Ref, Agent: agent, ExpiresAt: expiry, LedgerID: is.Comments[i].ID}, true
		}
		if _, hive := issueclaim.ParseMarker(body); hive {
			if !trustedLedgerComment(is.Comments[i], ledgerAuthor) {
				// holder ignores a hive:claim from any other account, so
				// it must not pin the issue as "not ours" here either.
				continue
			}
			// The newest claim record is the hive's own: not ours.
			return Claim{}, false
		}
	}
	return Claim{}, false
}
