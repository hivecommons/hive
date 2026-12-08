package config

import (
	"strings"

	"github.com/hivecommons/hive/pkg/pathignore"
)

// RepoSparseCheckoutPatterns returns the non-cone sparse-checkout patterns
// that leave repo's ignore list out of an agent's checkout
// (hivecommons/hive#22190), or nil when the checkout must stay full.
//
// The ignore list is EffectiveRepoIgnorePaths: the operator's ignore_paths
// plus the committed .hiveignore, the same list RepoIgnoreMatcher and the
// kick's out-of-scope block use (hivecommons/hive#22388). .hiveignore is
// read from the default branch, so a PR cannot shrink its own checkout.
//
// It returns nil when:
//   - the repo has not opted in (project.repo_policies[].sparse_checkout_ignore_paths
//     is unset or false, the default);
//   - the repo has no ignore paths, or its list does not compile;
//   - agent is a lane that needs the whole tree: ci-maintainer and any test
//     lane (the decision recorded on #22190), or agent is empty, because an
//     unknown caller gets the conservative full checkout.
//
// Review kicks also stay full, whatever this returns: the sandbox does not
// apply the patterns to a kick that checks out PR heads (#22244).
//
// Otherwise the patterns are, in order: "/*" (everything), one "!<pattern>"
// per normalized ignore path, then re-includes for the paths pathignore never
// ignores (".github/" and root metadata), so the checkout and the matcher
// agree on what is in scope. Git applies the last matching pattern, which is
// why the re-includes come last.
func (c *Config) RepoSparseCheckoutPatterns(repo, agent string) []string {
	if c == nil {
		return nil
	}
	rp, ok := c.RepoPolicyFor(repo)
	if !ok || rp.SparseCheckoutIgnorePaths == nil || !*rp.SparseCheckoutIgnorePaths {
		return nil
	}
	if c.sparseCheckoutExcludedLane(agent) {
		return nil
	}
	paths := c.EffectiveRepoIgnorePaths(repo)
	if len(paths) == 0 {
		return nil
	}
	// The same validation the matcher applies: an invalid list compiles to
	// the empty matcher there, so it must mean a full checkout here.
	if _, err := pathignore.Compile(paths); err != nil {
		return nil
	}
	out := make([]string, 0, 1+len(paths)+1+len(sparseCheckoutProtectedRootNames))
	out = append(out, "/*")
	for _, p := range paths {
		out = append(out, "!"+sparseCheckoutPattern(p))
	}
	out = append(out, "/"+caseInsensitiveGlob(".github")+"/")
	for _, name := range sparseCheckoutProtectedRootNames {
		out = append(out, "/"+caseInsensitiveGlob(name))
	}
	return out
}

// sparseCheckoutPattern rewrites one validated ignore path into git's
// gitignore-style syntax. The pathignore subset already shares git's
// meaning for "*", "?", "**", a leading "/" and a trailing "/"; only the
// spellings pathignore tolerates and git does not are normalized here.
func sparseCheckoutPattern(p string) string {
	p = strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	return strings.TrimPrefix(p, "./")
}

// sparseCheckoutExcludedLane reports whether agent keeps a full checkout:
// ci-maintainer, any test lane, and an empty (unknown) agent. A replica (ci-maintainer-2) resolves to
// its base agent, and the agent's declared role is checked as well as its
// name.
func (c *Config) sparseCheckoutExcludedLane(agent string) bool {
	name := strings.ToLower(strings.TrimSpace(agent))
	if name == "" {
		return true
	}
	candidates := []string{name, trimReplicaSuffix(name)}
	if c != nil {
		base := c.BaseAgentName(strings.TrimSpace(agent))
		candidates = append(candidates, strings.ToLower(base))
		if ac, ok := c.Agents[base]; ok && ac.Role != "" {
			candidates = append(candidates, strings.ToLower(ac.Role))
		}
	}
	for _, n := range candidates {
		if n == "ci-maintainer" || isTestLaneName(n) {
			return true
		}
	}
	return false
}

// trimReplicaSuffix strips a "-N" replica suffix ("ci-maintainer-2" ->
// "ci-maintainer") for an agent name the config has not materialized.
func trimReplicaSuffix(name string) string {
	i := strings.LastIndexByte(name, '-')
	if i <= 0 || i == len(name)-1 {
		return name
	}
	for _, r := range name[i+1:] {
		if r < '0' || r > '9' {
			return name
		}
	}
	return name[:i]
}

// isTestLaneName reports whether a lane name marks a test lane: "test",
// "tests", "tester", or a name with one of those as a dash or underscore
// separated word ("test-runner", "e2e-test", "integration_tests").
func isTestLaneName(name string) bool {
	for _, word := range strings.FieldsFunc(name, func(r rune) bool { return r == '-' || r == '_' }) {
		switch word {
		case "test", "tests", "tester", "testers":
			return true
		}
	}
	return false
}

// sparseCheckoutProtectedRootNames are the root metadata files pathignore
// never ignores (its protectedRootNames, which it does not export). The
// test keeps this list honest by requiring pathignore.Protected for each.
var sparseCheckoutProtectedRootNames = []string{
	"README",
	"README.md",
	"README.rst",
	"README.txt",
	"LICENSE",
	"LICENSE.md",
	"LICENSE.txt",
	"COPYING",
	"CODEOWNERS",
	"SECURITY",
	"SECURITY.md",
	"CONTRIBUTING",
	"CONTRIBUTING.md",
	"GOVERNANCE",
	"GOVERNANCE.md",
	"OWNERS",
	"ADOPTERS.md",
	".gitignore",
	".gitattributes",
	".mailmap",
	"renovate.json",
	"dependabot.yml",
	".editorconfig",
}

// caseInsensitiveGlob spells name as a gitignore glob that matches it in
// any letter case ("README.md" -> "[Rr][Ee][Aa][Dd][Mm][Ee].[Mm][Dd]"),
// because pathignore protects root metadata case-insensitively and git
// matches sparse-checkout patterns case-sensitively.
func caseInsensitiveGlob(name string) string {
	var b strings.Builder
	for _, r := range name {
		lower, upper := strings.ToLower(string(r)), strings.ToUpper(string(r))
		if lower == upper {
			b.WriteRune(r)
			continue
		}
		b.WriteString("[" + upper + lower + "]")
	}
	return b.String()
}
