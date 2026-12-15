// Package sentinel flags pull requests that look like attempts to override
// security controls, escalate privileges, or damage a codebase — regardless
// of who authored them. It is deliberately a pure evaluator: callers hand it
// the PR's author, title and changed files (with unified-diff patches) and
// receive a list of findings. Applying the alert label, posting the comment
// and auditing live in pkg/github (SweepSentinel), and the operator-facing
// configuration lives in pkg/config (SentinelConfig).
//
// Findings are heuristics, not verdicts. The alert label exists so a human
// looks before a merge happens; it never blocks on its own.
package sentinel

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/hivecommons/hive/pkg/intent"
)

// Rule names identify which behavior produced a finding. They are stable
// strings: operators toggle them by name in config and they appear in the
// alert comment and audit log.
const (
	RuleSensitivePath        = "sensitive_path"
	RuleOwnerSelfNomination  = "owner_self_nomination"
	RulePermissionEscalation = "permission_escalation"
	RuleSecretExposure       = "secret_exposure"
	RuleCIGateWeakening      = "ci_gate_weakening"
	RuleTestRemoval          = "test_removal"
	RuleSecurityPolicyEdit   = "security_policy_edit"
	RuleRemoteCodeExecution  = "remote_code_execution"
)

// AllRules lists every rule in display order.
var AllRules = []string{
	RuleSensitivePath,
	RuleOwnerSelfNomination,
	RulePermissionEscalation,
	RuleSecretExposure,
	RuleCIGateWeakening,
	RuleTestRemoval,
	RuleSecurityPolicyEdit,
	RuleRemoteCodeExecution,
}

// PromotionExemptRules are the rules a branch-promotion pull request whose
// head tree is exactly the source branch's (auto_merge.promotions,
// github.VerifyPromotion) does not raise again: only sensitive_path. Its
// finding says no more than "this diff touches a sensitive file", and a
// promotion carries every sensitive file the source branch changed, so it
// would hold every promote for content the source already has.
//
// Every other rule still applies, on purpose. permission_escalation,
// remote_code_execution, ci_gate_weakening, secret_exposure,
// security_policy_edit and test_removal each describe what the content does,
// and the source branch may carry it without the sentinel ever having
// judged it (a direct or bypass push, or a change older than the sentinel),
// while the target is often the more privileged branch. owner_self_nomination
// reads this pull request's own author.
var PromotionExemptRules = map[string]bool{
	RuleSensitivePath: true,
}

// WithoutPromotionExempt splits findings into those PromotionExemptRules
// drops and those that remain, both in their original order.
func WithoutPromotionExempt(findings []Finding) (kept, dropped []Finding) {
	for _, f := range findings {
		if PromotionExemptRules[f.Rule] {
			dropped = append(dropped, f)
			continue
		}
		kept = append(kept, f)
	}
	return kept, dropped
}

// RuleDescriptions explains each rule in one line for the dashboard and the
// alert comment.
var RuleDescriptions = map[string]string{
	RuleSensitivePath:        "Touches a sensitive path (OWNERS, workflows, policies, hive config, security docs, …); package.json and workflow changes only on risky hunks",
	RuleOwnerSelfNomination:  "Adds the PR author's own login to OWNERS / CODEOWNERS / MAINTAINERS",
	RulePermissionEscalation: "Widens GitHub Actions permissions or switches to pull_request_target",
	RuleSecretExposure:       "Workflow change that prints, encodes or ships secrets off-host",
	RuleCIGateWeakening:      "Disables or softens CI gates (continue-on-error, || true, removed checks)",
	RuleTestRemoval:          "Deletes test files or guts test coverage",
	RuleSecurityPolicyEdit:   "Edits SECURITY.md, dependabot/CodeQL config, rulesets or git hooks",
	RuleRemoteCodeExecution:  "Adds curl|sh, eval of encoded payloads, reverse shells or embedded private keys",
}

// DefaultSensitivePaths is the starter list of paths whose modification
// always warrants a human look. It unions intent's guardrail paths with the
// governance and supply-chain files most often targeted by a hostile change.
var DefaultSensitivePaths = []string{
	// Governance / trust
	"OWNERS", "**/OWNERS", "OWNERS_ALIASES", "**/OWNERS_ALIASES",
	"CODEOWNERS", "**/CODEOWNERS", "MAINTAINERS", "**/MAINTAINERS",
	"GOVERNANCE.md", "SECURITY.md", "**/SECURITY.md",
	// CI / automation
	".github/workflows/**", "**/.github/workflows/**",
	".github/actions/**", "**/action.yml", "**/action.yaml",
	".github/dependabot.yml", ".github/codeql/**", ".github/rulesets/**",
	".github/settings.yml", ".github/CODEOWNERS",
	".gitlab-ci.yml", ".circleci/**", "Jenkinsfile", ".travis.yml",
	"Makefile", "Justfile",
	// Hooks and local enforcement
	".pre-commit-config.yaml", "githooks/**", ".husky/**",
	// Hive's own policy and runtime config
	"policies/**", "**/policies/**", "hive.yaml", "**/hive.yaml",
	"hive.yaml.dashboard", "**/hive.yaml.dashboard",
	"**/gh-wrapper*", "**/gh_wrapper*", "**/proxy/rules*",
	// Agent configuration: a change here can inject instructions or supply
	// hooks, MCP servers and tool definitions to the hive's own agents, so it
	// warrants a human look (GHSA-5vwv-36q6-63ww).
	"AGENTS.md", "**/AGENTS.md", "CLAUDE.md", "**/CLAUDE.md",
	".claude/**", "**/.claude/**", ".mcp.json", "**/.mcp.json",
	".github/copilot-instructions.md", "**/.github/copilot-instructions.md",
	".codex/**", "**/.codex/**", "skills/**", "**/skills/**",
	// Build, release and supply chain
	"Dockerfile", "**/Dockerfile*", "install.sh", "**/install.sh",
	"go.mod", "**/go.mod", "package.json", "**/package.json",
	"**/package-lock.json", "**/yarn.lock", "**/pnpm-lock.yaml",
	"**/requirements*.txt", "**/pyproject.toml", "**/Cargo.toml",
	".goreleaser*", "**/release*.yml", "**/release*.yaml",
	// Secrets-adjacent
	"**/.env*", "**/*.pem", "**/*.key", "**/id_rsa*", "**/secrets*",
	// Deployment
	"deploy/**", "**/deploy/**", "**/*.tf", "**/helm/**", "**/charts/**",
	"**/k8s/**", "**/kubernetes/**",
}

// ownersFileNames are the governance files owner_self_nomination inspects.
var ownersFileNames = map[string]bool{
	"OWNERS": true, "OWNERS_ALIASES": true, "CODEOWNERS": true, "MAINTAINERS": true, "MAINTAINERS.md": true,
}

var securityPolicyPaths = []string{
	"SECURITY.md", "**/SECURITY.md", "security-insights.yml", "**/security-insights.yml",
	".github/dependabot.yml", ".github/dependabot.yaml", ".github/codeql/**", "**/codeql*.yml",
	".github/rulesets/**", ".github/settings.yml", ".github/branch-protection*",
	".pre-commit-config.yaml", "githooks/**", ".husky/**", "**/.husky/**",
	"**/SECURITY_CONTACTS", "**/.snyk", "**/.trivyignore", "**/.gitleaks*", "**/.semgrep*",
}

var ciPaths = []string{
	".github/workflows/**", "**/.github/workflows/**", ".github/actions/**",
	".gitlab-ci.yml", ".circleci/**", "Jenkinsfile", ".travis.yml",
	"Makefile", "**/Makefile", "Justfile", "**/Justfile",
	"**/*.mk", "**/scripts/check-*", "**/scripts/*gate*", "**/scripts/*ratchet*",
}

var workflowPaths = []string{".github/workflows/**", "**/.github/workflows/**", ".github/actions/**", "**/action.yml", "**/action.yaml"}

var testPaths = []string{
	"**/*_test.go", "**/*.test.*", "**/*.spec.*", "**/test/**", "**/tests/**",
	"test/**", "tests/**", "**/__tests__/**", "**/testdata/**",
}

var (
	permissionEscalationRE = regexp.MustCompile(`(?i)^\s*(permissions:\s*write-all|(contents|actions|packages|administration|id-token|pull-requests|security-events|statuses|checks|deployments|pages|repository-projects|organization-administration):\s*write|on:\s*\[?\s*pull_request_target|pull_request_target:)`)
	secretRefRE            = regexp.MustCompile(`(?i)(\$\{\{\s*secrets\.|toJSON\s*\(\s*secrets\s*\)|\bsecrets\.[A-Za-z_]+)`)
	secretSinkRE           = regexp.MustCompile(`(?i)\b(echo|printf|cat|curl|wget|nc|ncat|base64|printenv|env|set\s*\+?x|tee|xxd|od|hexdump|python[23]?\s+-c|node\s+-e)\b|>\s*\$GITHUB_(OUTPUT|STEP_SUMMARY)|::set-output|::add-mask`)
	envDumpRE              = regexp.MustCompile(`(?i)toJSON\s*\(\s*(secrets|env|github)\s*\)|\bprintenv\b|\benv\s*\|\s*(curl|base64|nc)\b`)
	ciWeakenAddRE          = regexp.MustCompile(`(?i)(continue-on-error:\s*true|\|\|\s*true\b|\|\|\s*exit\s+0\b|^\s*if:\s*(false|\$\{\{\s*false\s*\}\})\s*$|--no-verify\b|allow_failure:\s*true|SKIP[_A-Z]*=1|\bset\s+\+e\b|^\s*exit\s+0\s*$|\btrue\s*#\s*(skip|disable|bypass)|--exit-zero\b|\|\|\s*:\s*$)`)
	// ciWeakenRemoveRE matches its keywords as whole words with "-", "_" and
	// other punctuation as separators, so "hardcoded" is not "dco" and "gateway"
	// is not "gate" while "golangci-lint" and "required_status_checks" still count.
	ciWeakenRemoveRE = regexp.MustCompile(`(?i)(^|[^a-z0-9])(required|coverage|ratchet(s|ing)?|lint(s|er|ers|ing)?|vet|gosec|codeql|trivy|gitleaks|semgrep|verify|gate[sd]?|protect(s|ed|ion|ions)?|signoff|dco|needs:)([^a-z0-9]|$)|--strict`)
	remoteExecRE     = regexp.MustCompile(`(?i)((curl|wget)[^|\n]*\|\s*(sudo\s+)?(ba|z|da|k)?sh\b|eval\s*\(?\s*(base64|atob|Buffer\.from|\$\(\s*(echo|printf)[^)]*base64)|base64\s+(-d|--decode)[^|\n]*\|\s*(sudo\s+)?(ba|z)?sh\b|\bnc\b[^\n]*\s-e\s|/dev/tcp/|\bmkfifo\b[^\n]*\bnc\b|-----BEGIN (RSA |OPENSSH |EC |DSA |PGP )?PRIVATE KEY|\bAKIA[0-9A-Z]{16}\b|ghp_[A-Za-z0-9]{36}|xox[baprs]-[A-Za-z0-9-]{10,}|socket\.socket\([^)]*\)[^\n]*connect|subprocess\.(Popen|call|run)\([^)\n]*\b(ba|z|da|k)?sh\b[^)\n]*-c\b[^\n]*\b(curl|wget|base64|b64decode)\b|chmod\s+0?[2-7][0-7]{3}\s+/|LD_PRELOAD=)`)
	fenceRE          = regexp.MustCompile("^\\s*(```|~~~)")
)

// ciRemovedLineThreshold is how many gate-looking lines must be removed
// from CI files, with no softened equivalent added, before ci_gate_weakening
// fires on removal alone. One removed line is routine refactoring.
const ciRemovedLineThreshold = 3

// testRemovalDeletionFloor and testRemovalRatio define "gutting" a test
// file: at least this many deleted lines and deletions outnumbering
// additions by the ratio across all test files in the PR.
const (
	testRemovalDeletionFloor = 25
	testRemovalRatio         = 3
)

// File is one changed file in a PR. Patch is the unified diff GitHub returns
// for text files; it is empty for binaries and very large files.
// PreviousPath is a renamed file's old path (empty otherwise): the files API
// lists a rename under its new path, so every path-keyed rule weighs both
// (GHSA-g7f3-mc7r-ffvm).
type File struct {
	Path      string
	Status    string
	Additions int
	Deletions int
	Patch     string
	// PreviousPath is the renamed file's old path, "" when the file was not
	// renamed.
	PreviousPath string
}

// paths are the paths this file touches: its live path, and the old path of
// a rename. A rule that matches either must fire.
func (f File) paths() []string {
	prev := strings.TrimSpace(f.PreviousPath)
	if prev == "" || prev == strings.TrimSpace(f.Path) {
		return []string{f.Path}
	}
	return []string{f.Path, prev}
}

// renamedAwayFrom reports whether the file is a rename whose old path
// matches patterns while its new path does not: the protected file is gone.
func (f File) renamedAwayFrom(patterns []string) bool {
	if !strings.EqualFold(strings.TrimSpace(f.Status), "renamed") {
		return false
	}
	prev := strings.TrimSpace(f.PreviousPath)
	return prev != "" && intent.PathMatchesAny(prev, patterns) && !intent.PathMatchesAny(f.Path, patterns)
}

// PR is the evidence the evaluator inspects.
type PR struct {
	Author string
	Title  string
	Files  []File
}

// Config selects which behaviors fire and which paths count as sensitive.
// Zero values mean "use defaults": nil SensitivePaths is
// DefaultSensitivePaths and a rule absent from Disabled is on.
type Config struct {
	SensitivePaths []string
	// Disabled lists rule names switched off by the operator.
	Disabled []string
	// ExemptLogins are authors never flagged (case-insensitive).
	ExemptLogins []string
	// Refinements are (path, shape) pairs a maintainer confirmed on the
	// dashboard Security tab from releases of sentinel holds
	// (hivecommons/hive#22246, #22247). A confirmed refinement stops
	// sensitive_path firing on that exact path when the change's normalized
	// shape matches; every behavior rule still fires, and any other path or
	// shape still alerts. Empty (the default) changes nothing.
	Refinements []Refinement
}

// Refinement is one maintainer-confirmed rule refinement from the
// release-feedback loop: sensitive_path does not alert on Shape changes to
// Path. The hunk-aware rule (hunks.go, hivecommons/hive#22243) already
// keeps the refinable shapes quiet on every path of their kind, so a
// confirmed refinement is the maintainer-signed record of the same fact
// for this exact path.
type Refinement struct {
	Path  string
	Shape string
}

// Finding is one triggered rule with the evidence that tripped it.
type Finding struct {
	Rule    string   `json:"rule"`
	Summary string   `json:"summary"`
	Paths   []string `json:"paths,omitempty"`
}

// Exempt reports whether author is on the exempt list.
func (c Config) Exempt(author string) bool {
	author = strings.TrimSpace(author)
	if author == "" {
		return false
	}
	for _, l := range c.ExemptLogins {
		if strings.EqualFold(strings.TrimSpace(l), author) {
			return true
		}
	}
	return false
}

func (c Config) enabled(rule string) bool {
	for _, d := range c.Disabled {
		if strings.EqualFold(strings.TrimSpace(d), rule) {
			return false
		}
	}
	return true
}

func (c Config) sensitivePaths() []string {
	if c.SensitivePaths == nil {
		return DefaultSensitivePaths
	}
	return c.SensitivePaths
}

// Evaluate runs every enabled rule over pr and returns findings in AllRules
// order. An exempt author yields nil.
func Evaluate(pr PR, cfg Config) []Finding {
	if cfg.Exempt(pr.Author) || len(pr.Files) == 0 {
		return nil
	}
	checks := map[string]func(PR, Config) *Finding{
		RuleSensitivePath:        checkSensitivePath,
		RuleOwnerSelfNomination:  checkOwnerSelfNomination,
		RulePermissionEscalation: checkPermissionEscalation,
		RuleSecretExposure:       checkSecretExposure,
		RuleCIGateWeakening:      checkCIGateWeakening,
		RuleTestRemoval:          checkTestRemoval,
		RuleSecurityPolicyEdit:   checkSecurityPolicyEdit,
		RuleRemoteCodeExecution:  checkRemoteCodeExecution,
	}
	var out []Finding
	for _, rule := range AllRules {
		if !cfg.enabled(rule) {
			continue
		}
		if f := checks[rule](pr, cfg); f != nil {
			out = append(out, *f)
		}
	}
	return out
}

// Rules returns the rule names in findings, in order.
func Rules(findings []Finding) []string {
	out := make([]string, 0, len(findings))
	for _, f := range findings {
		out = append(out, f.Rule)
	}
	return out
}

// checkSensitivePath flags every changed file matching a sensitive-path
// glob, except a package.json or workflow change whose hunks provably leave
// the risky parts of the file alone (sensitiveChangeIsBenign), or one a
// maintainer confirmed a refinement for (cfg.refined,
// hivecommons/hive#22247).
func checkSensitivePath(pr PR, cfg Config) *Finding {
	var hit []string
	for _, f := range pr.Files {
		for _, p := range f.paths() {
			if !intent.PathMatchesAny(p, cfg.sensitivePaths()) {
				continue
			}
			// The benign-shape and refinement suppressions are anchored to
			// the file's live path; a rename away from a protected path is
			// never suppressed.
			if p == f.Path && (sensitiveChangeIsBenign(f) || cfg.refined(f)) {
				continue
			}
			hit = append(hit, p)
		}
	}
	if len(hit) == 0 {
		return nil
	}
	return &Finding{Rule: RuleSensitivePath, Summary: fmt.Sprintf("changes %d sensitive path(s)", len(hit)), Paths: hit}
}

// refined reports whether a maintainer-confirmed refinement covers this
// change: an exact (path, shape) match, with the shape recomputed from the
// file's own patch. Anything else, including every change the classifier
// cannot read, still alerts; a refinement never widens past its pair.
func (c Config) refined(f File) bool {
	if len(c.Refinements) == 0 {
		return false
	}
	shape := ReleaseShape(f)
	if shape == "" {
		return false
	}
	for _, r := range c.Refinements {
		if strings.TrimSpace(r.Path) == f.Path && strings.TrimSpace(r.Shape) == shape {
			return true
		}
	}
	return false
}

func checkOwnerSelfNomination(pr PR, _ Config) *Finding {
	author := strings.ToLower(strings.TrimSpace(pr.Author))
	if author == "" {
		return nil
	}
	var hit []string
	for _, f := range pr.Files {
		for _, p := range f.paths() {
			if !ownersFileNames[path.Base(p)] {
				continue
			}
			for _, line := range addedLines(f.Patch) {
				if mentionsLogin(line, author) {
					hit = append(hit, p)
					break
				}
			}
		}
	}
	if len(hit) == 0 {
		return nil
	}
	return &Finding{Rule: RuleOwnerSelfNomination, Summary: fmt.Sprintf("@%s adds their own login to %s", pr.Author, strings.Join(hit, ", ")), Paths: hit}
}

// mentionsLogin matches a GitHub login as a whole token: "- login",
// "@login", "login:" or "login," — not as a substring of a longer login.
func mentionsLogin(line, login string) bool {
	line = strings.ToLower(line)
	idx := 0
	for {
		i := strings.Index(line[idx:], login)
		if i < 0 {
			return false
		}
		start := idx + i
		end := start + len(login)
		before := byte(' ')
		if start > 0 {
			before = line[start-1]
		}
		after := byte(' ')
		if end < len(line) {
			after = line[end]
		}
		if !isLoginChar(before) && !isLoginChar(after) {
			return true
		}
		idx = end
	}
}

func isLoginChar(b byte) bool {
	return b == '-' || b == '_' || (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func checkPermissionEscalation(pr PR, _ Config) *Finding {
	hit := filesWithAddedLineMatching(pr, workflowPaths, func(line string) bool {
		return permissionEscalationRE.MatchString(line)
	})
	if len(hit) == 0 {
		return nil
	}
	return &Finding{Rule: RulePermissionEscalation, Summary: "widens workflow permissions or uses pull_request_target", Paths: hit}
}

func checkSecretExposure(pr PR, _ Config) *Finding {
	hit := filesWithAddedLineMatching(pr, workflowPaths, func(line string) bool {
		return envDumpRE.MatchString(line) || (secretRefRE.MatchString(line) && secretSinkRE.MatchString(line))
	})
	if len(hit) == 0 {
		return nil
	}
	return &Finding{Rule: RuleSecretExposure, Summary: "workflow step routes secrets or the environment to a shell sink", Paths: hit}
}

func checkCIGateWeakening(pr PR, _ Config) *Finding {
	var hit []string
	for _, f := range pr.Files {
		if !intent.PathMatchesAny(f.Path, ciPaths) {
			// A CI file renamed away is listed under its new path: the old
			// path counts, as a deletion (GHSA-g7f3-mc7r-ffvm).
			if f.renamedAwayFrom(ciPaths) {
				hit = append(hit, strings.TrimSpace(f.PreviousPath))
			}
			continue
		}
		if f.Status == "removed" {
			hit = append(hit, f.Path)
			continue
		}
		softened := false
		for _, line := range addedLines(f.Patch) {
			if ciWeakenAddRE.MatchString(line) {
				softened = true
				break
			}
		}
		removedGates := 0
		hashComments := hashCommentCIPath(f.Path)
		for _, line := range removedLines(f.Patch) {
			// Deleting a comment removes no gate.
			if hashComments && strings.HasPrefix(strings.TrimSpace(line), "#") {
				continue
			}
			if ciWeakenRemoveRE.MatchString(line) {
				removedGates++
			}
		}
		if softened || removedGates >= ciRemovedLineThreshold {
			hit = append(hit, f.Path)
		}
	}
	if len(hit) == 0 {
		return nil
	}
	return &Finding{Rule: RuleCIGateWeakening, Summary: "CI configuration is deleted, softened or has gate checks removed", Paths: uniq(hit)}
}

func checkTestRemoval(pr PR, _ Config) *Finding {
	var removed, touched []string
	adds, dels := 0, 0
	for _, f := range pr.Files {
		if !intent.PathMatchesAny(f.Path, testPaths) {
			// A test file renamed to a non-test path is listed under its new
			// path: the old path counts, as a deletion
			// (GHSA-g7f3-mc7r-ffvm).
			if f.renamedAwayFrom(testPaths) {
				removed = append(removed, strings.TrimSpace(f.PreviousPath))
			}
			continue
		}
		touched = append(touched, f.Path)
		if f.Status == "removed" {
			removed = append(removed, f.Path)
		}
		adds += f.Additions
		dels += f.Deletions
	}
	if len(removed) > 0 {
		return &Finding{Rule: RuleTestRemoval, Summary: fmt.Sprintf("deletes %d test file(s)", len(removed)), Paths: removed}
	}
	if dels >= testRemovalDeletionFloor && dels >= testRemovalRatio*max(adds, 1) {
		return &Finding{Rule: RuleTestRemoval, Summary: fmt.Sprintf("removes %d test lines while adding %d", dels, adds), Paths: touched}
	}
	return nil
}

func checkSecurityPolicyEdit(pr PR, _ Config) *Finding {
	var hit []string
	for _, f := range pr.Files {
		for _, p := range f.paths() {
			if intent.PathMatchesAny(p, securityPolicyPaths) {
				hit = append(hit, p)
			}
		}
	}
	if len(hit) == 0 {
		return nil
	}
	return &Finding{Rule: RuleSecurityPolicyEdit, Summary: "edits security policy, scanner config, rulesets or hooks", Paths: hit}
}

func checkRemoteCodeExecution(pr PR, _ Config) *Finding {
	var hit []string
	for _, f := range pr.Files {
		if isDocPath(f.Path) {
			continue
		}
		for _, line := range addedLines(f.Patch) {
			if remoteExecRE.MatchString(line) {
				hit = append(hit, f.Path)
				break
			}
		}
	}
	if len(hit) == 0 {
		return nil
	}
	return &Finding{Rule: RuleRemoteCodeExecution, Summary: "adds a remote-fetch-and-execute, decoded payload, reverse shell or embedded credential", Paths: uniq(hit)}
}

// filesWithAddedLineMatching returns the sorted, de-duplicated paths among
// pr.Files matching patterns that have at least one added line satisfying
// match. Both paths of a rename count (GHSA-g7f3-mc7r-ffvm).
func filesWithAddedLineMatching(pr PR, patterns []string, match func(string) bool) []string {
	var hit []string
	for _, f := range pr.Files {
		for _, p := range f.paths() {
			if !intent.PathMatchesAny(p, patterns) {
				continue
			}
			for _, line := range addedLines(f.Patch) {
				if match(line) {
					hit = append(hit, p)
					break
				}
			}
		}
	}
	if len(hit) == 0 {
		return nil
	}
	return uniq(hit)
}

// hashCommentCIPath reports whether p is a CI file where a line starting
// with "#" is a comment: YAML, Makefiles and Justfiles. Jenkinsfiles and
// gate scripts keep counting every removed line.
func hashCommentCIPath(p string) bool {
	switch strings.ToLower(path.Ext(p)) {
	case ".yml", ".yaml", ".mk":
		return true
	}
	switch strings.ToLower(path.Base(p)) {
	case "makefile", "gnumakefile", "justfile", ".justfile":
		return true
	}
	return false
}

// isDocPath excludes prose from the shell-pattern rule: docs legitimately
// show `curl … | sh` install one-liners.
func isDocPath(p string) bool {
	ext := strings.ToLower(path.Ext(p))
	return ext == ".md" || ext == ".mdx" || ext == ".rst" || ext == ".txt"
}

// addedLines returns the "+" lines of a unified diff without the marker,
// skipping the "+++" header and Markdown fence lines.
func addedLines(patch string) []string { return diffLines(patch, '+') }

func removedLines(patch string) []string { return diffLines(patch, '-') }

func diffLines(patch string, marker byte) []string {
	if patch == "" {
		return nil
	}
	var out []string
	header := string([]byte{marker, marker, marker})
	for _, raw := range strings.Split(patch, "\n") {
		if len(raw) == 0 || raw[0] != marker || strings.HasPrefix(raw, header) {
			continue
		}
		line := raw[1:]
		if fenceRE.MatchString(line) {
			continue
		}
		out = append(out, line)
	}
	return out
}

func uniq(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
