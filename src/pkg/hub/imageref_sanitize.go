package hub

import (
	"strings"
)

// sanitizeImageRef sanitizes a container image reference reported by a spoke.
//
// This is DELIBERATELY separate from sanitizeHeartbeatField rather than a
// widening of it. That allowlist is applied to roughly a dozen fields — hive
// IDs, versions, branches, governor mode, owner, agent names and states,
// leaderboard usernames — none of which may legally contain a colon, so
// admitting one globally would loosen all of them at once to fix a single
// field.
//
// An image ref is the one heartbeat field where a colon is structural: it
// separates repo from tag ("hive:v2-latest"), introduces a digest algorithm
// ("@sha256:..."), and delimits a registry port ("registry:5000/..."). The
// shared sanitizer stripped it, turning "ghcr.io/hivecommons/hive:v2-latest"
// into "ghcr.io/hivecommons/hivev2-latest" — a ref with no tag separator,
// which the pinned-image drift rule then reported as a CRITICAL pin on eleven
// perfectly healthy rolling hives.
//
// The allowlist is exactly the character set legal in an OCI reference:
// alphanumerics plus the "-_./" of a repository path, ":" for tag/port/digest
// algorithm, and "@" for a digest. Everything else — quotes, angle brackets,
// whitespace, control characters — is still dropped, so a hostile spoke cannot
// inject markup into a hub-rendered string.
func sanitizeImageRef(s string) string {
	var b strings.Builder
	for _, c := range s {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '/' || c == ':' || c == '@' {
			b.WriteRune(c)
		}
	}
	return b.String()
}

// sanitizeImageDigest sanitizes a spoke-reported running image digest
// (#26127). Unlike an image ref, a digest is a closed shape — "sha256:" plus
// exactly 64 hex characters — so the whole value is VALIDATED rather than
// filtered character by character: a truncated, mangled or hostile value
// becomes empty instead of a plausible-looking digest. Empty means the spoke
// reported nothing usable, which every consumer reads as no-signal.
func sanitizeImageDigest(s string) string {
	d := strings.ToLower(strings.TrimSpace(s))
	if d == "" {
		return ""
	}
	// A spoke may report the full pullable form "repo@sha256:…"; the digest
	// is everything after the last "@".
	if at := strings.LastIndex(d, "@"); at >= 0 {
		d = d[at+1:]
	}
	const prefix = "sha256:"
	if !strings.HasPrefix(d, prefix) {
		return ""
	}
	hex := d[len(prefix):]
	if len(hex) != 64 {
		return ""
	}
	for i := 0; i < len(hex); i++ {
		c := hex[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return ""
		}
	}
	return d
}
