package config

import (
	"fmt"
	"math"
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
// PR. They are the floor: a login granted reviewer runners gets the larger
// fleet-scaled limit below.
const (
	DefaultExternalVerdictReviewerLimitPerHour = 30
	DefaultExternalVerdictPRLimitPerHour       = 10
)

// Fleet-scaled admission (hivecommons/hive#25951). A reviewer farm runs many
// workers behind ONE GitHub login, so a limit that is one number per login
// holds the whole fleet to the throughput of a single worker. The reviewer
// limit is therefore sized from what the login is granted to run: its
// hub.clanker_agent_grants reviewer entry's max_runners, times the
// perspectives a head needs, times how many full reviews one runner may
// deliver in an hour. The worker instance a verdict names is asserted by the
// client and never verified, so it is deliberately NOT the limiter key: a
// caller could mint instances to multiply its budget. The grant is written by
// an operator, so the budget stays an abuse bound.
const (
	// DefaultExternalVerdictReviewsPerRunnerPerHour is how many complete
	// reviews (one verdict per perspective) each granted runner may deliver
	// in an hour. With the built-in five perspectives one runner comes to
	// 30 verdicts, the historic per-login default.
	DefaultExternalVerdictReviewsPerRunnerPerHour = 6
	// DefaultExternalVerdictPRReviewsPerHour is how many complete reviews one
	// PR may receive in an hour: the first full perspective set plus two
	// re-reviews of newer heads.
	DefaultExternalVerdictPRReviewsPerHour = 3
	// MaxExternalVerdictReviewsPerHour bounds both review-rate knobs at one
	// complete review a minute, so a typo cannot turn the abuse bound into no
	// bound at all.
	MaxExternalVerdictReviewsPerHour = 60
)

// ExternalVerdictGrant grants one GitHub login the reviewer role for the
// external verdict route. Login is matched literally (after trimming and case
// folding); no pattern ever applies to a login. Role must be exactly reviewer.
// Repos is the list of scopes the grant reaches. Each scope is an exact
// owner/name, an owner/* for every repository under that owner, the sentinel
// @managed for the repositories this hive manages, or * for every repository
// (single-tenant hives only). An omitted or empty Repos means @managed: the
// grant covers every repository the hive manages, resolved when it is used, so
// a repository added to the hive later is covered with no grant edit
// (hivecommons/hive#26099). That default is bounded to the hive's own managed
// set and never reaches a repository the hive does not manage; * is never
// implied. A non-empty Repos means exactly the scopes it lists.
type ExternalVerdictGrant struct {
	Login string   `yaml:"login" json:"login"`
	Role  string   `yaml:"role" json:"role"`
	Repos []string `yaml:"repos,omitempty" json:"repos"`
}

// EffectiveRepos is the scope list the grant is matched with: Repos as
// written, or the single scope @managed when Repos is omitted or empty. Only
// an empty list takes the default. A list that carries entries is used
// exactly as written, so a list of blank or malformed entries (which Validate
// refuses) still matches nothing instead of widening to the managed set.
func (g ExternalVerdictGrant) EffectiveRepos() []string {
	if len(g.Repos) == 0 {
		return []string{ExternalVerdictScopeManagedRepos}
	}
	return g.Repos
}

// CoversAllManagedRepos reports whether the grant follows the managed set by
// itself: it carries @managed (written or defaulted) or *. Such a grant cannot
// drift when project.repos changes.
func (g ExternalVerdictGrant) CoversAllManagedRepos() bool {
	repos := g.EffectiveRepos()
	return externalVerdictGrantCarries(repos, ExternalVerdictScopeManagedRepos) ||
		externalVerdictGrantCarries(repos, ExternalVerdictScopeAllRepos)
}

// UncoveredManagedRepos returns the repositories in managedRepos
// (Config.ManagedRepos) that the grant does not reach, in the order the hive
// lists them. It is how grant drift is made visible: a grant that enumerates
// repositories is never widened automatically, so a repository added to the
// hive after the grant was written shows up here until an operator adds it or
// switches the grant to @managed. The result is empty, never nil, when the
// grant reaches every managed repository.
func (g ExternalVerdictGrant) UncoveredManagedRepos(managedRepos []string) []string {
	uncovered := []string{}
	repos := g.EffectiveRepos()
	seen := map[string]bool{}
	for _, managed := range managedRepos {
		key := normalizeExternalVerdictRepo(managed)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		if _, ok := ExternalVerdictRepoScope(repos, managed, managedRepos); !ok {
			uncovered = append(uncovered, strings.TrimSpace(managed))
		}
	}
	return uncovered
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
	// ReviewerLimitPerHour is how many external verdicts one reviewer may
	// submit in an hour, across every PR. This is a backstop against a
	// runaway client, not a budget: it exists so a looping or
	// misconfigured Clanker cannot flood the hive, and it should be raised
	// to whatever an owner-run fleet needs. Nil keeps the default (30). Each
	// perspective verdict costs one admission, so the value must be at least
	// the number of configured perspectives or a PR could never be fully
	// reviewed. An explicit zero or negative value is refused rather than
	// silently replaced by the default.
	ReviewerLimitPerHour *int `yaml:"reviewer_limit_per_hour,omitempty" json:"reviewer_limit_per_hour,omitzero"`
	// PRLimitPerHour is how many external verdicts all external reviewers
	// together may submit for one PR in an hour. Same backstop semantics as
	// ReviewerLimitPerHour: it protects the forge and the PR thread from a
	// runaway client, not a review budget. Nil keeps the default (10). An
	// explicit zero or negative value is refused.
	PRLimitPerHour *int `yaml:"pr_limit_per_hour,omitempty" json:"pr_limit_per_hour,omitzero"`
	// ReviewsPerRunnerPerHour sizes the reviewer limit of a login that holds
	// a reviewer grant in hub.clanker_agent_grants with a max_runners cap:
	// that login may submit max_runners x perspectives x this many verdicts
	// an hour, or ReviewerLimitPerHour when that is larger. A login with no
	// such grant, or a grant with no cap, keeps ReviewerLimitPerHour. Nil
	// keeps the default (6). An explicit zero, a negative value, or one above
	// MaxExternalVerdictReviewsPerHour is refused.
	ReviewsPerRunnerPerHour *int `yaml:"reviews_per_runner_per_hour,omitempty" json:"reviews_per_runner_per_hour,omitzero"`
	// PRReviewsPerHour is how many complete reviews (one verdict per
	// perspective) one PR may receive in an hour: the per-PR limit is
	// perspectives x this, or PRLimitPerHour when that is larger, so one head
	// always fits a full perspective set and a bounded number of re-reviews
	// whatever the perspective count. Nil keeps the default (3). Same
	// refusals as ReviewsPerRunnerPerHour.
	PRReviewsPerHour *int `yaml:"pr_reviews_per_hour,omitempty" json:"pr_reviews_per_hour,omitzero"`
}

// IsZero lets yaml omitempty drop the block while it is disabled and empty,
// so the zero value serialises exactly as it loads: off.
func (c ExternalVerdictsConfig) IsZero() bool {
	return !c.Enabled && len(c.Grants) == 0 && c.ReviewerLimitPerHour == nil && c.PRLimitPerHour == nil &&
		c.ReviewsPerRunnerPerHour == nil && c.PRReviewsPerHour == nil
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

// EffectiveReviewsPerRunnerPerHour returns the configured complete reviews
// each granted runner may deliver in an hour, or the default when unset.
func (c ExternalVerdictsConfig) EffectiveReviewsPerRunnerPerHour() int {
	if c.ReviewsPerRunnerPerHour != nil {
		return *c.ReviewsPerRunnerPerHour
	}
	return DefaultExternalVerdictReviewsPerRunnerPerHour
}

// EffectivePRReviewsPerHour returns the configured complete reviews one PR
// may receive in an hour, or the default when unset.
func (c ExternalVerdictsConfig) EffectivePRReviewsPerHour() int {
	if c.PRReviewsPerHour != nil {
		return *c.PRReviewsPerHour
	}
	return DefaultExternalVerdictPRReviewsPerHour
}

// ReviewerLimitPerHourForFleet is the reviewer limit of a login granted
// grantedRunners reviewer runners on a hive that reviews with perspectiveCount
// perspectives: grantedRunners x perspectiveCount x
// EffectiveReviewsPerRunnerPerHour, never below
// EffectiveReviewerLimitPerHour. Zero runners (no grant, or a grant with no
// cap) is exactly the base limit, so the fleet budget can only ever raise a
// login's limit and an ungranted login is held to what it always was.
func (c ExternalVerdictsConfig) ReviewerLimitPerHourForFleet(grantedRunners, perspectiveCount int) int {
	limit := c.EffectiveReviewerLimitPerHour()
	if grantedRunners <= 0 || perspectiveCount <= 0 {
		return limit
	}
	// perRunner is small: the rate is validated to at most
	// MaxExternalVerdictReviewsPerHour and the perspective count is a list
	// length. max_runners is only validated as non-negative, so a product
	// that would overflow is refused here and the login keeps the base: an
	// absurd max_runners fails toward the stricter limit instead of wrapping
	// into an arbitrary one.
	perRunner := perspectiveCount * c.EffectiveReviewsPerRunnerPerHour()
	if perRunner <= 0 || grantedRunners > math.MaxInt/perRunner {
		return limit
	}
	if fleet := grantedRunners * perRunner; fleet > limit {
		limit = fleet
	}
	return limit
}

// PRLimitPerHourForPerspectives is the per-PR limit on a hive that reviews
// with perspectiveCount perspectives: perspectiveCount x
// EffectivePRReviewsPerHour, never below EffectivePRLimitPerHour.
func (c ExternalVerdictsConfig) PRLimitPerHourForPerspectives(perspectiveCount int) int {
	limit := c.EffectivePRLimitPerHour()
	if perspectiveCount <= 0 {
		return limit
	}
	if scaled := perspectiveCount * c.EffectivePRReviewsPerHour(); scaled > limit {
		limit = scaled
	}
	return limit
}

// ExternalVerdictGrantedRunners is how many reviewer runners login is granted
// to run on this hive: the max_runners of its reviewer entry in
// hub.clanker_agent_grants, provided hub.clanker_agent_roles lets a Clanker
// run the reviewer role at all. It is 0 for a login with no such grant and
// for a grant that sets no cap: "no cap" names no fleet size, and an
// unbounded budget is not an abuse bound, so an operator sizes the verdict
// budget by writing max_runners.
func (c *Config) ExternalVerdictGrantedRunners(login string) int {
	if c == nil {
		return 0
	}
	if allowed, _ := c.HubView().ClankerAgentAllowed(login, ExternalVerdictRoleReviewer); !allowed {
		return 0
	}
	return c.HubView().ClankerAgentGrantMaxRunners(login, ExternalVerdictRoleReviewer)
}

// ExternalVerdictReviewerLimitPerHour is the reviewer limit login is held to:
// the fleet-scaled limit for the runners it is granted, or the base limit
// when it is granted none. A nil config answers the default.
func (c *Config) ExternalVerdictReviewerLimitPerHour(login string) int {
	if c == nil {
		return DefaultExternalVerdictReviewerLimitPerHour
	}
	return c.Review.ExternalVerdicts.ReviewerLimitPerHourForFleet(c.ExternalVerdictGrantedRunners(login), c.Review.EffectivePerspectiveCount())
}

// ExternalVerdictPRLimitPerHour is the per-PR limit this hive applies, scaled
// to the perspectives it reviews with. A nil config answers the default.
func (c *Config) ExternalVerdictPRLimitPerHour() int {
	if c == nil {
		return DefaultExternalVerdictPRLimitPerHour
	}
	return c.Review.ExternalVerdicts.PRLimitPerHourForPerspectives(c.Review.EffectivePerspectiveCount())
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
		repos := grant.EffectiveRepos()
		if _, ok := ExternalVerdictRepoScope(repos, repo, managedRepos); !ok {
			return false, externalVerdictGrantMissReason(login, repo, repos, managedRepos)
		}
		return true, ""
	}
	return false, fmt.Sprintf("contributor %q has no external review verdict grant; add review.external_verdicts.grants login=%q role=%q (repos omitted covers every repository this hive manages)", login, login, ExternalVerdictRoleReviewer)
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
	carriesManaged := externalVerdictGrantCarries(patterns, ExternalVerdictScopeManagedRepos)
	if carriesManaged {
		if len(managedRepos) == 0 {
			return reason + fmt.Sprintf("; %q resolved against an empty managed set: project.repos is empty or no entry could be qualified by project.org", ExternalVerdictScopeManagedRepos)
		}
		return reason + fmt.Sprintf("; %q covers only the repositories this hive manages (project.repos), and %q is not one of them", ExternalVerdictScopeManagedRepos, repo)
	}
	if externalVerdictRepoInList(managedRepos, repo) {
		// Grant drift: the hive manages this repository but the grant
		// enumerates others. Say how to fix it, and how to stop it recurring.
		reason += fmt.Sprintf("; this hive manages %q: add it to the grant's repos, or set repos to [%q] (or omit repos) so the grant follows every repository the hive manages", repo, ExternalVerdictScopeManagedRepos)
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
	if err := validateExternalVerdictReviewRate("reviews_per_runner_per_hour", c.ReviewsPerRunnerPerHour, DefaultExternalVerdictReviewsPerRunnerPerHour); err != nil {
		return err
	}
	return validateExternalVerdictReviewRate("pr_reviews_per_hour", c.PRReviewsPerHour, DefaultExternalVerdictPRReviewsPerHour)
}

// validateExternalVerdictReviewRate refuses a review-rate knob that is not
// between 1 and MaxExternalVerdictReviewsPerHour. Unset is valid and means
// the default.
func validateExternalVerdictReviewRate(field string, value *int, fallback int) error {
	if value == nil {
		return nil
	}
	if *value <= 0 {
		return fmt.Errorf("review.external_verdicts.%s must be a positive whole number, got %d; omit it to use the default of %d",
			field, *value, fallback)
	}
	if *value > MaxExternalVerdictReviewsPerHour {
		return fmt.Errorf("review.external_verdicts.%s is %d, above the maximum of %d complete reviews an hour",
			field, *value, MaxExternalVerdictReviewsPerHour)
	}
	return nil
}

// Validate refuses a grant list that could never authorise anything, that
// names a role this route does not understand, or that carries a malformed
// repository scope. A grant with no repos at all is valid and means @managed
// (ExternalVerdictGrant.EffectiveRepos); a blank entry inside a list is still
// refused. It runs at config load so a typo is reported where it is written
// rather than as a refused review.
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
			// No list: the grant defaults to @managed. Key it as that scope
			// so a second defaulted grant for the login is the duplicate it is.
			key := login + "\x00" + ExternalVerdictScopeManagedRepos
			if seen[key] {
				return fmt.Errorf("review.external_verdicts.grants[%d]: duplicate grant for %q in %q", i, login, ExternalVerdictScopeManagedRepos)
			}
			seen[key] = true
			continue
		}
		for j, repo := range grant.Repos {
			repo = strings.TrimSpace(repo)
			if !ExternalVerdictRepoPatternValid(repo) {
				return fmt.Errorf("review.external_verdicts.grants[%d].repos[%d]: %q must be owner/name, owner/*, %q or %q; omit repos entirely to cover every repository this hive manages",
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
