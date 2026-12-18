package datajanitor

import (
	"io/fs"
	"path/filepath"
	"strings"
)

// DefaultProtectedPaths lists what the janitor must never remove, whatever a
// rule selects: config, credentials, beads, the knowledge store, vaults and
// hub-delivered state. A candidate is refused when it equals one of these,
// sits inside one, or contains one.
func DefaultProtectedPaths(dataRoot string) []string {
	j := func(p ...string) string { return filepath.Join(append([]string{dataRoot}, p...)...) }
	return []string{
		j("hive.yaml"),
		j("config.env"),
		j(".hive"),
		j("agent-configs"),
		j("secrets"),
		j("vaults"),
		j("beads"),
		j("knowledge"),
		j("policies"),
		j("saas"),
		j("skills"),
		j("snapshots"),
		j("contributors"),
		j("gh-app-key.pem"),
		j("gh-user-token"),
		j("copilot-user-token"),
		j("proxy-ca.pem"),
		j("webhook-relay.key"),
		j("hive-id"),
		// Shared crux state that lives beside the agent workspaces.
		j("agents", "sandbox"),
		j("agents", "sandbox-runs"),
		j("agents", "sandbox-review-spools"),
		j("agents", "gates"),
		j("agents", "runs"),
		j("agents", "signals"),
		j("agents", "checkouts"),
		// CLI credentials and settings on the shared HOME.
		j("home", ".claude", ".credentials.json"),
		j("home", ".claude.json"),
		j("home", ".config"),
		j("home", ".codex"),
		j("home", ".gemini"),
		j("home", ".ssh"),
		j("home", ".gitconfig"),
		j("home", ".git-credentials"),
	}
}

// credentialNames are file names that hold secrets wherever they appear. The
// orphan rule refuses to remove a directory that contains one, so a deleted
// agent's credentials are left for an operator to handle rather than erased.
var credentialNames = map[string]bool{
	".credentials.json": true,
	"auth.json":         true,
	".git-credentials":  true,
	"gh-user-token":     true,
	"hosts.yml":         true,
	"id_rsa":            true,
	"id_ed25519":        true,
}

// credentialSuffixes complete credentialNames for key material.
var credentialSuffixes = []string{".pem", ".key", ".keyring"}

// isCredentialName reports whether a file name looks like key material.
func isCredentialName(name string) bool {
	if credentialNames[name] {
		return true
	}
	for _, s := range credentialSuffixes {
		if strings.HasSuffix(name, s) {
			return true
		}
	}
	return false
}

// guard decides whether a selected path may be removed.
type guard struct {
	root       string
	protected  []string
	referenced []string
	// carveOuts are directories below a protected path that a rule may still
	// remove files from (Codex session logs under the protected .codex).
	carveOuts []string
}

func newGuard(s Settings) guard {
	clean := func(in []string) []string {
		out := make([]string, 0, len(in))
		for _, p := range in {
			if p != "" {
				out = append(out, filepath.Clean(p))
			}
		}
		return out
	}
	return guard{root: filepath.Clean(s.DataRoot), protected: clean(s.ProtectedPaths), referenced: clean(s.ReferencedPrefix),
		carveOuts: clean(expandGlobs(s.CodexSessionDirs))}
}

// within reports whether path equals base or is below it.
func within(path, base string) bool {
	return path == base || strings.HasPrefix(path, base+string(filepath.Separator))
}

// carvedOut reports whether p lies strictly inside a carve-out directory that
// is itself inside the protected path pp. The carve-out directory is not
// removable, only what it holds.
func (g guard) carvedOut(p, pp string) bool {
	for _, c := range g.carveOuts {
		if p != c && within(p, c) && within(c, pp) && c != pp {
			return true
		}
	}
	return false
}

// allow returns "" when path may be removed, otherwise the reason it may not.
func (g guard) allow(path string) string {
	p := filepath.Clean(path)
	if !filepath.IsAbs(p) {
		return "not absolute"
	}
	// Only strictly inside the data root. The root itself is never a target.
	if p == g.root || !within(p, g.root) {
		return "outside data root"
	}
	for _, pp := range g.protected {
		if within(p, pp) && g.carvedOut(p, pp) {
			continue
		}
		if within(p, pp) || within(pp, p) {
			return "protected"
		}
	}
	for _, rp := range g.referenced {
		if within(p, rp) || within(rp, p) {
			return "referenced"
		}
	}
	return ""
}

// containsCredential walks dir (without following links) and reports whether
// any entry is named like key material.
func containsCredential(dir string) bool {
	found := false
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			// Unreadable means unknown; treat as present so we keep it.
			found = true
			return fs.SkipAll
		}
		if isCredentialName(d.Name()) {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found
}
