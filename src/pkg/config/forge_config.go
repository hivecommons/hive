package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	cruxconfig "github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/pkg/attention"
)

// AppSignedCommitsEnabled reports whether the PR-request watcher re-authors
// agent branches through createCommitOnBranch so their commits are GitHub-
// signed. Opt-in: nil and false both mean off. See AppSignedCommits.
func (g GitHubConfig) AppSignedCommitsEnabled() bool {
	return g.AppSignedCommits != nil && *g.AppSignedCommits
}

// SelfAuthorizationHoldEnabled reports whether the #5117 self-authorization
// hold is active for this hive without considering ACMM level. Default ON
// preserves the existing policy for callers that have not been wired to the
// live level-aware resolver.
func (g GitHubConfig) SelfAuthorizationHoldEnabled() bool {
	return g.SelfAuthorizationHoldEnabledAtLevel(0)
}

// SelfAuthorizationHoldEnabledAtLevel reports whether the #5117
// self-authorization hold is active at the provided live ACMM level. Explicit
// env/config values win; otherwise L6 autonomous defaults the policy off.
func (g GitHubConfig) SelfAuthorizationHoldEnabledAtLevel(acmmLevel int) bool {
	if g.selfAuthorizationHoldEnvOverride != nil {
		return *g.selfAuthorizationHoldEnvOverride
	}
	if g.SelfAuthorizationHold == nil {
		return acmmLevel < MaxACMMLevel
	}
	return *g.SelfAuthorizationHold
}

// SelfAuthorizationHoldEnvOverrideSet reports whether
// HIVE_SELF_AUTHORIZATION_HOLD is currently forcing the effective value.
func (g GitHubConfig) SelfAuthorizationHoldEnvOverrideSet() bool {
	return g.selfAuthorizationHoldEnvOverride != nil
}

// GitHubIdentities lists optional GitHub App identities that act beside the
// author App (github.app_id). Phase 1 of #20153 defines only the reviewer
// identity; nothing reads it yet, so setting it changes no behaviour.
type GitHubIdentities struct {
	// Reviewer is a second, least-privilege App that posts reviews so they do
	// not come from the same bot that authored the PR. Its APPROVE is always
	// posted as COMMENT, and merge stays on the author App.
	Reviewer *GitHubAppIdentity `yaml:"reviewer,omitempty" json:"reviewer,omitempty"`
}

// GitHubAppIdentity names one GitHub App installation.
type GitHubAppIdentity struct {
	AppID          int64 `yaml:"app_id" json:"app_id"`
	InstallationID int64 `yaml:"installation_id" json:"installation_id"`
	// KeyFile is optional; empty means the per-app-id lookup
	// (gh-app-key-<app_id>.pem, see pkg/appkey).
	KeyFile string `yaml:"key_file,omitempty" json:"key_file,omitempty"`
	// AppSlug is optional; it gives the "<slug>[bot]" login.
	AppSlug string `yaml:"app_slug,omitempty" json:"app_slug,omitempty"`
	// AllowApprove is NOT a setting. A reviewer APPROVE is always posted as
	// COMMENT (maintainer decision on #20153). The field exists only so the
	// loader can see the key and refuse it, instead of the YAML decoder
	// silently dropping it.
	AllowApprove interface{} `yaml:"allow_approve,omitempty" json:"-"`
}

// AllowedInstallationAccount names one GitHub account a hive accepts App
// installations from. ID is the account's numeric ID and is the only field
// matched: logins can be renamed and then re-registered by someone else.
// Login is a readable label for the dashboard and logs.
type AllowedInstallationAccount struct {
	ID    int64  `yaml:"id" json:"id"`
	Login string `yaml:"login,omitempty" json:"login,omitempty"`
}

// GitHubWebhooksConfig holds the owner's explicit webhook stance for this
// hive (hivecommons/hive#23188).
type GitHubWebhooksConfig struct {
	// PollingOnly declares that this hive cannot receive webhooks at all
	// (behind NAT, on a private tailnet, ...), so polling is the intended
	// mode rather than a silent fallback. While set, the dashboard raises
	// neither webhook banner and /api/status reports mode_reason_code
	// owner_chose_polling instead of no_secret/no_deliveries. The API-budget
	// cost of polling stays visible in the rate-limit views; this only
	// silences the "set up a webhook" banners the owner cannot act on. A
	// hive that never had a delivery and whose payload URL names a host
	// GitHub cannot reach is detected without it (#23269); this key is the
	// override for cases that detection misses.
	PollingOnly bool `yaml:"polling_only,omitempty" json:"polling_only,omitempty"`
}

// WebhookPollingOnly reports whether the owner declared this hive
// polling-only (github.webhooks.polling_only). Default false preserves the
// #22441 webhook banners.
func (g GitHubConfig) WebhookPollingOnly() bool {
	return g.Webhooks.PollingOnly
}

type GitHubConfig struct {
	SharedUIDReadToken bool   `yaml:"shared_uid_read_token,omitempty" json:"shared_uid_read_token,omitempty"`
	AppID              int64  `yaml:"app_id"`
	InstallationID     int64  `yaml:"installation_id"`
	DocsInstallationID int64  `yaml:"docs_installation_id"`
	KeyFile            string `yaml:"key_file"`
	Token              string `yaml:"token"`
	// Identities holds optional extra GitHub App identities beside the author
	// App above. Absent by default; see GitHubIdentities (#20153).
	Identities    *GitHubIdentities    `yaml:"identities,omitempty" json:"identities,omitempty"`
	OAuthClientID string               `yaml:"oauth_client_id"`
	Mentions      GitHubMentionsConfig `yaml:"mentions,omitempty" json:"mentions,omitempty"`
	Actions       GitHubActionsConfig  `yaml:"actions,omitempty" json:"actions,omitempty"`
	// PRDetailTTLS bounds reuse of per-PR detail GETs whose head SHA and
	// updated_at still match the cheap /pulls list payload.
	PRDetailTTLS int `yaml:"pr_detail_ttl_s,omitempty"`
	// GraphQLPRBatch replaces per-PR detail/check-run fan-out during scans with
	// one paginated GraphQL query per repository. Default ON (nil == true).
	GraphQLPRBatch *bool `yaml:"graphql_pr_batch,omitempty" json:"graphql_pr_batch,omitempty"`
	// GraphQLPRBatchPageSize controls the pullRequests(first:) page size.
	// Zero uses DefaultGraphQLPRBatchPageSize.
	GraphQLPRBatchPageSize int `yaml:"graphql_pr_batch_page_size,omitempty" json:"graphql_pr_batch_page_size,omitempty"`
	// AdditionalBotLogins lists other App-bot accounts (e.g. a second hive's
	// "<slug>[bot]") whose issues count as hive-filed for twin, fold and
	// rejected-twin dedupe. Also the only identity source for PAT-auth hives.
	AdditionalBotLogins []string `yaml:"additional_bot_logins,omitempty" json:"additional_bot_logins,omitempty"`
	// AllowedInstallationAccounts lists the GitHub accounts (orgs or users)
	// this hive accepts GitHub App installations from, by numeric account ID
	// (hivecommons/hive#22836). A public App can be installed by anyone; when
	// this list is non-empty an installation on any other account is never
	// used to mint a token, its webhooks are dropped before any handler runs,
	// and it is reported on the dashboard. It is only uninstalled when
	// RemoveOffListInstallations is also set. Empty keeps today's behavior.
	// See docs/github-app-setup.md#restricting-which-accounts-may-install-the-app.
	AllowedInstallationAccounts []AllowedInstallationAccount `yaml:"allowed_installation_accounts,omitempty" json:"allowed_installation_accounts,omitempty"`
	// RemoveOffListInstallations opts in to deleting (DELETE
	// /app/installations/{id}, which only the installing account can undo)
	// every installation AllowedInstallationAccounts refuses, on its
	// installation webhook and at startup. Off by default: the allowlist is
	// report-only and refused installations stay installed.
	RemoveOffListInstallations bool `yaml:"remove_off_list_installations,omitempty" json:"remove_off_list_installations,omitempty"`
	// AgentReserveFloor reserves hourly GitHub REST calls for the hive itself
	// before per-agent proxy budgets spend the remainder.
	AgentReserveFloor int `yaml:"agent_reserve_floor,omitempty" json:"agent_reserve_floor,omitempty"`
	// Forge_ names the GitHub instance this hive's App and repos live on, as a
	// bare host: "github.com" or "github.ibm.com". It is the SINGLE
	// AUTHORITATIVE identity field — app_id, app_slug, api_url and base_url are
	// all derivable from it (see Forge, ResolvedAppID, forgeIdentities).
	//
	// Read it through the Forge() method, never directly: Forge() applies the
	// dual-read fallback that keeps a not-yet-backfilled spoke resolving exactly
	// as it does today. The trailing underscore exists solely because the method
	// owns the good name; the YAML key is a clean `forge`.
	//
	// Empty is valid during the migration window and means "infer from the URL
	// fields". Once the fleet is backfilled it becomes mandatory — per the
	// owner: explicitly defined on every spoke on every cluster, no empties, no
	// inheritance. The implicit empty is what disguised the 2026-07-31 damage.
	Forge_ string `yaml:"forge,omitempty"`
	// AppSlug is the GitHub App URL slug for the install link.
	// For public GitHub: "hivecommons-hive". For GHE: your app's slug.
	AppSlug string `yaml:"app_slug"`
	// APIURL is the GitHub API base URL. Defaults to DefaultGitHubAPIURL.
	// For GitHub Enterprise, set to e.g. "https://github.ibm.com/api/v3".
	APIURL string `yaml:"api_url"`
	// UnreachableThreshold is how many consecutive failed governor ticks mark
	// GitHub unreachable on the dashboard. Zero uses the default (3);
	// HIVE_GITHUB_UNREACHABLE_THRESHOLD overrides it.
	UnreachableThreshold int `yaml:"unreachable_threshold,omitempty" json:"unreachable_threshold,omitempty"`
	// APIReserve is the core REST quota floor where Hive sheds optional work.
	APIReserve int `yaml:"api_reserve,omitempty"`
	// APICritical is the lower core REST quota floor where Hive enters critical mode.
	APICritical int `yaml:"api_critical,omitempty"`
	// ETagCacheMaxMB bounds the memory (MiB of gzip-compressed bodies) the
	// shared GitHub conditional-request (ETag / 304) cache may hold. Zero
	// uses DefaultGitHubETagCacheMaxMB; HIVE_GITHUB_ETAG_CACHE_MAX_MB
	// overrides the file. A full cache evicts bodies other pollers are about
	// to revalidate, turning free 304s back into charged fetches.
	ETagCacheMaxMB int `yaml:"etag_cache_max_mb,omitempty" json:"etag_cache_max_mb,omitempty"`
	// ETagCacheMaxEntries bounds how many responses the ETag cache holds
	// regardless of size. Zero uses DefaultGitHubETagCacheMaxEntries;
	// HIVE_GITHUB_ETAG_CACHE_MAX_ENTRIES overrides the file.
	ETagCacheMaxEntries int `yaml:"etag_cache_max_entries,omitempty" json:"etag_cache_max_entries,omitempty"`
	// BaseURL is the GitHub web base URL. Defaults to DefaultGitHubBaseURL.
	// For GitHub Enterprise, set to e.g. "https://github.ibm.com".
	BaseURL string `yaml:"base_url"`
	// AppAuthoredPRs controls App-bot authorship: when enabled AND ai_author is
	// empty, agents author PRs/commits as the GitHub App bot ("<slug>[bot]") via
	// the App installation token, instead of the Copilot-login user.
	//
	// It is a *bool so absent (nil) is distinct from an explicit false. Default is
	// ON (see AppAuthoredPRsEnabled): App-bot authorship is now the fleet norm, so
	// a hive that says nothing gets it. Set `app_authored_prs: false` to opt a
	// specific hive OUT. This only affects write-capable hives — the token is
	// injected solely for agents whose tier CanPush() and only when a real App is
	// installed (m.appAuth != nil), so an App-less or advisory hive is unaffected.
	AppAuthoredPRs *bool `yaml:"app_authored_prs,omitempty"`
	// AppSignedCommits makes every agent-opened PR carry commits that GitHub
	// itself signed. Agents commit with plain git in their pane and cannot sign:
	// a GitHub App has no account to hold a GPG or SSH key. GitHub does sign
	// commits created through the createCommitOnBranch GraphQL mutation and
	// marks them Verified, so when this is on the PR-request watcher — the one
	// server-side choke point every agent PR passes through — re-authors the
	// head branch through that mutation with the App installation token before
	// opening the PR: one commit, signed by GitHub, authored by "<slug>[bot]",
	// carrying the agents' original messages (DCO trailers included). Without
	// it a `required_signatures` ruleset on the base branch blocks every agent
	// PR from merging no matter who approves it.
	//
	// Opt-in (nil == false) — it rewrites the agent's branch. Only meaningful
	// with an installed App; PAT-authenticated hives ignore it. Falls back to the
	// plain push, with a WARN and a reason in the request's result file, for
	// changes the mutation cannot express (file modes, symlinks, submodules) or
	// that are too large — the PR still opens, just unsigned.
	AppSignedCommits *bool `yaml:"app_signed_commits,omitempty"`
	// SelfAuthorizationHold controls the #5117 self-authorization hold: when
	// enabled, an App-authored PR whose only tracked rationale is an
	// unacknowledged hive-filed issue receives `hold` plus an explanatory
	// notice. Default ON (nil == true) so existing hives keep the current
	// governance behavior. Set `self_authorization_hold: false` or
	// HIVE_SELF_AUTHORIZATION_HOLD=false to disable it for a hive.
	SelfAuthorizationHold *bool `yaml:"self_authorization_hold,omitempty" json:"self_authorization_hold,omitempty"`
	// selfAuthorizationHoldEnvOverride is set by HIVE_SELF_AUTHORIZATION_HOLD
	// and intentionally never serialized: process env must remain the effective
	// override even if the dashboard updates the persisted YAML field at runtime.
	selfAuthorizationHoldEnvOverride *bool `yaml:"-" json:"-"`
	// ReporterTrustHold controls the #9665 reporter-trust hold: when active, an
	// App-authored PR whose rationale traces only to an issue reporter that
	// project.issue_filter.reporter_trust does not trust receives `hold` at
	// every ACMM level. Default nil follows reporter_trust.enabled so switching
	// the gate on covers both admission and merge; an explicit value or
	// HIVE_REPORTER_TRUST_HOLD decides on its own.
	ReporterTrustHold *bool `yaml:"reporter_trust_hold,omitempty" json:"reporter_trust_hold,omitempty"`
	// reporterTrustHoldEnvOverride is set by HIVE_REPORTER_TRUST_HOLD and never
	// serialized; process env remains the effective override at runtime.
	reporterTrustHoldEnvOverride *bool `yaml:"-" json:"-"`
	// Notifications governs how loudly the hive's own PR bookkeeping reaches
	// people. Every new issue comment and every review submission emails
	// the author and every watcher; editing an existing comment does not.
	// See GitHubNotificationsConfig.
	Notifications GitHubNotificationsConfig `yaml:"notifications,omitempty" json:"notifications,omitempty"`
	// Attention is an opt-in, single-admitter condition episode ledger.
	Attention attention.Config `yaml:"attention,omitempty" json:"attention,omitempty"`
	// Webhooks holds the owner's explicit webhook stance; see
	// GitHubWebhooksConfig (#23188).
	Webhooks GitHubWebhooksConfig `yaml:"webhooks,omitempty" json:"webhooks,omitempty"`
	// OAuthBaseURLOverride and OAuthAPIURLOverride redirect the DEVICE-FLOW LOGIN
	// endpoints away from public github.com. They are a TEST SEAM ONLY — see the
	// comment on OAuthBaseURL(). They carry the `-` yaml tag so they can never be
	// set from a hive.yaml, on the hub, or over the config API: only Go code in a
	// test can assign them.
	OAuthBaseURLOverride string `yaml:"-"`
	OAuthAPIURLOverride  string `yaml:"-"`
}

// PlaceholderAppID is the sentinel `github.app_id` written into a hive's config
// when the hive is provisioned BEFORE its real GitHub App exists — a pooled
// "available-*" placeholder, or a hive whose owner has not installed the App
// yet. Config validation requires either github.token or github.app_id, so the
// seed cannot leave app_id empty; this value fills the slot without ever naming
// a real App.
//
// It is NOT a valid GitHub App ID and must never be handed to
// github.NewAppAuth. Every test for "is a GitHub App configured?" must use
// GitHubConfig.HasApp() rather than a bare `AppID != 0` — the sentinel is
// non-zero, so a bare zero-test reports a placeholder as a real App. That is
// exactly the bug that put hosted hives into permanent CrashLoopBackOff: the
// moment installation_id became non-zero (the owner installed the App), the
// spoke committed to App auth, failed to read a PEM that was never provisioned,
// and exited before the HTTP listener bound — invisible from the dashboard.
const PlaceholderAppID int64 = 999999999

// PlaceholderOrgPrefixes are the project.org prefixes a pooled hosted slot
// carries before it is claimed: the pool replenisher seeds "available-<id>",
// and older slots carry the legacy "placeholder" form. An unclaimed slot is
// NOT org-less — the hub templates this synthetic org into the spoke
// hive.yaml — so every "is this hive onboarded yet?" test must consult this
// list rather than only checking for an empty org (#17593).
var PlaceholderOrgPrefixes = []string{"available-", "placeholder"}

// IsPlaceholderOrg reports whether org is the synthetic project.org of an
// unclaimed pool slot (case-insensitive, surrounding whitespace ignored). An
// empty org is NOT a placeholder; callers that also treat "no org at all" as
// unclaimed must test for that separately.
func IsPlaceholderOrg(org string) bool {
	org = strings.ToLower(strings.TrimSpace(org))
	if org == "" {
		return false
	}
	for _, pre := range PlaceholderOrgPrefixes {
		if strings.HasPrefix(org, pre) {
			return true
		}
	}
	return false
}

const (
	// DefaultGitHubPRDetailTTL is the default freshness window for cached
	// GET /repos/{owner}/{repo}/pulls/{number} detail responses.
	DefaultGitHubPRDetailTTL      = 30 * time.Minute
	GitHubPRDetailTTLEnv          = "HIVE_GITHUB_PR_DETAIL_TTL"
	DefaultGraphQLPRBatchPageSize = 50
)

// GitHub ETag response cache bounds (github.etag_cache_max_mb /
// github.etag_cache_max_entries). The defaults were raised from 64 MiB /
// 4096 entries: a busy multi-repo hive filled 64 MiB within hours and the
// evictions pushed its hourly REST usage back toward the installation limit.
// Bodies are stored gzip-compressed, so a MiB holds several MiB of JSON.
const (
	DefaultGitHubETagCacheMaxMB      = 128
	MaxGitHubETagCacheMaxMB          = 2048
	DefaultGitHubETagCacheMaxEntries = 8192
	MaxGitHubETagCacheMaxEntries     = 1 << 20
	GitHubETagCacheMaxMBEnv          = "HIVE_GITHUB_ETAG_CACHE_MAX_MB"
	GitHubETagCacheMaxEntriesEnv     = "HIVE_GITHUB_ETAG_CACHE_MAX_ENTRIES"
)

// EffectiveETagCacheMaxBytes is the ETag cache byte bound in bytes: the
// configured MiB, or the default when unset.
func (g GitHubConfig) EffectiveETagCacheMaxBytes() int {
	mb := g.ETagCacheMaxMB
	if mb <= 0 {
		mb = DefaultGitHubETagCacheMaxMB
	}
	return mb << 20
}

// EffectiveETagCacheMaxEntries is the ETag cache entry bound, or the default
// when unset.
func (g GitHubConfig) EffectiveETagCacheMaxEntries() int {
	if g.ETagCacheMaxEntries <= 0 {
		return DefaultGitHubETagCacheMaxEntries
	}
	return g.ETagCacheMaxEntries
}

// ValidateETagCacheLimits applies the bounds config.Validate enforces at boot
// to a (possibly partial) edit, so the Settings dialog cannot save a value the
// next start would reject.
func ValidateETagCacheLimits(maxMB, maxEntries int) error {
	if maxMB < 0 || maxMB > MaxGitHubETagCacheMaxMB {
		return fmt.Errorf("github.etag_cache_max_mb must be between 1 and %d, or 0 for the default (%d)", MaxGitHubETagCacheMaxMB, DefaultGitHubETagCacheMaxMB)
	}
	if maxEntries < 0 || maxEntries > MaxGitHubETagCacheMaxEntries {
		return fmt.Errorf("github.etag_cache_max_entries must be between 1 and %d, or 0 for the default (%d)", MaxGitHubETagCacheMaxEntries, DefaultGitHubETagCacheMaxEntries)
	}
	return nil
}

func (g GitHubConfig) PRDetailTTL() time.Duration {
	if raw := strings.TrimSpace(os.Getenv(GitHubPRDetailTTLEnv)); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d >= 0 {
			return d
		}
		if secs, err := strconv.Atoi(raw); err == nil && secs >= 0 {
			return time.Duration(secs) * time.Second
		}
	}
	if g.PRDetailTTLS > 0 {
		return time.Duration(g.PRDetailTTLS) * time.Second
	}
	return DefaultGitHubPRDetailTTL
}

func (g GitHubConfig) GraphQLPRBatchEnabled() bool {
	return g.GraphQLPRBatch == nil || *g.GraphQLPRBatch
}

func (g GitHubConfig) EffectiveGraphQLPRBatchPageSize() int {
	return NormalizeGraphQLPRBatchPageSize(g.GraphQLPRBatchPageSize)
}

func NormalizeGraphQLPRBatchPageSize(n int) int {
	if n <= 0 {
		return DefaultGraphQLPRBatchPageSize
	}
	if n > 100 {
		return 100
	}
	return n
}

const (
	// DefaultGitHubAPIURL is the default GitHub API endpoint (public github.com).
	DefaultGitHubAPIURL = "https://api.github.com"
	// DefaultGitHubBaseURL is the default GitHub web URL (public github.com).
	DefaultGitHubBaseURL = "https://github.com"
	// LegacyGitHubAppSlug is the previous public Hive GitHub App slug. Hosted
	// hives may still have it in runtime YAML; public github.com resolutions
	// normalize it to DefaultGitHubAppSlug.
	LegacyGitHubAppSlug = "kubestellar-hive"
	// DefaultGitHubAppSlug is the current public Hive GitHub App slug.
	DefaultGitHubAppSlug = "hivecommons-hive"
	// DefaultOAuthClientID is the PUBLIC github.com Hive App client ID used for
	// device-flow login. Login is always github.com (see OAuthBaseURL), so this
	// is the correct client for every hive — including GHE hives, whose users
	// still sign in with a github.com identity. No secret; safe to hardcode.
	DefaultOAuthClientID = "Ov23ligE2p0gjXg6xAUf"
)

// GitLabConfig configures the GitLab forge (used when project.forge == "gitlab").
// It is entirely additive: a config that never mentions gitlab is unaffected,
// and the zero value points at public gitlab.com.
//
// The token itself is NOT stored here. Following Hive's no-hardcoded-secrets
// rule, TokenEnv names the environment variable to read the GitLab access token
// from at runtime (default GITLAB_TOKEN); the secret is never written to config.
type GitLabConfig struct {
	// URL is the GitLab instance root, e.g. "https://gitlab.com" (default) or a
	// self-managed instance "https://gitlab.example.com". The "/api/v4" path is
	// appended by the client.
	URL string `yaml:"gitlab_url,omitempty"`
	// ForgeTokens names where the GitLab access token is read from: the env
	// var token_env (default DefaultGitLabTokenEnv) or the file
	// token_file, which must sit under an allowed secret dir. The token value
	// is never persisted in config.
	cruxconfig.ForgeTokens `yaml:",inline"`
	// OAuthClientID is the client id of the GitLab OAuth application used for
	// dashboard sign-in (hivecommons/hive#22087). Not a secret: GitLab shows
	// it on the application page and it is only ever paired with the client
	// secret, which is read from an env var. Empty (the default) turns the
	// GitLab login provider off.
	OAuthClientID string `yaml:"oauth_client_id,omitempty"`
	// OAuthClientSecretEnv names the env var holding the GitLab OAuth
	// application's client secret (default DefaultGitLabOAuthSecretEnv). The
	// value is never persisted in config.
	OAuthClientSecretEnv string `yaml:"oauth_client_secret_env,omitempty"`
	// WebhookSecretEnv names the env var holding the shared secret GitLab
	// sends back in the X-Gitlab-Token header on every webhook delivery
	// (default DefaultGitLabWebhookSecretEnv). The value is never persisted
	// in config.
	WebhookSecretEnv string `yaml:"webhook_secret_env,omitempty"`
}

const (
	// DefaultGitLabURL is the public GitLab SaaS instance root.
	DefaultGitLabURL = "https://gitlab.com"
	// DefaultGitLabTokenEnv is the default env var name for the GitLab token.
	DefaultGitLabTokenEnv = "GITLAB_TOKEN"
	// DefaultGitLabOAuthSecretEnv is the default env var name for the GitLab
	// OAuth application's client secret.
	DefaultGitLabOAuthSecretEnv = "GITLAB_OAUTH_CLIENT_SECRET" // #nosec G101 -- the env var name, not a credential.
	// DefaultGitLabWebhookSecretEnv is the default env var name for the
	// GitLab webhook secret.
	DefaultGitLabWebhookSecretEnv = "GITLAB_WEBHOOK_SECRET" // #nosec G101 -- the env var name, not a credential.
)

// InstanceURL returns the configured GitLab instance root, defaulting to
// DefaultGitLabURL when unset.
func (g GitLabConfig) InstanceURL() string {
	if g.URL == "" {
		return DefaultGitLabURL
	}
	return g.URL
}

// Credentials returns the GitLab block's token sources.
func (g GitLabConfig) Credentials() cruxconfig.ForgeCredentials {
	return cruxconfig.ForgeCredentials{DefaultEnv: DefaultGitLabTokenEnv, Tokens: g.ForgeTokens}
}

// OAuthClientSecret returns the GitLab OAuth application's client secret from
// the env var OAuthClientSecretEnv names (default DefaultGitLabOAuthSecretEnv),
// or "" when it is unset. The value never enters config or logs.
func (g GitLabConfig) OAuthClientSecret() string {
	name := strings.TrimSpace(g.OAuthClientSecretEnv)
	if name == "" {
		name = DefaultGitLabOAuthSecretEnv
	}
	return strings.TrimSpace(os.Getenv(name))
}

// WebhookSecret returns the GitLab webhook secret from the env var
// WebhookSecretEnv names (default DefaultGitLabWebhookSecretEnv), or "" when
// it is unset. The receiver fails closed on "" (hivecommons/hive#22087).
func (g GitLabConfig) WebhookSecret() string {
	name := strings.TrimSpace(g.WebhookSecretEnv)
	if name == "" {
		name = DefaultGitLabWebhookSecretEnv
	}
	return strings.TrimSpace(os.Getenv(name))
}

// GiteaConfig configures the Gitea/Forgejo forge (used when project.forge ==
// "gitea"). Like GitLabConfig it is entirely additive: a config that never
// mentions gitea is unaffected.
//
// Gitea has no single public SaaS host, so URL has no default and must be set
// when the Gitea forge is selected. Following Hive's no-hardcoded-secrets rule,
// the token itself is NOT stored here: TokenEnv names the environment variable
// to read the Gitea access token from at runtime (default GITEA_TOKEN).
type GiteaConfig struct {
	// URL is the Gitea/Forgejo instance root, e.g. "https://codeberg.org" or a
	// self-managed "https://gitea.example.com". The "/api/v1" path is appended by
	// the client. There is no default; it must be supplied for the Gitea forge.
	URL string `yaml:"gitea_url,omitempty"`
	// ForgeTokens names where the Gitea access token is read from: the env
	// var token_env (default DefaultGiteaTokenEnv) or the file
	// token_file, which must sit under an allowed secret dir. The token value
	// is never persisted in config.
	cruxconfig.ForgeTokens `yaml:",inline"`
	// OAuthClientID is the client id of the Gitea OAuth application used for
	// dashboard sign-in (hivecommons/hive#22087). Not a secret. Empty (the
	// default) turns the Gitea login provider off.
	OAuthClientID string `yaml:"oauth_client_id,omitempty"`
	// OAuthClientSecretEnv names the env var holding the Gitea OAuth
	// application's client secret (default DefaultGiteaOAuthSecretEnv). The
	// value is never persisted in config.
	OAuthClientSecretEnv string `yaml:"oauth_client_secret_env,omitempty"`
	// WebhookSecretEnv names the env var holding the secret Gitea uses to
	// HMAC-sign webhook deliveries (X-Gitea-Signature, default
	// DefaultGiteaWebhookSecretEnv). The value is never persisted in config.
	WebhookSecretEnv string `yaml:"webhook_secret_env,omitempty"`
}

const (
	// DefaultGiteaTokenEnv is the default env var name for the Gitea token.
	DefaultGiteaTokenEnv = "GITEA_TOKEN"
	// DefaultGiteaOAuthSecretEnv is the default env var name for the Gitea
	// OAuth application's client secret.
	DefaultGiteaOAuthSecretEnv = "GITEA_OAUTH_CLIENT_SECRET" // #nosec G101 -- the env var name, not a credential.
	// DefaultGiteaWebhookSecretEnv is the default env var name for the Gitea
	// webhook secret.
	DefaultGiteaWebhookSecretEnv = "GITEA_WEBHOOK_SECRET" // #nosec G101 -- the env var name, not a credential.
)

// InstanceURL returns the configured Gitea instance root. Unlike GitLab there is
// no public default, so this returns whatever was configured (possibly empty);
// selecting the Gitea forge with an empty URL is a configuration error surfaced
// at client construction.
func (g GiteaConfig) InstanceURL() string {
	return g.URL
}

// Credentials returns the Gitea block's token sources.
func (g GiteaConfig) Credentials() cruxconfig.ForgeCredentials {
	return cruxconfig.ForgeCredentials{DefaultEnv: DefaultGiteaTokenEnv, Tokens: g.ForgeTokens}
}

// OAuthClientSecret returns the Gitea OAuth application's client secret from
// the env var OAuthClientSecretEnv names (default DefaultGiteaOAuthSecretEnv),
// or "" when it is unset. The value never enters config or logs.
func (g GiteaConfig) OAuthClientSecret() string {
	name := strings.TrimSpace(g.OAuthClientSecretEnv)
	if name == "" {
		name = DefaultGiteaOAuthSecretEnv
	}
	return strings.TrimSpace(os.Getenv(name))
}

// WebhookSecret returns the Gitea webhook secret from the env var
// WebhookSecretEnv names (default DefaultGiteaWebhookSecretEnv), or "" when
// it is unset. The receiver fails closed on "" (hivecommons/hive#22087).
func (g GiteaConfig) WebhookSecret() string {
	name := strings.TrimSpace(g.WebhookSecretEnv)
	if name == "" {
		name = DefaultGiteaWebhookSecretEnv
	}
	return strings.TrimSpace(os.Getenv(name))
}

// ForgejoConfig configures the Forgejo forge (used when project.forge ==
// "forgejo"). It mirrors GiteaConfig: URL has no default, and the token itself
// is never stored here, only the name of the environment variable that holds it
// (default FORGEJO_TOKEN).
type ForgejoConfig struct {
	// URL is the Forgejo instance root, e.g. "https://codeberg.org". The
	// "/api/v1" path is appended by the client. There is no default.
	URL string `yaml:"forgejo_url,omitempty"`
	// ForgeTokens names where the Forgejo access token is read from: the env
	// var token_env (default DefaultForgejoTokenEnv) or the file
	// token_file, which must sit under an allowed secret dir. The token value
	// is never persisted in config.
	cruxconfig.ForgeTokens `yaml:",inline"`
	// Integration, when set, makes git clone and push on Forgejo repos use a
	// short-lived JWT per token tier, signed by an operator-held key, instead
	// of the access token. See ForgejoIntegrationConfig.
	Integration *ForgejoIntegrationConfig `yaml:"integration,omitempty" json:"Integration,omitempty"`
	// Login is the hive's own Forgejo username. Optional and not a secret: set
	// it when the access token is limited to specific repositories, because
	// such a token cannot read the token's own user through GET /user
	// (#19994). The sweeps then use this login to recognize the hive's own
	// pull requests and issues without that lookup.
	Login string `yaml:"login,omitempty" json:"Login,omitempty"`
}

const (
	// DefaultForgejoTokenEnv is the default env var name for the Forgejo token.
	DefaultForgejoTokenEnv = "FORGEJO_TOKEN" // #nosec G101 -- the env var name, not a credential.
)

// InstanceURL returns the configured Forgejo instance root (possibly empty).
func (g ForgejoConfig) InstanceURL() string {
	return g.URL
}

// Credentials returns the Forgejo block's token sources.
func (g ForgejoConfig) Credentials() cruxconfig.ForgeCredentials {
	return cruxconfig.ForgeCredentials{DefaultEnv: DefaultForgejoTokenEnv, Tokens: g.ForgeTokens}
}

// ─────────────────────────────────────────────────────────────────────────
// FORGE IDENTITY CONSTANTS
//
// A "forge" is the GitHub instance a hive's App and repos live on. Every
// identity value below is derived from the forge — never written independently
// — so the mixed states that broke seven hives on 2026-07-31 (a GHE app_id
// beside an empty, therefore-public api_url) cannot be constructed.
//
// These are the SPOKE-side well-known defaults. The hub carries the
// authoritative per-cluster registration in clusters.json, which may name a
// different App on either forge; these values are what a spoke falls back to
// when the hub has pushed nothing.
// ─────────────────────────────────────────────────────────────────────────
const (
	// ForgePublic is the canonical host label for public github.com. It is a
	// HOSTNAME, not a URL and not a sentinel word — unlike the hub's legacy
	// "public" request sentinel, it is directly comparable to HostLabel().
	ForgePublic = "github.com"

	// ForgeGHEIBM is the IBM GitHub Enterprise host. It is the only GHE forge
	// the fleet currently runs on; naming it as a constant keeps the derivation
	// table literal-free and makes a second GHE forge a one-line addition.
	ForgeGHEIBM = "github.ibm.com"
)

// forgeIdentity is the complete, indivisible identity set for one forge. The
// four fields move together or not at all — that atomicity is the entire point
// of deriving them from a single `forge` value.
type forgeIdentity struct {
	AppID   int64
	AppSlug string
	APIURL  string
	BaseURL string
}

// Forge identity values.
//
// PublicGitHubAppID/PublicGitHubAppSlug and the Enterprise* set are declared
// once, in provenance.go, alongside the rules that validate them — a second
// declaration of the same literal is exactly the drift those rules exist to
// catch. The GHEIBM* names below are aliases so the derivation table reads in
// forge terms without duplicating any value.
const (
	// GHEIBMAppID is the github.ibm.com Hive App's numeric ID.
	GHEIBMAppID = EnterpriseGitHubAppID
	// GHEIBMAppSlug is the github.ibm.com Hive App's URL slug. A GHE instance
	// hosts its own App registration and it is NOT named "kubestellar-hive";
	// falling back to the public slug builds an install link that 404s.
	GHEIBMAppSlug = EnterpriseGitHubAppSlug
	// GHEIBMBaseURL is the github.ibm.com web base URL.
	GHEIBMBaseURL = EnterpriseGitHubBaseURL
	// GHEIBMAPIURL is the github.ibm.com REST API root. GHE serves its API
	// under /api/v3 rather than on a separate api.* hostname.
	GHEIBMAPIURL = EnterpriseGitHubAPIURL
)

// forgeIdentities is the derivation table: forge host -> its complete identity
// set. This is the single source of truth that replaces four independently
// writable fields. Adding a forge means adding a row here; there is no way to
// express a half-identity.
var forgeIdentities = map[string]forgeIdentity{
	ForgePublic: {
		AppID:   PublicGitHubAppID,
		AppSlug: PublicGitHubAppSlug,
		// Empty, not DefaultGitHubAPIURL/DefaultGitHubBaseURL: the public forge's
		// canonical on-disk representation has ALWAYS been the empty string, and
		// ResolvedAPIURL/ResolvedBaseURL already map empty -> the public default.
		// Storing the URLs literally here would make the migration a visible
		// rewrite of every healthy public spoke's config rather than a no-op.
		APIURL:  "",
		BaseURL: "",
	},
	ForgeGHEIBM: {
		AppID:   GHEIBMAppID,
		AppSlug: GHEIBMAppSlug,
		APIURL:  GHEIBMAPIURL,
		BaseURL: GHEIBMBaseURL,
	},
}

// KnownForge reports whether host names a forge with a known identity set.
// An unknown forge is not an error — a hive may legitimately run against a
// third GHE instance the table does not name — but its identity cannot be
// DERIVED, so explicit fields remain load-bearing there.
func KnownForge(host string) bool {
	_, ok := forgeIdentities[normalizeForgeHost(host)]
	return ok
}

// normalizeForgeHost reduces any spelling of a forge — bare host, web URL, API
// URL, mixed case, trailing slash — to its canonical bare-host label.
func normalizeForgeHost(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	s = strings.TrimSuffix(strings.Trim(s, "/"), "/api/v3")
	host := strings.SplitN(s, "/", 2)[0]
	if host == "" || host == "api.github.com" {
		return ForgePublic
	}
	return host
}

// Forge returns the forge this hive's App and repos live on, as a bare host
// label ("github.com", "github.ibm.com").
//
// PRECEDENCE — and this is the whole design in three lines:
//
//  1. An explicit `forge:` wins. It is the single authoritative field.
//  2. Otherwise infer from the legacy URL fields via HostLabel()/IsGHE().
//  3. Empty everything means public github.com, as it always has.
//
// Step 2 is the DUAL-READ WINDOW. Until every spoke carries `forge:`, a spoke
// that has not been backfilled must resolve exactly as it does today — so this
// never returns anything a pre-migration hive would not already have resolved.
func (g GitHubConfig) Forge() string {
	if f := strings.TrimSpace(g.Forge_); f != "" {
		return normalizeForgeHost(f)
	}
	return normalizeForgeHost(g.HostLabel())
}

// ResolvedAppID returns the GitHub App ID for this hive, completing the
// resolver set alongside ResolvedAPIURL/ResolvedBaseURL/ResolvedAppSlug.
//
// An explicitly configured app_id wins — including the placeholder sentinel,
// which callers detect with IsPlaceholderApp() and must keep seeing. Only when
// app_id is unset is it derived from the forge, which is what lets a hive be
// described by `forge:` alone.
func (g GitHubConfig) ResolvedAppID() int64 {
	if g.AppID != 0 {
		return g.AppID
	}
	if id, ok := forgeIdentities[g.Forge()]; ok {
		return id.AppID
	}
	return 0
}

// ForgeIdentityMismatches reports every identity field that CONTRADICTS this
// hive's forge. Empty means the identity set is coherent.
//
// This is the check that would have caught the 2026-07-31 incident at the
// write boundary. It differs from IdentitySetIssues in the way that matters:
// IdentitySetIssues compares the four fields against EACH OTHER, so it is blind
// whenever the pushed value is the only GHE-looking field present (a GHE app_id
// beside a public slug and empty URLs produces no disagreement at all — verified).
// This compares each field against the DECLARED forge, which is an external
// anchor the pusher does not control.
//
// A field that is empty is not a mismatch: empty means "derive me".
func (g GitHubConfig) ForgeIdentityMismatches() []string {
	forge := g.Forge()
	want, known := forgeIdentities[forge]
	if !known {
		// A forge outside the table has no derivable identity to compare
		// against. Reporting mismatches here would flag every legitimate
		// third-forge hive; saying nothing keeps explicit fields authoritative
		// exactly where they still need to be.
		return nil
	}
	var out []string
	// app_id is compared only when a REAL App is configured. The placeholder
	// sentinel means "no App yet" and legitimately appears on both forges.
	if g.AppID != 0 && !g.IsPlaceholderApp() && g.AppID != want.AppID {
		out = append(out, fmt.Sprintf(
			"app_id %d does not belong to forge %s (expected %d) — an App ID from another forge returns 404 Integration not found on token creation",
			g.AppID, forge, want.AppID))
	}
	if s := g.NormalizedAppSlug(); s != "" && !strings.EqualFold(s, want.AppSlug) {
		out = append(out, fmt.Sprintf(
			"app_slug %q does not belong to forge %s (expected %q) — the App install link would 404",
			strings.TrimSpace(g.AppSlug), forge, want.AppSlug))
	}
	if u := strings.TrimSpace(g.APIURL); u != "" && normalizeForgeHost(u) != forge {
		out = append(out, fmt.Sprintf(
			"api_url %q names forge %s, not %s", u, normalizeForgeHost(u), forge))
	}
	if u := strings.TrimSpace(g.BaseURL); u != "" && normalizeForgeHost(u) != forge {
		out = append(out, fmt.Sprintf(
			"base_url %q names forge %s, not %s", u, normalizeForgeHost(u), forge))
	}
	return out
}

// IsPlaceholderApp reports whether app_id is the "no real App yet" sentinel.
func (g GitHubConfig) IsPlaceholderApp() bool {
	return g.AppID == PlaceholderAppID
}

// HasApp reports whether a REAL GitHub App is configured — a non-zero app_id
// that is not the placeholder sentinel. This is the only correct presence test
// for App auth; `AppID != 0` treats a placeholder as real.
//
// It deliberately says nothing about installation_id or the key file: those are
// separate readiness conditions (see HasUsableApp) that a hive can acquire
// later, over the heartbeat or the config API.
func (g GitHubConfig) HasApp() bool {
	return g.AppID != 0 && !g.IsPlaceholderApp()
}

// HasUsableApp reports whether App auth can actually be attempted: a real
// app_id AND an installation to mint tokens against. The key file is resolved
// separately (config value, then $GH_APP_KEY_FILE, then the on-disk fallbacks),
// so it is not part of this test.
func (g GitHubConfig) HasUsableApp() bool {
	return g.HasApp() && g.InstallationID != 0
}

// ConfiguredButUninstalled reports the half-configured state that must NEVER
// read as healthy: a real App is named but there is no installation to mint
// tokens against. Every token this hive will ever hold is App-minted, so this
// state means auth is a countdown — any client still working is riding a
// cached token that cannot be renewed. Callers use this to raise the install
// banner and fail github_auth from CONFIG truth, not from whether a residual
// token still breathes.
func (g GitHubConfig) ConfiguredButUninstalled() bool {
	return g.HasApp() && g.InstallationID == 0
}

// ResolvedAPIURL returns the configured API URL or the default for github.com.
func (g GitHubConfig) ResolvedAPIURL() string {
	if g.APIURL != "" {
		return g.APIURL
	}
	return DefaultGitHubAPIURL
}

// ResolvedBaseURL returns the base URL of the GitHub the hive's App/repos live
// on, as a full "https://host" URL. It prefers an explicit base_url, but falls
// back to the host of api_url when base_url is blank — pooled/placeholder GHE
// hives legitimately carry base_url: "" with api_url: https://github.ibm.com/api/v3,
// and resolving those to github.com breaks App-host-derived URLs (notably the
// App install link, which would point at github.com/apps/... instead of the GHE
// github.ibm.com/github-apps/... path). This mirrors HostLabel()'s base-or-api
// derivation. Login/device-flow paths deliberately do NOT use this — see
// OAuthBaseURL, which is always public github.com.
func (g GitHubConfig) ResolvedBaseURL() string {
	if g.BaseURL != "" {
		return g.BaseURL
	}
	// base_url blank: derive from api_url's host if it points at a GHE instance.
	if host := g.HostLabel(); host != DefaultGitHubBaseURL[len("https://"):] {
		return "https://" + host
	}
	return DefaultGitHubBaseURL
}

// IsGHE returns true if the hive's App/repos live on a GitHub Enterprise instance
// rather than public github.com. It looks at BOTH base_url and api_url (via
// HostLabel), so a hive carrying only a GHE api_url (base_url: "") is still
// correctly recognized as GHE — matching ResolvedBaseURL and HostLabel.
func (g GitHubConfig) IsGHE() bool {
	return g.HostLabel() != DefaultGitHubBaseURL[len("https://"):]
}

// HostLabel returns the bare GitHub hostname this hive's App/repos live on:
// "github.com" for public GitHub, or the GHE hostname (e.g. "github.ibm.com").
//
// It is the DEFINITIVE host for display and reporting, and deliberately looks at
// BOTH base_url and api_url. Many hives (notably pooled placeholders) carry an
// empty base_url but a GHE api_url (api_url: https://github.ibm.com/api/v3,
// base_url: "") — reporting the host from base_url alone renders those as
// github.com and under-counts GHE hives in the spokes table. Preferring base_url
// when set, then falling back to the api_url's host, makes the reported host
// match the GitHub the hive actually talks to.
func (g GitHubConfig) HostLabel() string {
	pick := g.BaseURL
	if pick == "" {
		pick = g.APIURL
	}
	pick = strings.TrimSpace(pick)
	pick = strings.TrimPrefix(pick, "https://")
	pick = strings.TrimPrefix(pick, "http://")
	pick = strings.TrimSuffix(strings.Trim(pick, "/"), "/api/v3")
	host := strings.SplitN(pick, "/", 2)[0]
	if host == "" || strings.EqualFold(host, "api.github.com") {
		return DefaultGitHubBaseURL[len("https://"):] // "github.com"
	}
	return host
}

// OAuthBaseURL and OAuthAPIURL are the hosts used for DEVICE-FLOW LOGIN and
// user-identity token validation. They are ALWAYS public github.com, decoupled
// from the App/repo host (ResolvedBaseURL/ResolvedAPIURL, which may be GHE).
//
// Why the split: the Hive login OAuth app (oauth_client_id, default the public
// "Ov23ligE2p0gjXg6xAUf") is a github.com app, and every user signs in with a
// github.com identity — even on a hive whose REPOS and GitHub App live on GHE.
// Pointing the device-flow endpoints at a GHE host (as ResolvedBaseURL does for
// a GHE hive) makes GitHub return "Not Found" and the dashboard shows "could not
// verify GitHub identity". Login must therefore use these fixed public hosts;
// only the App-token / repo-API paths follow the per-hive (possibly GHE) host.
// The oauth_*_url_override fields exist ONLY as a test seam. They are
// deliberately absent from every production config: a hive that sets them would
// send its users' device-flow login to a non-github.com host, which is exactly
// the misconfiguration the split above prevents. Tests point them at an
// httptest server so the login path can be exercised without touching the real
// github.com endpoints — see TestMain in pkg/dashboard, which additionally
// hard-fails any test that leaves them unset and would otherwise dial out.
func (g GitHubConfig) OAuthBaseURL() string {
	if g.OAuthBaseURLOverride != "" {
		return g.OAuthBaseURLOverride
	}
	return DefaultGitHubBaseURL
}

func (g GitHubConfig) OAuthAPIURL() string {
	if g.OAuthAPIURLOverride != "" {
		return g.OAuthAPIURLOverride
	}
	return DefaultGitHubAPIURL
}

// OAuthClientIDResolved returns the client ID for device-flow login: the
// configured oauth_client_id, or the public github.com default. Because login
// is always github.com, the default is correct for every hive — a GHE hive must
// not fall back to a GHE client ID here, or device flow against github.com fails
// with an unknown-client error. A hive that has explicitly set oauth_client_id
// to a github.com app keeps that; the default only fills a blank.
func (g GitHubConfig) OAuthClientIDResolved() string {
	if g.OAuthClientID != "" {
		return g.OAuthClientID
	}
	return DefaultOAuthClientID
}

// ResolvedAppSlug returns the app slug for this hive: the configured value,
// else the slug DERIVED from the forge, else the public default.
//
// The forge step is what stops a GHE hive that names only `forge:` from falling
// back to "kubestellar-hive" — a slug that names no App on GHE and builds an
// install link that 404s. That 404 is the failure this whole design exists to
// make unrepresentable, so the derivation belongs here rather than at call sites.
func (g GitHubConfig) ResolvedAppSlug() string {
	if g.AppSlug != "" {
		return g.NormalizedAppSlug()
	}
	if id, ok := forgeIdentities[g.Forge()]; ok && id.AppSlug != "" {
		return id.AppSlug
	}
	return DefaultGitHubAppSlug
}

// NormalizedAppSlug returns AppSlug after applying slug migrations for THIS
// hive's forge.
//
// THE FORGE IS THE SOURCE OF TRUTH, NEVER app_id. An app_id is an opaque number
// that carries no forge information on its own, so letting it select the
// normalization rule is how a public-forge hive carrying the enterprise App ID
// had its slug rewritten to the enterprise slug: the second rule overwrote the
// first because both matched. Reading the forge once, from Forge(), makes that
// mixed state impossible to "normalize" into a coherent-looking wrong answer —
// it stays visibly wrong (and is refused by ForgeIdentityMismatches).
//
// Public github.com applies the public migration. The known enterprise host
// applies the enterprise migration. Any other forge (a third GHE instance) keeps
// its explicit slug untouched, exactly as before.
func (g GitHubConfig) NormalizedAppSlug() string {
	slug := strings.TrimSpace(g.AppSlug)
	if slug == "" {
		return ""
	}
	forge := normalizeForgeHost(g.Forge())
	switch {
	case forge == ForgePublic:
		return NormalizePublicGitHubAppSlug(slug)
	case forge == normalizeForgeHost(EnterpriseGitHubBaseURL):
		return NormalizeEnterpriseGitHubAppSlug(slug)
	}
	return slug
}

// NormalizePublicGitHubAppSlug maps the legacy public github.com Hive App slug
// to the current slug while preserving any non-legacy slug.
func NormalizePublicGitHubAppSlug(slug string) string {
	slug = strings.TrimSpace(slug)
	if strings.EqualFold(slug, LegacyGitHubAppSlug) {
		return DefaultGitHubAppSlug
	}
	return slug
}

// NormalizeEnterpriseGitHubAppSlug maps the legacy github.ibm.com Hive App slug
// to the current slug while preserving any non-legacy slug.
func NormalizeEnterpriseGitHubAppSlug(slug string) string {
	slug = strings.TrimSpace(slug)
	if strings.EqualFold(slug, LegacyEnterpriseGitHubAppSlug) {
		return EnterpriseGitHubAppSlug
	}
	return slug
}

// forgeOfKnownAppSlug maps a KNOWN Hive/Visual Hive App slug to the forge that
// registered it, or "" for any other slug.
//
// It is the slug-side companion to ForgeOfAppID, and exists for the same
// reason: the install link is built from a slug, so a slug that positively
// belongs to another forge's App registry must be refused even when the app_id
// is absent or stale. Unknown slugs are never a mismatch — a per-instance App
// (katamari-hive, acme-ghe) is a legitimate deployment.
func forgeOfKnownAppSlug(slug string) string {
	switch {
	case strings.EqualFold(slug, PublicGitHubAppSlug),
		strings.EqualFold(slug, LegacyGitHubAppSlug),
		strings.EqualFold(slug, VizHivePublicAppSlug):
		return ForgePublic
	case strings.EqualFold(slug, EnterpriseGitHubAppSlug),
		strings.EqualFold(slug, LegacyEnterpriseGitHubAppSlug),
		strings.EqualFold(slug, VizHiveEnterpriseAppSlug):
		return normalizeForgeHost(EnterpriseGitHubBaseURL)
	}
	return ""
}

// ForgeOfAppSlug is the exported form of forgeOfKnownAppSlug, for callers in
// pkg/hub that must refuse a slug belonging to another forge's App registry.
// Same contract: "" for an unrecognised slug, and unknown is never a mismatch.
func ForgeOfAppSlug(slug string) string { return forgeOfKnownAppSlug(slug) }

// AppInstallMismatch reports why this hive's App identity cannot be used to
// build a GitHub App install link, or "" when it can.
//
// The install link names an App registry: github.com/apps/<slug> on public
// GitHub, <host>/github-apps/<slug> on Enterprise. Those registries are
// separate, so a link built from an App registered on the OTHER host sends the
// user to a page that cannot list their repos — the exact live failure where a
// github.com org was shown a github.ibm.com install URL. When the resolved
// app_id or slug positively belongs to a different forge than the link's base,
// there is no correct URL to emit; callers must render "not available" rather
// than a plausible wrong link.
//
// Unknown App IDs and slugs are not mismatches (third forge, self-hosted).
func (g GitHubConfig) AppInstallMismatch() string {
	forge := normalizeForgeHost(g.Forge())
	// An explicit `forge:` and populated forge URLs must agree. If they do not,
	// no single forge is authoritative enough to build a link from. Empty URLs
	// are silence, not disagreement, and are resolved from the explicit forge
	// by AppInstallURL.
	if strings.TrimSpace(g.Forge_) != "" && (strings.TrimSpace(g.BaseURL) != "" || strings.TrimSpace(g.APIURL) != "") {
		if urlForge := normalizeForgeHost(g.HostLabel()); urlForge != forge {
			return "forge " + forge + " does not match api_url/base_url forge " + urlForge +
				" — the App install link would point at the wrong registry"
		}
	}
	if appForge := ForgeOfAppID(g.ResolvedAppID()); appForge != "" && normalizeForgeHost(appForge) != forge {
		return "app_id " + strconv.FormatInt(g.ResolvedAppID(), 10) + " does not belong to forge " + forge +
			" (it is the App on " + appForge + ") — the App install link would 404"
	}
	if slug := g.ResolvedAppSlug(); slug != "" {
		if slugForge := forgeOfKnownAppSlug(slug); slugForge != "" && normalizeForgeHost(slugForge) != forge {
			return "app_slug " + strconv.Quote(slug) + " does not belong to forge " + forge +
				" (it is the App on " + slugForge + ") — the App install link would 404"
		}
	}
	return ""
}

// BotLogin returns the GitHub App bot login ("<app-slug>[bot]") when a GitHub
// App is configured (AppID set), or "" otherwise. This is the account that
// actually authors PRs and commits when the hive authenticates as an
// installation rather than a personal token.
func (g GitHubConfig) BotLogin() string {
	// Only a REAL, installed App has a bot that can author anything. A bare
	// `AppID != 0` also passes for the placeholder sentinel (PlaceholderAppID)
	// and for a real app_id that was never installed (installation_id: 0) —
	// neither can mint a token or author a PR, so neither has a bot login. Using
	// HasUsableApp() keeps EffectiveAIAuthor() empty for those, so the UI shows
	// "-" (no author) rather than a phantom "<slug>[bot]" for an App-less hive.
	if !g.HasUsableApp() {
		return ""
	}
	return g.ResolvedAppSlug() + "[bot]"
}

// ReviewerIdentity returns the opt-in reviewer App identity
// (github.identities.reviewer). It reports true only when the reviewer has
// both app_id and installation_id set AND the author App is usable
// (HasUsableApp): the reviewer identity never stands in for a missing author
// App. Absent identities return the zero value and false.
func (g GitHubConfig) ReviewerIdentity() (GitHubAppIdentity, bool) {
	if g.Identities == nil || g.Identities.Reviewer == nil {
		return GitHubAppIdentity{}, false
	}
	r := *g.Identities.Reviewer
	if r.AppID <= 0 || r.InstallationID <= 0 || !g.HasUsableApp() {
		return GitHubAppIdentity{}, false
	}
	r.KeyFile = strings.TrimSpace(r.KeyFile)
	r.AppSlug = strings.TrimSpace(r.AppSlug)
	r.AllowApprove = nil
	return r, true
}

// ReviewerBotLogin returns the reviewer App's bot login ("<slug>[bot]"), or
// "" when no usable reviewer identity is configured or its app_slug is unset.
func (g GitHubConfig) ReviewerBotLogin() string {
	r, ok := g.ReviewerIdentity()
	if !ok || r.AppSlug == "" {
		return ""
	}
	return r.AppSlug + "[bot]"
}

// EffectiveAIAuthor returns the GitHub identity agents should author PRs and
// commits as. An explicitly configured project.ai_author always wins. When
// ai_author is empty, the result depends on the opt-in github.app_authored_prs
// flag: if set, agents author as the GitHub App bot ("<slug>[bot]") — deriving
// the bot login here rather than persisting it into ai_author keeps App-bot mode
// durable across restarts (clearing ai_author is enough; nothing writes the bot
// name back into config). If the flag is NOT set, this returns "" exactly as
// before, so a hive that has not opted in behaves identically on upgrade.
func (c *Config) EffectiveAIAuthor() string {
	if c.Project.AIAuthor != "" {
		return c.Project.AIAuthor
	}
	if c.GitHubAppAuthoredPRsEnabled() {
		return c.GitHub.BotLogin()
	}
	return ""
}

// AppAuthoredPRsEnabled reports whether App-bot authorship is on for this hive.
// The default is ON (nil == true): App-bot authorship is the fleet norm, so a
// hive that never set app_authored_prs gets it. Only an explicit
// `app_authored_prs: false` disables it. Note this is only the INTENT — the
// token is still injected solely for CanPush() tiers with a real App installed,
// so an App-less or advisory hive never actually writes regardless of this flag.
func (g GitHubConfig) AppAuthoredPRsEnabled() bool {
	if g.AppAuthoredPRs == nil {
		return true
	}
	return *g.AppAuthoredPRs
}

// AppInstallURL returns the full URL to install the GitHub App.
// For GHE: {base_url}/github-apps/{slug}/installations/new
// For github.com: https://github.com/apps/{slug}/installations/new
//
// It returns "" for a GitHub Enterprise host whose App slug is neither
// configured nor derivable from the forge-identity table.
//
// # WHY EMPTY RATHER THAN A BEST-EFFORT URL
//
// DefaultGitHubAppSlug names the App registered on PUBLIC
// github.com. GitHub Enterprise hosts a SEPARATE App registry, and an enterprise
// registration is rarely given the same slug — so falling back to the default on
// a GHE host emits a link to an App that provably does not exist there, and the
// user lands on a GitHub 404. That is strictly worse than no link: a dead link
// reads as "this product is broken", and it sent a real user to
// github.ibm.com/github-apps/kubestellar-hive/installations/new.
//
// A KNOWN forge is different: forgeIdentities records the slug of the App
// actually registered on that host, so deriving from the table can never build
// the public-slug 404 above. This matters after a "Reset Forge App": the raw
// app_slug/base_url go blank while the resolved identity (what the Forge App
// tab displays) still names github.ibm.com — and returning "" here suppressed
// the install banner on exactly the hive that needed it (vllmd-13).
//
// For a GHE host OUTSIDE the table the empty string remains the honest answer
// — "this host's App slug was never recorded" — and callers render it as a
// legible message naming the missing config instead of a button that 404s.
// Public github.com keeps the default, where it is correct by construction.
func (g GitHubConfig) AppInstallURL() string {
	// A cross-forge identity has NO correct install URL. Return "" rather than
	// a link into the wrong registry; callers render the mismatch message from
	// AppInstallMismatch(). This is the live bug this guard exists for: a
	// github.com hive handed the github.ibm.com App produced
	// github.ibm.com/github-apps/.../installations/new, whose picker cannot see
	// any github.com repo.
	if msg := g.AppInstallMismatch(); msg != "" {
		return ""
	}
	forge := normalizeForgeHost(g.Forge())
	base := strings.TrimRight(g.ResolvedBaseURL(), "/")
	if forge != ForgePublic {
		// The forge came from an explicit `forge:` with no URL fields: derive
		// the base from it rather than letting ResolvedBaseURL fall back to
		// github.com.
		if strings.TrimSpace(g.BaseURL) == "" && strings.TrimSpace(g.APIURL) == "" {
			base = "https://" + forge
		}
		// An explicit slug wins; otherwise only the forge-identity table may
		// supply one — never DefaultGitHubAppSlug, which names no App here.
		slug := strings.TrimSpace(g.AppSlug)
		slug = NormalizeEnterpriseGitHubAppSlug(slug)
		if slug == "" {
			if id, ok := forgeIdentities[forge]; ok {
				slug = id.AppSlug
			}
		}
		if slug == "" {
			return ""
		}
		return base + "/github-apps/" + slug + "/installations/new"
	}
	return base + "/apps/" + g.ResolvedAppSlug() + "/installations/new"
}

// ReporterTrustHoldEnabled reports whether the #9665 reporter-trust hold is
// active hive-wide. Env wins, then an explicit config value, then the gate's
// own enabled flag: switching reporter_trust on covers both admission and
// merge unless the operator says otherwise. It never depends on ACMM level —
// holding a stranger's request for a human is the point at L6.
func (g GitHubConfig) ReporterTrustHoldEnabled(gateEnabled bool) bool {
	if g.reporterTrustHoldEnvOverride != nil {
		return *g.reporterTrustHoldEnvOverride
	}
	if g.ReporterTrustHold == nil {
		return gateEnabled
	}
	return *g.ReporterTrustHold
}

// ReporterTrustHoldEnvOverrideSet reports whether HIVE_REPORTER_TRUST_HOLD is
// currently forcing the effective value.
func (g GitHubConfig) ReporterTrustHoldEnvOverrideSet() bool {
	return g.reporterTrustHoldEnvOverride != nil
}
