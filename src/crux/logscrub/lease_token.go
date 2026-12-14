package logscrub

import (
	"regexp"
	"sort"
	"strings"
)

// The task MCP launch token (taskmcp.LeaseTokenPrefix, "hive_mcp_v1") is the
// credential a Claude agent's launch command carries in its --mcp-config URL,
// and the launch command is typed into the agent's pane. A pane breaks a long
// line into rows, so the token can be split at any column and a pattern
// applied line by line would leave the wrapped rest of the token, signature
// included, in clear text. RedactLeaseTokens matches over the text with its
// line breaks removed and replaces each whole token, line breaks and all, with
// one marker.

// leaseTokenRedactor matches one whole launch token: prefix "." payload "."
// signature. The signature is an unpadded base64url HMAC-SHA256, so it is at
// most 43 characters; capping it keeps a match from running on into whatever
// follows a token that a pane cut off. The signature part is optional so the
// payload alone still matches.
var leaseTokenRedactor = regexp.MustCompile(`hive_mcp_v1\.[A-Za-z0-9_-]+(?:\.[A-Za-z0-9_-]{0,43})?`)

// leaseTokenTailRedactor matches the rest of a launch token at the very top of
// an excerpt that starts inside one. A Claude launch line carries the token as
// the last query parameter of the URL in its --mcp-config document, so the
// token is always followed by the document's closing `"}}}'`.
var leaseTokenTailRedactor = regexp.MustCompile(`^\s{0,4}[A-Za-z0-9_.-]{8,}"\}\}\}'`)

// redactedLeaseToken is the marker left in place of a launch token.
const redactedLeaseToken = "[REDACTED]"

// RedactLeaseTokens masks every task MCP launch token in s, including one the
// pane wrapped over several lines and the remainder of one an excerpt cut off
// at its top.
func RedactLeaseTokens(s string) string {
	// No cheap Contains gate: a narrow pane wraps the token so finely that
	// even its prefix and its closing anchor are split across rows, so the
	// text has to be joined and matched to know whether a token is there.
	if !strings.ContainsAny(s, "\r\n") {
		matches := leaseTokenRedactor.FindAllStringIndex(s, -1)
		if m := leaseTokenTailRedactor.FindStringIndex(s); m != nil {
			matches = append(matches, m)
		}
		return replaceLeaseTokenSpans(s, matches)
	}
	// Match over the text with line breaks removed, then map each match back
	// onto the original bytes so the replacement covers the wrapped rows too.
	joined := make([]byte, 0, len(s))
	pos := make([]int, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' || s[i] == '\r' {
			continue
		}
		joined = append(joined, s[i])
		pos = append(pos, i)
	}
	matches := leaseTokenRedactor.FindAllIndex(joined, -1)
	if m := leaseTokenTailRedactor.FindIndex(joined); m != nil {
		matches = append(matches, m)
	}
	if len(matches) == 0 {
		return s
	}
	// Translate the joined-text indexes back into indexes of s.
	for i, m := range matches {
		matches[i] = []int{pos[m[0]], pos[m[1]-1] + 1}
	}
	return replaceLeaseTokenSpans(s, matches)
}

// replaceLeaseTokenSpans replaces each [start,end) span of s with one redaction
// marker. Spans may overlap (a wrapped-token match and a tail match can share
// bytes); an overlapping span extends the redaction rather than emitting a
// second marker inside it.
func replaceLeaseTokenSpans(s string, matches [][]int) string {
	if len(matches) == 0 {
		return s
	}
	spans := make([][2]int, len(matches))
	for i, m := range matches {
		spans[i] = [2]int{m[0], m[1]}
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i][0] < spans[j][0] })
	var b strings.Builder
	last := 0
	for _, sp := range spans {
		if sp[0] < last {
			// Inside (or overlapping) the previous span: already redacted, at
			// most extend it.
			if sp[1] > last {
				last = sp[1]
			}
			continue
		}
		b.WriteString(s[last:sp[0]])
		b.WriteString(redactedLeaseToken)
		last = sp[1]
	}
	b.WriteString(s[last:])
	return b.String()
}
