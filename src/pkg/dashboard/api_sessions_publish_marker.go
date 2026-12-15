package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/spekmarker"
)

// sessionSpekMarkerPrefix is the opener spekmarker.Parse looks for.
const sessionSpekMarkerPrefix = "<!-- spek:publish"

// escapeSessionCommentOpeners escapes every HTML comment opener in text, so
// nothing in it reads as a hidden marker.
func escapeSessionCommentOpeners(text string) string {
	return strings.ReplaceAll(text, "<!--", "&lt;!--")
}

// keepSessionSpekMarker neutralises text the way the publish path always
// has, except for the first well-formed `<!-- spek:publish ... -->` marker
// (hivecommons/hive#23558). That one marker is spektacular's provenance: on
// the RFC it is what keeps the umbrella from being claimed, on a child it is
// what keeps the item on the "already specified" direct-fix path. It is not
// copied through: the hive parses it with spekmarker.Parse and writes back
// only the validated fields with spekmarker.Format, so the session cannot
// smuggle anything else inside it. Every other comment opener, a second
// spek marker and a malformed one included, stays escaped, so a session
// still cannot plant a `hive:` marker.
func keepSessionSpekMarker(text string) string {
	start, end, canonical, ok := findSessionSpekMarker(text)
	if !ok {
		return escapeSessionCommentOpeners(text)
	}
	return escapeSessionCommentOpeners(text[:start]) + canonical + escapeSessionCommentOpeners(text[end:])
}

// findSessionSpekMarker returns the byte span of the first spek marker in
// text that spekmarker.Parse accepts and spekmarker.Format can re-render,
// with its canonical form. It walks the markers the way Parse does: from
// each opener to the first `-->` after it.
func findSessionSpekMarker(text string) (start, end int, canonical string, ok bool) {
	offset := 0
	for {
		i := strings.Index(text[offset:], sessionSpekMarkerPrefix)
		if i < 0 {
			return 0, 0, "", false
		}
		start = offset + i
		j := strings.Index(text[start+len(sessionSpekMarkerPrefix):], "-->")
		if j < 0 {
			return 0, 0, "", false
		}
		end = start + len(sessionSpekMarkerPrefix) + j + len("-->")
		if m, parsed := spekmarker.Parse(text[start:end]); parsed {
			if out, formatted := spekmarker.Format(m); formatted {
				return start, end, out, true
			}
		}
		offset = end
	}
}
