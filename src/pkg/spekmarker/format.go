package spekmarker

import "strings"

// Format renders m as the canonical publish marker:
//
//	<!-- spek:publish name=<name> artifact_id=<id> target=<t> [task=<id>] [rfc=<url>] -->
//
// It is how the hive re-emits a marker it parsed from text it does not
// trust (hivecommons/hive#23558): only the fields Parse understood are
// written back, in a fixed order, so nothing else from the source survives.
// ok is false when m is not a marker Parse would accept or when a value
// carries a character that could end or nest the HTML comment; callers then
// keep the source neutralised instead.
func Format(m Marker) (string, bool) {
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
		if !safeValue(f.val) {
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

// safeValue reports whether v can sit in a marker as one bare token:
// printable ASCII with no whitespace, no quote, no angle bracket, no '!'
// and no "--", so it can neither split into a second field nor close or
// open an HTML comment.
func safeValue(v string) bool {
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
