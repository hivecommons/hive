package config

import (
	"fmt"
	"strings"
)

// External review verdicts (hivecommons/hive: a ClankeR on an operator's
// laptop delivering a review verdict to the hive).
//
// The review swarm's per-PR perspective counter ("Review n/5") advances only
// when a verdict reaches review.Collect. A reviewer outside the hive could
// post a GitHub comment but had no way to record the verdict, so the counter
// stayed at zero. This block is the server-side grant for that route: it is
// empty and disabled by default, and naming a login authorises exactly that
// login to submit review verdicts for the repositories named on its grant.
//
// The shape deliberately mirrors the ClankeR role grant vocabulary
// (hub.clanker_agent_grants): one explicit login, one role, exact match on
// both. It stays a separate block because the verdict route is a narrower
// power than running a hive agent, and because it must remain fail-closed
// even when no contributor profile exists for the login.

// ExternalVerdictRoleReviewer is the only role an external verdict grant may
// name. A verdict is a reviewer artifact; no other role confers it.
const ExternalVerdictRoleReviewer = "reviewer"

// Default admission limits for the external verdict route. They match the
// historic hardcoded constants, so an unconfigured hive keeps exactly the
// behaviour it had. Each perspective verdict is one admission, so a
// five-perspective hive consumes five of the reviewer limit to complete one
// PR; raise review.external_verdicts.reviewer_limit_per_hour to let an
// owner-run Clanker fleet go faster.
const (
	DefaultExternalVerdictReviewerLimitPerHour = 30
	DefaultExternalVerdictPRLimitPerHour       = 10
)

// DefaultExternalVerdictLoginLimitPerHour is the per-login aggregate bound an
// unconfigured hive falls back to when the login's reviewer grant sets no
// max_runners: one worker's worth of admissions, the same default as the
// per-worker reviewer limit. It matches the historic behaviour, where the
// whole fleet of one login shared exactly this budget
// (hivecommons/hive#25951). A farm that runs more workers than this scales the
// bound by setting max_runners on the login's hub.clanker_agent_grants entry
// or review.external_verdicts.login_limit_per_hour; it does not raise
// reviewer_limit_per_hour, which is the PER-WORKER budget.
const DefaultExternalVerdictLoginLimitPerHour = DefaultExternalVerdictReviewerLimitPerHour

// ExternalVerdictGrant grants one GitHub login the reviewer role for the
// external verdict route in one or more repositories. Login is matched
// literally (after trimming and case folding); no pattern ever applies to a
// login. Role must be exactly reviewer; Repos is a non-empty list of scopes.
// Each scope is an exact owner/name, an owner/* for every repository under
// that owner, the sentinel @managed for the repositories this hive manages, or
// * for every repository (single-tenant hives only). An empty Repos authorises
// nothing, and * is never implied, so a grant still names the reach it means.
type ExternalVerdictGrant struct {
	Login string   `yaml:"login" json:"login"`
	Role  string   `yaml:"role" json:"role"`
	Repos []string `yaml:"repos" json:"repos"`
}

// ExternalVerdictsConfig is review.external_verdicts.
type ExternalVerdictsConfig struct {
	// Enabled turns the route on. False (the zero value) refuses every
	// external verdict, whatever grants are listed.
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Grants names the identities and repositories allowed to submit a
	// verdict. An empty list with Enabled true still admits nobody: the role
	// must be granted, not merely switched on.
	Grants []ExternalVerdictGrant `yaml:"grants,omitempty" json:"grants,omitempty"`
	// ReviewerLimitPerHour is how many external verdicts one reviewer
	// WORKER may submit in an hour, across every PR. A submission that
	// names a reviewer-farm worker instance is counted against that
	// login#instance window, so a fleet of N granted workers gets N of
	// these budgets instead of sharing one (hivecommons/hive#25951); a
	// submission without an instance is counted against the login alone.
	// This is a backstop against a runaway client, not a budget: it exists
	// so a looping or misconfigured Clanker cannot flood the hive, and it
	// should be raised to whatever an owner-run fleet needs. Nil keeps the
	// default (30). Each perspective verdict costs one admission, so the
	// value must be at least the number of configured perspectives or a PR
	// could never be fully reviewed. An explicit zero or negative value is
	// refused rather than silently replaced by the default.
	ReviewerLimitPerHour *int `yaml:"reviewer_limit_per_hour,omitempty" json:"reviewer_limit_per_hour,omitzero"`
	// LoginLimitPerHour is how many external verdicts one GitHub login may
	// submit in an hour across EVERY one of its worker instances together:
	// the per-login abuse bound that stays in place now that the reviewer
	// window is keyed per instance. It is sized from the grant by default —
	// max_runners on the login's hub.clanker_agent_grants reviewer entry
	// times the effective reviewer limit, so a granted fleet is never
	// throttled below the throughput it was granted — and falls back to the
	// default (30, one worker's worth) when the grant sets no max_runners.
	// An explicit value overrides the derivation. Nil means derive; an
	// explicit zero or negative value is refused.
	LoginLimitPerHour *int `yaml:"login_limit_per_hour,omitempty" json:"login_limit_per_hour,omitzero"`
	// PRLimitPerHour is how many external verdicts all external reviewers
	// together may submit for one PR in an hour. Same backstop semantics as
	// ReviewerLimitPerHour: it protects the forge and the PR thread from a
	// runaway client, not a review budget. Nil keeps the default (10). An
	// explicit zero or negative value is refused.
	PRLimitPerHour *int `yaml:"pr_limit_per_hour,omitempty" json:"pr_limit_per_hour,omitzero"`
}

// IsZero lets yaml omitempty drop the block while it is disabled and empty,
// so the zero value serialises exactly as it loads: off.
func (c ExternalVerdictsConfig) IsZero() bool {
	return !c.Enabled && len(c.Grants) == 0 && c.ReviewerLimitPerHour == nil && c.LoginLimitPerHour == nil && c.PRLimitPerHour == nil
}

// EffectiveReviewerLimitPerHour returns the configured reviewer limit, or the
// default when the field is unset. Validation has already refused an explicit
// zero or negative value, so this never has to fall back silently for one.
func (c ExternalVerdictsConfig) EffectiveReviewerLimitPerHour() int {
	if c.ReviewerLimitPerHour != nil {
		return *c.ReviewerLimitPerHour
	}
	return DefaultExternalVerdictReviewerLimitPerHour
}

// EffectivePRLimitPerHour returns the configured per-PR limit, or the default
// when the field is unset.
func (c ExternalVerdictsConfig) EffectivePRLimitPerHour() int {
	if c.PRLimitPerHour != nil {
		return *c.PRLimitPerHour
	}
	return DefaultExternalVerdictPRLimitPerHour
}

// LimitsPerHour returns the effective reviewer and per-PR admission limits.
// The dashboard installs these on the GitHub client so a raised limit applies
// without a restart.
func (c ExternalVerdictsConfig) LimitsPerHour() (reviewer, pr int) {
	return c.EffectiveReviewerLimitPerHour(), c.EffectivePRLimitPerHour()
}

// ExternalVerdictLoginLimitPerHour returns the per-login aggregate admission
// bound: how many external verdicts one GitHub login may submit in an hour
// across every one of its worker instances together. The reviewer window is
// keyed per login#instance (see ReviewerLimitPerHour), so this aggregate is
// what bounds a client that spins up instance names to multiply its budget.
//
// It is sized from the grant: an explicit
// review.external_verdicts.login_limit_per_hour wins; otherwise the login's
// hub.clanker_agent_grants reviewer entry scales it, as max_runners times the
// effective per-worker reviewer limit — the throughput the operator declared
// the fleet may run. A grant with no max_runners falls back to the effective
// per-worker reviewer limit (one worker's worth, the historic bound), so an
// uncapped farm still cannot flood the route and a raised per-worker limit is
// never undercut by the aggregate; the operator sizes it by setting
// max_runners or the explicit limit. The verdict route is reviewer-only, so
// the reviewer grant is the one consulted.
func (c *Config) ExternalVerdictLoginLimitPerHour(login string) int {
	if c == nil {
		return DefaultExternalVerdictLoginLimitPerHour
	}
	if c.Review.ExternalVerdicts.LoginLimitPerHour != nil {
		return *c.Review.ExternalVerdicts.LoginLimitPerHour
	}
	perWorker := c.Review.ExternalVerdicts.EffectiveReviewerLimitPerHour()
	if runners := c.Hub.ClankerAgentGrantMaxRunners(login, ExternalVerdictRoleReviewer); runners > 0 {
		return runners * perWorker
	}
	return perWorker
}

func normalizeExternalVerdictLogin(login string) string {
	return strings.ToLower(strings.TrimSpace(login))
}

func normalizeExternalVerdictRole(role string) string {
	return strings.ToLower(strings.TrimSpace(role))
}

func normalizeExternalVerdictRepo(repo string) string {
	return strings.ToLower(strings.TrimSpace(repo))
}

func externalVerdictRepoInList(repos []string, repo string) bool {
	repo = normalizeExternalVerdictRepo(repo)
	if repo == "" {
		return false
	}
	for _, allowed := range repos {
		if normalizeExternalVerdictRepo(allowed) == repo {
			return true
		}
	}
	return false
}

// Allowed reports whether login holds the reviewer role for repo under this
// grant. managedRepos is the set an @managed scope resolves against
// (Config.ManagedRepos); pass nil to resolve it against nothing. It fails
// closed on every unknown: no login, no repo, the feature off, an empty grant
// list, a grant for another role, a grant for another login, or a grant none
// of whose scopes admits this repository all answer false with a reason the
// caller can return to the client.
func (c ExternalVerdictsConfig) Allowed(login, repo string, managedRepos []string) (bool, string) {
	login = normalizeExternalVerdictLogin(login)
	repo = normalizeExternalVerdictRepo(repo)
	if login == "" {
		return false, "caller identity unknown: sign in or present a GitHub token; refusing"
	}
	if repo == "" {
		return false, "verdict target repository is required"
	}
	if !c.Enabled {
		return false, "external review verdicts are disabled on this hive; set review.external_verdicts.enabled"
	}
	for _, grant := range c.Grants {
		if normalizeExternalVerdictLogin(grant.Login) != login {
			continue
		}
		if normalizeExternalVerdictRole(grant.Role) != ExternalVerdictRoleReviewer {
			return false, fmt.Sprintf("grant for %q names role %q, not %q", login, strings.TrimSpace(grant.Role), ExternalVerdictRoleReviewer)
		}
		if _, ok := ExternalVerdictRepoScope(grant.Repos, repo, managedRepos); !ok {
			return false, externalVerdictGrantMissReason(login, repo, grant.Repos, managedRepos)
		}
		return true, ""
	}
	return false, fmt.Sprintf("contributor %q has no external review verdict grant; add review.external_verdicts.grants login=%q role=%q repos=[%q]", login, login, ExternalVerdictRoleReviewer, repo)
}

// externalVerdictGrantMissReason explains a delivery refusal in terms of the
// grant that was checked and the scopes it carries, so a refused delivery is
// self-diagnosing instead of reading like a missing grant. It names the
// @managed case explicitly when the hive's managed set is empty, because that
// refusal has nothing to fix on the grant.
func externalVerdictGrantMissReason(login, repo string, patterns, managedRepos []string) string {
	quoted := make([]string, 0, len(patterns))
	for _, pattern := range patterns {
		quoted = append(quoted, fmt.Sprintf("%q", strings.TrimSpace(pattern)))
	}
	reason := fmt.Sprintf("grant for %q does not name repository %q; the grant carries repos [%s], none of which matches (accepted scopes: owner/name, owner/*, %q, %q)",
		login, repo, strings.Join(quoted, ", "), ExternalVerdictScopeManagedRepos, ExternalVerdictScopeAllRepos)
	if externalVerdictGrantCarries(patterns, ExternalVerdictScopeManagedRepos) && len(managedRepos) == 0 {
		reason += fmt.Sprintf("; %q resolved against an empty managed set: project.repos is empty or no entry could be qualified by project.org", ExternalVerdictScopeManagedRepos)
	}
	return reason
}

// DefaultReviewPerspectiveCount is how many perspectives a hive that never
// set review.perspectives actually reviews with: review.DefaultPerspectives
// (correctness, security, intent-alignment, style, docs-currency). The review
// package imports this one, so the number lives here and
// review.TestDefaultPerspectiveCountMatchesConfig pins the two together.
const DefaultReviewPerspectiveCount = 5

// EffectivePerspectiveCount is how many perspectives a PR on this hive is
// reviewed with, which is what the external verdict admission limits are
// checked against. An empty perspective list does not mean none: the review
// swarm runs the built-in set when nothing is configured
// (review.NewPerspectiveSet), so an unconfigured hive counts those. A hive
// that also defines perspectives purely by focus text runs more than this
// reports, so the cross-check is lenient there, never stricter than reality.
func (r ReviewConfig) EffectivePerspectiveCount() int {
	names, _ := r.EffectivePerspectives()
	return perspectiveCountOrDefault(names)
}

// perspectiveCountOrDefault counts the non-blank names in a perspective
// selection, or returns DefaultReviewPerspectiveCount when the selection is
// empty, mirroring how review.NewPerspectiveSet treats an empty list.
func perspectiveCountOrDefault(names []string) int {
	count := 0
	for _, name := range names {
		if strings.TrimSpace(name) != "" {
			count++
		}
	}
	if count == 0 {
		return DefaultReviewPerspectiveCount
	}
	return count
}

// ValidateLimits refuses an admission limit that is not a positive whole
// number, and a reviewer limit below perspectiveCount. Callers pass
// ReviewConfig.EffectivePerspectiveCount so an unconfigured hive is checked
// against the built-in set it really runs, not against zero. Every perspective
// verdict is one admission (see externalVerdictLimiter.admit), so a reviewer
// limit below the perspective count would make a fully reviewed PR
// impossible and the hive would look broken for reasons the operator could
// not see from the refusal text. An unset field is valid and means the
// default; an explicit zero is refused because it reads as a configured
// limit of zero and would refuse every verdict, which is exactly the kind of
// silent failure this check exists to prevent.
func (c ExternalVerdictsConfig) ValidateLimits(perspectiveCount int) error {
	if c.ReviewerLimitPerHour != nil {
		limit := *c.ReviewerLimitPerHour
		if limit <= 0 {
			return fmt.Errorf("review.external_verdicts.reviewer_limit_per_hour must be a positive whole number, got %d; omit it to use the default of %d",
				limit, DefaultExternalVerdictReviewerLimitPerHour)
		}
		if perspectiveCount > 0 && limit < perspectiveCount {
			return fmt.Errorf("review.external_verdicts.reviewer_limit_per_hour is %d, below the %d configured review perspectives; each perspective verdict is one admission, so the limit must be at least %d or a PR could never be fully reviewed",
				limit, perspectiveCount, perspectiveCount)
		}
	}
	if c.LoginLimitPerHour != nil {
		limit := *c.LoginLimitPerHour
		if limit <= 0 {
			return fmt.Errorf("review.external_verdicts.login_limit_per_hour must be a positive whole number, got %d; omit it to derive it from the grant's max_runners times the reviewer limit",
				limit)
		}
		if perspectiveCount > 0 && limit < perspectiveCount {
			return fmt.Errorf("review.external_verdicts.login_limit_per_hour is %d, below the %d configured review perspectives; each perspective verdict is one admission, so the limit must be at least %d or a PR could never be fully reviewed",
				limit, perspectiveCount, perspectiveCount)
		}
		if reviewer := c.EffectiveReviewerLimitPerHour(); limit < reviewer {
			return fmt.Errorf("review.external_verdicts.login_limit_per_hour is %d, below the per-worker reviewer limit of %d; the per-login bound would throttle one worker below its own budget — raise it to at least the reviewer limit, or set max_runners on the login's hub.clanker_agent_grants reviewer entry and omit it",
				limit, reviewer)
		}
	}
	if c.PRLimitPerHour != nil {
		limit := *c.PRLimitPerHour
		if limit <= 0 {
			return fmt.Errorf("review.external_verdicts.pr_limit_per_hour must be a positive whole number, got %d; omit it to use the default of %d",
				limit, DefaultExternalVerdictPRLimitPerHour)
		}
		if perspectiveCount > 0 && limit < perspectiveCount {
			return fmt.Errorf("review.external_verdicts.pr_limit_per_hour is %d, below the %d configured review perspectives; each perspective verdict is one admission, so the limit must be at least %d or a PR could never be fully reviewed",
				limit, perspectiveCount, perspectiveCount)
		}
	}
	return nil
}

// Validate refuses a grant list that could never authorise anything, that
// names a role this route does not understand, or that names no repository.
// It runs at config load so a typo is reported where it is written rather
// than as a refused review.
func (c ExternalVerdictsConfig) Validate() error {
	if !c.Enabled {
		return nil
	}
	if len(c.Grants) == 0 {
		return fmt.Errorf("review.external_verdicts.enabled is on but no grants are listed; the route would refuse every verdict")
	}
	seen := map[string]bool{}
	for i, grant := range c.Grants {
		login := normalizeExternalVerdictLogin(grant.Login)
		if login == "" {
			return fmt.Errorf("review.external_verdicts.grants[%d]: login is required", i)
		}
		if normalizeExternalVerdictRole(grant.Role) != ExternalVerdictRoleReviewer {
			return fmt.Errorf("review.external_verdicts.grants[%d]: role must be %q, got %q", i, ExternalVerdictRoleReviewer, strings.TrimSpace(grant.Role))
		}
		if len(grant.Repos) == 0 {
			return fmt.Errorf("review.external_verdicts.grants[%d]: repos is required; a grant must name the repositories it covers", i)
		}
		for j, repo := range grant.Repos {
			repo = strings.TrimSpace(repo)
			if !ExternalVerdictRepoPatternValid(repo) {
				return fmt.Errorf("review.external_verdicts.grants[%d].repos[%d]: %q must be owner/name, owner/*, %q or %q",
					i, j, repo, ExternalVerdictScopeManagedRepos, ExternalVerdictScopeAllRepos)
			}
			key := login + "\x00" + normalizeExternalVerdictRepo(repo)
			if seen[key] {
				return fmt.Errorf("review.external_verdicts.grants[%d]: duplicate grant for %q in %q", i, login, repo)
			}
			seen[key] = true
		}
	}
	return nil
}
