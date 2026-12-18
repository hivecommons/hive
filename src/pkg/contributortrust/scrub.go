package contributortrust

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/hivecommons/hive/crux/logscrub"
)

// MaxNoteLength bounds a note an external agent attaches to a claim, a
// heartbeat or a blocked report before it reaches GitHub or the audit log.
const MaxNoteLength = 2000

// urlCredRE matches the userinfo of a URL that carries a password or a token
// as its user (scheme://user:secret@host).
var urlCredRE = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^\s/@:"']+(?::[^\s/@"']*)?@`)

// ScrubNote prepares agent-supplied free text for publication: control
// characters are removed, the text is truncated to MaxNoteLength, URL
// credentials are masked, and every credential shape crux/logscrub knows
// (GitHub tokens, AWS keys, bearer and Basic headers, JWTs, private keys) is
// replaced with a <redacted:kind> marker. It returns the text and how many
// spans it masked so the caller can tell the agent its note was changed.
func ScrubNote(text string) (string, int) {
	text = stripControls(text)
	if len(text) > MaxNoteLength {
		text = text[:MaxNoteLength]
	}
	n := 0
	if m := urlCredRE.FindAllStringIndex(text, -1); len(m) > 0 {
		n += len(m)
		text = urlCredRE.ReplaceAllString(text, "${1}<redacted:url-credentials>@")
	}
	text, counts := logscrub.ScrubStringCounted(text, logscrub.WithMarkers())
	for _, c := range counts {
		n += c
	}
	return strings.TrimSpace(text), n
}

// stripControls removes control characters other than tab and newline.
func stripControls(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}
