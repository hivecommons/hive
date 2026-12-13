package spekmarker

import "strings"

// RenderMarker renders m in the same canonical form the package parses:
//
//	<!-- spek:publish name=<name> artifact_id=<id> target=<t> [task=<id>] [rfc=<url>] -->
//
// It is the writer side of Parse for the RFC-only publish path
// (hivecommons/hive#23567): only fields Parse understands are written back,
// in a fixed order, so nothing else a session put inside the marker
// survives. ok is false when m is not a marker Parse would accept or a
// value carries a character that could end or nest the HTML comment.
// Callers then leave the marker escaped.
func RenderMarker(m Marker) (string, bool) {
	switch m.Target {
	case TargetGitHub, TargetJira, TargetLinear:
	default:
		return "", false
	}
	if m.Name == "" || m.ArtifactID == "" {
		return "", false
	}
	fields := []struct{ key, val string }{
		{"name", m.Name},
		{"artifact_id", m.ArtifactID},
		{"target", m.Target},
		{"task", m.Task},
		{"rfc", m.RFC},
	}
	var b strings.Builder
	b.WriteString(markerPrefix)
	for _, f := range fields {
		if f.val == "" {
			continue
		}
		if !safeMarkerValue(f.val) {
			return "", false
		}
		b.WriteByte(' ')
		b.WriteString(f.key)
		b.WriteByte('=')
		b.WriteString(f.val)
	}
	b.WriteByte(' ')
	b.WriteString(markerSuffix)
	return b.String(), true
}

// safeMarkerValue reports whether v can sit in a marker as one bare token:
// printable ASCII with no whitespace, no quote, no angle bracket, no '!'
// and no "--", so it can neither split into a second field nor close or
// open an HTML comment.
func safeMarkerValue(v string) bool {
	if strings.Contains(v, "--") {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c <= ' ' || c > '~' {
			return false
		}
		switch c {
		case '<', '>', '!', '"', '\'', '`':
			return false
		}
	}
	return true
}
