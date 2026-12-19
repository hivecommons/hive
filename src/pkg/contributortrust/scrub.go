package contributortrust

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/hivecommons/hive/crux/logscrub"
)

// MaxNoteLength bounds a note an external agent attaches to a claim, a
// heartbeat or a blocked report before it reaches GitHub or the audit log.
const MaxNoteLength = 2000

// urlCredRE matches the userinfo of a URL that carries a password or a token
// as its user (scheme://user:secret@host).
var urlCredRE = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^\s/@:"']+(?::[^\s/@"']*)?@`)

// ScrubNote prepares agent-supplied free text for publication: control
// characters other than tab and newline are removed, as are invisible format
// characters (bidi overrides, zero-width characters), URL credentials are masked, every credential shape
// crux/logscrub knows (GitHub tokens, AWS keys, bearer and Basic headers,
// JWTs, private keys) is replaced with a <redacted:kind> marker, and only
// then is the text truncated to MaxNoteLength on a rune boundary. Scrubbing
// before truncating means a secret that straddles the limit (a long PEM
// block, a token at byte 2000) is masked whole rather than cut to a prefix
// the patterns no longer match. It returns the text and how many spans it
// masked so the caller can tell the agent its note was changed.
func ScrubNote(text string) (string, int) {
	text = stripControls(text)
	n := 0
	if m := urlCredRE.FindAllStringIndex(text, -1); len(m) > 0 {
		n += len(m)
		text = urlCredRE.ReplaceAllString(text, "${1}<redacted:url-credentials>@")
	}
	text, counts := logscrub.ScrubStringCounted(text, logscrub.WithMarkers())
	for _, c := range counts {
		n += c
	}
	return strings.TrimSpace(truncateRunes(text, MaxNoteLength)), n
}

// truncateRunes cuts s to at most max bytes without splitting a UTF-8 rune.
func truncateRunes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// stripControls removes control characters other than tab and newline, and
// the invisible format and separator characters (Unicode Cf, Zl, Zp: bidi
// overrides such as U+202E, zero-width spaces and joiners, U+FEFF) that can
// make published text read differently from what it says. It matches
// hubactivity's cleanText.
func stripControls(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			return -1
		}
		return r
	}, s)
}
