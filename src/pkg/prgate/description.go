package prgate

import (
	"strings"
	"unicode/utf8"
)

// GitHub refuses a commit status whose description breaks either of two
// validations, both with HTTP 422 and nothing written:
//
//   - "Description doesn't accept 4-byte Unicode": any rune outside the Basic
//     Multilingual Plane, which includes the PR-type emoji 🐛, 🌱, 🚀 and 🏃
//     that PRTypeVerdict's summary carries ("Found 🐛 PR (bugfix)").
//   - "Description is too long (maximum is 140 characters)".
//
// StatusDescription is applied to every description the gate posts so neither
// can happen, whatever text a verdict carries.

// statusEllipsis ends a description cut to StatusDescriptionMax.
const statusEllipsis = "…"

// maxBMPRune is the last rune UTF-8 encodes in three bytes or fewer.
const maxBMPRune = 0xFFFF

// shortcodeOf maps each PR-type emoji to its shortcode, so a description
// that names a 4-byte emoji still says which one it was.
var shortcodeOf = func() map[rune]string {
	m := make(map[rune]string, len(prTypes))
	for _, t := range prTypes {
		r, _ := utf8.DecodeRuneInString(t.emoji)
		m[r] = t.code
	}
	return m
}()

// StatusDescription returns s as GitHub accepts it for a commit status
// description: every rune outside the BMP replaced (a PR-type emoji by its
// shortcode, anything else by U+FFFD), control characters replaced by a
// space, invalid UTF-8 replaced by U+FFFD, and the result cut to at most
// StatusDescriptionMax runes ending in an ellipsis. It is idempotent.
func StatusDescription(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r > maxBMPRune:
			if code, ok := shortcodeOf[r]; ok {
				b.WriteString(code)
			} else {
				b.WriteRune(utf8.RuneError)
			}
		case r < ' ' || r == 0x7F:
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	out := b.String()
	if utf8.RuneCountInString(out) <= StatusDescriptionMax {
		return out
	}
	keep := StatusDescriptionMax - utf8.RuneCountInString(statusEllipsis)
	runes := []rune(out)
	return strings.TrimRight(string(runes[:keep]), " ") + statusEllipsis
}

// ValidStatusDescription reports whether GitHub accepts s as a commit status
// description: at most StatusDescriptionMax runes, valid UTF-8, no rune
// outside the BMP.
func ValidStatusDescription(s string) bool {
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > StatusDescriptionMax {
		return false
	}
	for _, r := range s {
		if r > maxBMPRune {
			return false
		}
	}
	return true
}
