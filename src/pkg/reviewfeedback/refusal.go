package reviewfeedback

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/crux/logscrub"
)

const (
	// refusedReplyReason is the needs-human reason for refused replies; a
	// draft recorded without a refusal reason still renders with it.
	refusedReplyReason = "the hive's proxy refused the reply, so it was not posted"
	// refusalReasonRunes bounds one refusal reason in the note and the log.
	refusalReasonRunes = 200
	// maxListedRefusalReasons bounds the distinct reasons one note lists.
	maxListedRefusalReasons = 3
	// reviewThreadRefusalPrefix opens the proxy's review-thread gate refusal
	// (crux/proxy reviewThreadRefusalText); "refused the reply (...)" says it.
	reviewThreadRefusalPrefix = "review-thread write refused: "
)

var (
	urlUserinfo     = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)[^/\s@"']+@`)
	credentialQuery = regexp.MustCompile(`(?i)([?&](?:access_token|token|client_secret|password|sig|signature|key)=)[^&\s"')]+`)
)

// WithheldReplyBody replaces a draft the proxy refused because it contained
// a credential-shaped string: the draft is never stored or quoted, but the
// needs-human note still tells a person a reply was refused
// (GHSA-5jfc-9x64-jv63).
const WithheldReplyBody = "reply withheld: the proxy refused it because it contained a credential-shaped string"

// credentialShapeRefusalPrefix opens the proxy's credential-shape guard
// refusal (crux/proxy inspectGitHubWriteEgress): "credential shape in write
// body: <category>".
const credentialShapeRefusalPrefix = "credential shape in write body"

// RedactReplyBody is the body RecordBlockedReply keeps for a refused reply:
// the drafted text scrubbed of credential shapes, or WithheldReplyBody when
// the refusal was the credential guard itself, or when a shape survives the
// scrub. A draft is quoted in a public PR comment by the needs-human note,
// so it must never carry a credential the proxy would have blocked
// (GHSA-5jfc-9x64-jv63).
func RedactReplyBody(body, reason string) string {
	if strings.HasPrefix(strings.TrimSpace(reason), credentialShapeRefusalPrefix) {
		return WithheldReplyBody
	}
	scrubbed := logscrub.ScrubString(body)
	scrubbed = urlUserinfo.ReplaceAllString(scrubbed, "${1}[REDACTED]@")
	scrubbed = credentialQuery.ReplaceAllString(scrubbed, "${1}[REDACTED]")
	if _, found := logscrub.FindSecret(scrubbed); found {
		return WithheldReplyBody
	}
	return scrubbed
}

// RefusalReason reduces the reason the proxy gave for refusing a reply to one
// line a person can read in the needs-human note and the log: credentials
// (tokens, URL userinfo, credential query parameters) are masked, whitespace
// is collapsed, and only the first sentence is kept, since what follows is
// instructions for the agent ("Do NOT retry ..."). "" stays "".
func RefusalReason(raw string) string {
	s := logscrub.ScrubString(raw)
	s = urlUserinfo.ReplaceAllString(s, "${1}[REDACTED]@")
	s = credentialQuery.ReplaceAllString(s, "${1}[REDACTED]")
	s = strings.Join(strings.Fields(s), " ")
	s = strings.TrimPrefix(s, reviewThreadRefusalPrefix)
	if i := strings.Index(s, ". "); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSuffix(s, ".")
	return truncate(s, refusalReasonRunes)
}

// RefusalReasons returns the distinct refusal reasons of drafts in the order
// first seen, capped at maxListedRefusalReasons with a "N more" entry.
func RefusalReasons(drafts []ReplyDraft) []string {
	var reasons []string
	seen := map[string]bool{}
	for _, d := range drafts {
		r := d.Reason // reduced by RefusalReason when it was recorded
		if r == "" || seen[r] {
			continue
		}
		seen[r] = true
		reasons = append(reasons, r)
	}
	if extra := len(reasons) - maxListedRefusalReasons; extra > 0 {
		reasons = append(reasons[:maxListedRefusalReasons], strconv.Itoa(extra)+" more")
	}
	return reasons
}

// RefusedReplyReason is the needs-human reason for drafts the proxy refused:
// "the hive's proxy refused the reply (<reasons>), so it was not posted", or
// without the parenthesis when no draft kept a reason (drafts recorded
// before reasons were).
func RefusedReplyReason(drafts []ReplyDraft) string {
	reasons := RefusalReasons(drafts)
	if len(reasons) == 0 {
		return refusedReplyReason
	}
	return "the hive's proxy refused the reply (" + strings.Join(reasons, "; ") + "), so it was not posted"
}
