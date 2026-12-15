package upstreamwatch

import "strings"

// prRefPrefix and releaseRefPrefix open the two dedupe-key shapes a recorded
// ref can take ("upstream#<pr>" / "release:<tag>").
const (
	prRefPrefix      = "upstream#"
	releaseRefPrefix = "release:"
	commitRefPrefix  = "commits:"
)

// UpstreamRef renders a stored ref in its upstream-qualified, human-readable
// form: "owner/repo#123" for a PR and "owner/repo@<tag>" for a release. It is
// MarkerRef's counterpart for a ref read back out of the store, where the
// original Item is long gone. An empty upstream, PR number or tag yields an
// empty string: a partial ref names nothing a reader can follow.
func UpstreamRef(upstream, ref string) string {
	upstream = strings.TrimSpace(upstream)
	if upstream == "" {
		return ""
	}
	switch {
	case strings.HasPrefix(ref, releaseRefPrefix):
		tag := strings.TrimPrefix(ref, releaseRefPrefix)
		if tag == "" {
			return ""
		}
		return upstream + "@" + tag
	case strings.HasPrefix(ref, commitRefPrefix):
		branch := strings.TrimPrefix(ref, commitRefPrefix)
		if branch == "" {
			return ""
		}
		return upstream + "@" + branch
	case strings.HasPrefix(ref, prRefPrefix):
		num := strings.TrimPrefix(ref, prRefPrefix)
		if num == "" {
			return ""
		}
		return upstream + "#" + num
	default:
		return ""
	}
}

// UpstreamURL is the GitHub URL for a stored ref: the upstream pull request
// for "upstream#<pr>", the release page for "release:<tag>". Empty when the
// upstream or the ref shape is unknown.
func UpstreamURL(upstream, ref string) string {
	upstream = strings.TrimSpace(upstream)
	if upstream == "" {
		return ""
	}
	switch {
	case strings.HasPrefix(ref, releaseRefPrefix):
		tag := strings.TrimPrefix(ref, releaseRefPrefix)
		if tag == "" {
			return ""
		}
		return "https://github.com/" + upstream + "/releases/tag/" + tag
	case strings.HasPrefix(ref, commitRefPrefix):
		branch := strings.TrimPrefix(ref, commitRefPrefix)
		if branch == "" {
			return ""
		}
		return "https://github.com/" + upstream + "/tree/" + branch
	case strings.HasPrefix(ref, prRefPrefix):
		num := strings.TrimPrefix(ref, prRefPrefix)
		if num == "" {
			return ""
		}
		return "https://github.com/" + upstream + "/pull/" + num
	default:
		return ""
	}
}

// DiffURL is the upstream patch a porting agent reads before it starts: the
// `.diff` sibling of the upstream pull request URL. A release has no diff, so
// the result is empty for a release ref — the caller must treat empty as "no
// patch to offer" rather than guessing one.
func DiffURL(upstream, ref string) string {
	if !strings.HasPrefix(ref, prRefPrefix) {
		return ""
	}
	url := UpstreamURL(upstream, ref)
	if url == "" {
		return ""
	}
	return url + ".diff"
}

// ParseMarkerRef extracts the upstream-qualified ref from the hidden marker a
// filed fork issue carries ("<!-- upstream-ref: owner/repo#123 -->"), so a
// consumer holding only the issue body — the kick builder, for instance — can
// recover which upstream change the issue is about. It returns false when the
// body carries no well-formed marker.
func ParseMarkerRef(body string) (string, bool) {
	start := strings.Index(body, markerPrefix)
	if start < 0 {
		return "", false
	}
	rest := body[start+len(markerPrefix):]
	end := strings.Index(rest, markerSuffix)
	if end < 0 {
		return "", false
	}
	ref := strings.TrimSpace(rest[:end])
	if ref == "" {
		return "", false
	}
	return ref, true
}

// MarkerDiffURL is the upstream patch URL for an upstream-qualified marker ref
// ("owner/repo#123"). It is empty for a release marker ("owner/repo@<tag>"),
// which has no diff, and for anything that is not a well-formed marker ref.
func MarkerDiffURL(markerRef string) string {
	upstream, num, ok := strings.Cut(strings.TrimSpace(markerRef), "#")
	if !ok || num == "" {
		return ""
	}
	if _, _, ok := SplitRepo(upstream); !ok {
		return ""
	}
	if strings.ContainsAny(num, "/#@ ") {
		return ""
	}
	return "https://github.com/" + upstream + "/pull/" + num + ".diff"
}

// MarkerStoredRef splits an upstream-qualified marker ref ("owner/repo#123"
// or "owner/repo@<tag>", as ParseMarkerRef returns it) into the upstream and
// the stored ref ("upstream#123" / "release:<tag>") the state is keyed by.
// ok is false for anything that is not a well-formed marker ref.
func MarkerStoredRef(markerRef string) (upstream, ref string, ok bool) {
	markerRef = strings.TrimSpace(markerRef)
	i := strings.IndexAny(markerRef, "#@")
	if i <= 0 {
		return "", "", false
	}
	upstream, rest := markerRef[:i], markerRef[i+1:]
	if _, _, ok := SplitRepo(upstream); !ok || rest == "" || strings.ContainsAny(rest, " \t\r\n") {
		return "", "", false
	}
	if markerRef[i] == '@' {
		return upstream, releaseRefPrefix + rest, true
	}
	if strings.Trim(rest, "0123456789") != "" {
		return "", "", false
	}
	return upstream, prRefPrefix + rest, true
}
