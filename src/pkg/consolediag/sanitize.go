package consolediag

import (
	"regexp"
	"strings"

	"github.com/hivecommons/hive/crux/logread"
	"github.com/hivecommons/hive/crux/logscrub"
)

// URLCredentialsKind is the redaction kind for credentials embedded in a URL
// (scheme://user:secret@host).
const URLCredentialsKind = "url-credentials"

var (
	// ansiRE matches CSI and OSC escape sequences; the capture side already
	// normalizes them, so the hub only defends in depth.
	ansiRE = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[@-_]`)
	// urlCredRE matches the userinfo of a URL that carries a password or a
	// token as its user.
	urlCredRE = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^\s/@:"']+(?::[^\s/@"']*)?@`)
	keyRE     = regexp.MustCompile(`-----BEGIN[A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----[\s\S]*?(?:-----END[A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----|$)`)
)

// sanitize normalizes one console line and redacts credential material:
// terminal escape sequences and control characters are removed, then private
// keys, URL credentials, this hive's own secret values and every
// crux/logscrub credential shape are replaced with markers. It returns the
// text and how many spans it replaced.
func sanitize(text string, secrets *logread.SecretScrubber) (string, int) {
	text = stripControls(text)
	out, counts := scrub(text, secrets)
	n := 0
	for _, c := range counts {
		n += c
	}
	return out, n
}

func scrub(text string, secrets *logread.SecretScrubber) (string, map[string]int) {
	counts := map[string]int{}
	if keyRE.MatchString(text) {
		counts[logread.PrivateKeyKind] += len(keyRE.FindAllStringIndex(text, -1))
		text = keyRE.ReplaceAllString(text, "<redacted:"+logread.PrivateKeyKind+">")
	}
	if m := urlCredRE.FindAllStringIndex(text, -1); len(m) > 0 {
		counts[URLCredentialsKind] += len(m)
		text = urlCredRE.ReplaceAllString(text, "${1}<redacted:"+URLCredentialsKind+">@")
	}
	text, n := secrets.Replace(text)
	if n > 0 {
		counts[logread.SecretValueKind] += n
	}
	text, shaped := logscrub.ScrubStringCounted(text, logscrub.WithMarkers())
	for k, v := range shaped {
		counts[k] += v
	}
	return text, counts
}

func stripControls(text string) string {
	if strings.ContainsRune(text, 0x1b) {
		text = ansiRE.ReplaceAllString(text, "")
	}
	clean := true
	for _, r := range text {
		if (r < 0x20 && r != '\t') || r == 0x7f || r == 0x1b {
			clean = false
			break
		}
	}
	if clean {
		return text
	}
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range text {
		switch {
		case r == '\t':
			b.WriteRune(r)
		case r == '\n' || r == '\r':
			b.WriteByte(' ')
		case r < 0x20 || r == 0x7f:
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
