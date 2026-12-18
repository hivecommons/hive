package github

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/agentmode"
	"github.com/hivecommons/hive/pkg/config"
)

const (
	jwtExpiry          = 10 * time.Minute
	tokenRefreshBuffer = 20 * time.Minute
	TokenCachePath     = "/var/run/hive-metrics/gh-app-token.cache"
	DocsTokenCachePath = "/var/run/hive-metrics/gh-app-token-docs.cache"
	// ReviewerTokenCachePath caches the opt-in reviewer App's installation
	// token (github.identities.reviewer, #20153). It sits beside the author
	// cache under the same tokenCachePerms so the reviewer token never
	// overwrites the author one and is never readable by agents.
	ReviewerTokenCachePath = "/var/run/hive-metrics/gh-app-token-reviewer.cache" // #nosec G101 -- a file path, not a credential
	// tokenCachePerms guards the SHARED, FULL-privilege installation-token cache
	// (TokenCachePath / DocsTokenCachePath / ReviewerTokenCachePath). It MUST stay owner-only (0600): the
	// hive process runs as the "dev" user, and every agent UID is a member of the
	// shared "node" group, so anything group-readable here would hand every agent
	// the full-privilege installation token and defeat the per-agent scoped-token
	// scheme entirely (audit H3, CWE-522/732). Per-agent scoped caches are a
	// SEPARATE path and use agentTokenCachePerms — do not conflate the two.
	tokenCachePerms = 0o600

	// tokenMintTimeout hard-bounds every live App-JWT → installation-token
	// exchange (CreateInstallationToken / GetInstallation). These calls are made
	// with a bare gh.NewClient (no per-client Timeout) and are sometimes reached
	// with an undeadlined process context (startup advisory-issue ensure, docs
	// token refresh, appTransport.RoundTrip). On a firewalled / GHE-hosted spoke
	// whose App is not yet installed (github.ibm.com unreachable, or the org has
	// no installation) the underlying TCP/TLS connect can hang for minutes.
	//
	// That hang is the #2439 root cause: it froze the FIRST heartbeat attempt
	// and blocked readiness (advisory-issue ensure runs before MarkReady), so
	// livez/health deadline-exceeded, the pod crash-looped, and the hub stayed
	// stuck "Upgrading" (it never received a fresh heartbeat with the new
	// version). Bounding the mint turns "hang forever" into a fast, soft error
	// the caller already treats as "App not usable → show install banner".
	tokenMintTimeout = 8 * time.Second

	// tokenRefreshRetryInterval is how long Token() waits after a FAILED
	// proactive refresh before it tries to mint again, serving the still-valid
	// cached token meanwhile. Without it every Token() call inside the
	// refresh window re-attempted the mint under a.mu's write lock, so a
	// GitHub API that times out stalled every GitHub caller in the process for
	// up to tokenMintTimeout each and logged one WARN per call
	// (hivecommons/hive#19706: 37 in 10m). The refresh window is
	// tokenRefreshBuffer long, so this still leaves many attempts before the
	// cached token truly expires.
	tokenRefreshRetryInterval = time.Minute

	// Per-agent scoped token caches. entrypoint.sh pre-creates each file as
	// dev:hive-<agent> mode 0640 so the hive process (dev) can rewrite it in
	// place and ONLY the owning agent's private group can read it — no chown
	// at runtime, which an unprivileged process cannot perform.
	defaultAgentTokenCacheDir = crux.DefaultAgentTokenCacheDir
	// Applied only when the file was NOT pre-created (degraded path): keep it
	// owner-only rather than leaking a token to the shared "node" group.
	agentTokenCachePerms = 0o600
	// Directory must be traversable by every agent UID so each can open its
	// own 0640 file; the files themselves carry the per-agent restriction.
	agentTokenCacheDirPerms = 0o755

	// botLoginFileName is the trusted bot-identity file gh-wrapper.sh's author
	// gate reads (#4044). App installation tokens have no /user identity —
	// `gh api user` 403s for every staff agent — so the wrapper cannot resolve
	// "who am I" from the token itself. This process DOES know: it mints every
	// tier token as "<app-slug>[bot]". Publishing that login into the
	// agent-token cache dir (dev-owned, mode 0755 — no agent UID can write it)
	// gives the wrapper an identity oracle the agent cannot spoof, preserving
	// the #3982 fail-closed/anti-spoof posture while making author-gated
	// self-listing work again.
	botLoginFileName = "gh-bot-login"
	// botLoginFilePerms: world-readable on purpose — the bot login is public
	// metadata (it appears on every PR the App authors), and every agent UID
	// must be able to read it. The security property is UNWRITABILITY (dir
	// owned by dev), not secrecy.
	botLoginFilePerms = 0o644
)

// agentTokenCacheDir is the directory holding per-agent token caches. It is a
// variable rather than a constant solely so tests can redirect it to a temp
// dir; production code never reassigns it.
var agentTokenCacheDir = defaultAgentTokenCacheDir

type AppAuth struct {
	appID          int64
	installationID int64
	key            *rsa.PrivateKey
	logger         *slog.Logger
	cachePath      string
	apiURL         string // custom GitHub API URL for GHE; empty means default (github.com)

	// mu guards installationID as well as the token cache: AdoptInstallationID
	// rewrites the installation in place, so every read of installationID must
	// hold mu or go through InstallationID().
	mu          sync.RWMutex
	cachedToken string
	tokenExpiry time.Time
	// refreshRetryAt is the earliest time Token() re-attempts a proactive
	// refresh after one failed while the cached token was still valid; zero
	// once a mint succeeds.
	refreshRetryAt time.Time
	// botLogin is the App bot identity ("<app-slug>[bot]") this installation's
	// tokens act as. Set via SetBotLogin at client wiring time; when non-empty,
	// WriteAgentToken publishes it to the trusted bot-identity file (#4044).
	botLogin string
	// appIdentity caches GET /app (owner, slug, declared permissions) so the
	// permission banner and the App settings link do not cost a JWT call on
	// every preflight. Guarded by mu; see app_identity.go.
	appIdentity   *AppIdentity
	appIdentityAt time.Time
	// installation caches the last GET /app/installations/{id} answer; see
	// app_installation_cache.go. Guarded by mu.
	installation   *InstallationInfo
	installationAt time.Time
}

func NewAppAuth(appID, installationID int64, keyFile string, logger *slog.Logger, apiURL string) (*AppAuth, error) {
	return NewAppAuthWithCache(appID, installationID, keyFile, TokenCachePath, logger, apiURL)
}

func NewAppAuthFromPEM(appID, installationID int64, keyData []byte, logger *slog.Logger, apiURL string) (*AppAuth, error) {
	block, _ := pem.Decode(keyData)
	if block == nil {
		return nil, fmt.Errorf("no PEM block found")
	}

	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		pkcs8Key, err2 := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err2 != nil {
			return nil, fmt.Errorf("parsing private key: PKCS1 error: %w, PKCS8 error: %w", err, err2)
		}
		var ok bool
		key, ok = pkcs8Key.(*rsa.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("PKCS8 key is not RSA")
		}
	}

	return &AppAuth{
		appID:          appID,
		installationID: installationID,
		key:            key,
		logger:         logger,
		apiURL:         apiURL,
	}, nil
}

func NewAppAuthWithCache(appID, installationID int64, keyFile, cachePath string, logger *slog.Logger, apiURL string) (*AppAuth, error) {
	keyData, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, fmt.Errorf("reading app key %s: %w", keyFile, err)
	}

	auth, err := NewAppAuthFromPEM(appID, installationID, keyData, logger, apiURL)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", keyFile, err)
	}
	auth.cachePath = cachePath
	return auth, nil
}

// mintContext derives a child context bounded by tokenMintTimeout from the
// caller's context. It guarantees a deadline even when the caller passed a
// background/process context with none, so a token mint is a bounded operation
// end to end. The returned cancel MUST be called by the caller.
func mintContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, tokenMintTimeout)
}

func (a *AppAuth) generateJWT() (string, error) {
	now := time.Now()
	claims := jwt.RegisteredClaims{
		IssuedAt:  jwt.NewNumericDate(now.Add(-60 * time.Second)),
		ExpiresAt: jwt.NewNumericDate(now.Add(jwtExpiry)),
		Issuer:    fmt.Sprintf("%d", a.appID),
	}

	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	return token.SignedString(a.key)
}

// servableCachedToken returns the cached token when Token() should serve it
// without minting: before the refresh window opens, or inside it while a
// failed proactive refresh is still backing off and the token has not expired.
// The caller holds a.mu.
func (a *AppAuth) servableCachedToken(now time.Time) (string, bool) {
	if a.cachedToken == "" {
		return "", false
	}
	if now.Before(a.tokenExpiry.Add(-tokenRefreshBuffer)) ||
		(now.Before(a.refreshRetryAt) && now.Before(a.tokenExpiry)) {
		return a.cachedToken, true
	}
	return "", false
}

func (a *AppAuth) Token(ctx context.Context) (string, error) {
	a.mu.RLock()
	if token, ok := a.servableCachedToken(time.Now()); ok {
		a.mu.RUnlock()
		return token, nil
	}
	a.mu.RUnlock()

	a.mu.Lock()
	defer a.mu.Unlock()

	if token, ok := a.servableCachedToken(time.Now()); ok {
		return token, nil
	}

	// We are inside the tokenRefreshBuffer window (or have no token yet): try to
	// PROACTIVELY mint a fresh token. A GitHub installation token is minted with
	// a live network call to CreateInstallationToken, and on GHE-adjacent /
	// firewalled clusters that call intermittently fails (transient 5xx, TLS
	// blip, network hiccup). Crucially, a proactive-refresh failure is NOT an
	// auth failure while the currently-cached token is still valid: the buffer
	// only exists to refresh EARLY, so a blip here must fall back to the good
	// cached token rather than surface an error. Erroring here is exactly what
	// made the dashboard's github_auth health check flap red↔green on a hive
	// whose App is genuinely working. We only hard-fail once no usable token
	// remains — i.e. the cache is empty or the cached token has truly expired.
	// After a failed refresh, refreshRetryAt holds further attempts off for
	// tokenRefreshRetryInterval so a sustained outage costs one bounded mint
	// and one WARN per interval, not one per caller.
	newToken, expiry, err := a.mintInstallationToken(ctx)
	if err != nil {
		if now := time.Now(); a.cachedToken != "" && now.Before(a.tokenExpiry) {
			a.refreshRetryAt = now.Add(tokenRefreshRetryInterval)
			// slogfeed.appTokenRefreshFallbackMessage matches this text; keep in sync.
			a.logger.Warn("github app token proactive refresh failed; serving still-valid cached token",
				"expires_at", a.tokenExpiry.Format(time.RFC3339),
				"installation_id", a.installationID,
				"retry_at", a.refreshRetryAt.Format(time.RFC3339),
				"error", err,
			)
			return a.cachedToken, nil
		}
		return "", err
	}

	a.cachedToken = newToken
	a.tokenExpiry = expiry
	a.refreshRetryAt = time.Time{}
	a.logger.Info("github app token refreshed",
		"expires_at", a.tokenExpiry.Format(time.RFC3339),
		"installation_id", a.installationID,
	)

	tmpCache := a.cachePath + ".tmp"
	if err := os.WriteFile(tmpCache, []byte(a.cachedToken), tokenCachePerms); err != nil {
		a.logger.Warn("failed to write token cache", "path", a.cachePath, "error", err)
	} else if err := os.Rename(tmpCache, a.cachePath); err != nil {
		a.logger.Warn("failed to rename token cache", "error", err)
	}

	return a.cachedToken, nil
}

// mintInstallationToken performs the live GitHub call that exchanges an
// App JWT for an installation token. It is the network step shared by the
// cache-refresh path in Token(); it does NOT touch the cache or take the
// mutex (callers already hold a.mu). It is the only failure-prone step in
// Token(), so isolating it lets Token() distinguish "mint blipped" (fall back
// to a still-valid cached token) from a genuine expiry.
func (a *AppAuth) mintInstallationToken(ctx context.Context) (token string, expiry time.Time, err error) {
	return a.mintInstallationTokenWithOptions(ctx, a.installationID, nil)
}

// MintInstallationToken returns a short-lived installation token constrained by
// opts. It intentionally bypasses the shared full-permission token cache used by
// Token(), so hub-hosted lite scans can request read-only or issues-only tokens
// without ever widening an agent-visible credential.
func (a *AppAuth) MintInstallationToken(ctx context.Context, opts *gh.InstallationTokenOptions) (token string, expiry time.Time, err error) {
	if a == nil {
		return "", time.Time{}, ErrNoGitHubClient
	}
	return a.mintInstallationTokenWithOptions(ctx, a.InstallationID(), opts)
}

// mintInstallationTokenWithOptions takes the installation ID from its caller
// rather than reading a.installationID itself: Token() reaches it with a.mu
// already held, so it cannot take the lock here.
func (a *AppAuth) mintInstallationTokenWithOptions(ctx context.Context, installationID int64, opts *gh.InstallationTokenOptions) (token string, expiry time.Time, err error) {
	jwtToken, err := a.generateJWT()
	if err != nil {
		return "", time.Time{}, fmt.Errorf("generating JWT: %w", err)
	}

	// Proxy-trusting client: on a fresh-PVC boot with forced egress this call is
	// MITM'd by the in-process proxy, whose CA must be trusted for the mint to
	// succeed. See proxytrust.go for the chicken-and-egg this breaks.
	mintCtx, cancel := mintContext(ctx)
	defer cancel()
	jwtClient := newJWTClient(jwtToken, a.apiURL)
	// hivecommons/hive#22836: never mint on an installation whose account
	// is off github.allowed_installation_accounts.
	if err := a.checkInstallationAllowed(mintCtx, jwtClient, installationID); err != nil {
		return "", time.Time{}, err
	}
	installToken, _, err := jwtClient.Apps.CreateInstallationToken(mintCtx, installationID, opts)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("creating installation token: %w", err)
	}
	return installToken.GetToken(), installToken.GetExpiresAt().Time, nil
}

// TokenTier aliases agentmode.TokenTier so callers that only hold a tier name
// (pkg/dashboard) can convert without importing crux/agentmode directly.
type TokenTier = agentmode.TokenTier

// ScopedToken creates a short-lived installation token with permissions
// scoped to a contributor's trust tier. Unlike Token(), this is NOT
// cached — each call creates a fresh token.
func (a *AppAuth) ScopedToken(ctx context.Context, tier agentmode.TokenTier) (string, error) {
	return a.ScopedTokenForRepos(ctx, tier, nil)
}

// RevokeToken revokes one installation token this App minted
// (hivecommons/hive#25022). A 401 means the token is already dead and counts
// as success.
func (a *AppAuth) RevokeToken(ctx context.Context, token string) error {
	if token == "" {
		return nil
	}
	resp, err := newTokenClient(token, a.apiURL).Apps.RevokeInstallationToken(ctx)
	if err != nil && resp != nil && resp.Response != nil && resp.StatusCode == http.StatusUnauthorized {
		return nil
	}
	return err
}

// ScopedTokenForRepos creates a short-lived installation token with permissions
// scoped to a contributor's trust tier AND, when repos is non-empty, restricted to
// those repositories within the installation (hivecommons/hive C4). Restricting the
// repository scope means a contributor relay's credential can only touch the single
// repo its assigned issue lives in, not every repo the installation covers — the
// difference between a least-privilege, per-task credential and an
// installation-wide one. repos are bare repository NAMES (not "owner/repo"); an
// empty/nil slice yields the tier-scoped, installation-wide token (unchanged
// behavior for callers that do not scope by repo). Like ScopedToken, the token is
// NOT cached — each call mints fresh.
func (a *AppAuth) ScopedTokenForRepos(ctx context.Context, tier agentmode.TokenTier, repos []string) (string, error) {
	// installation_id 0 means the App is not installed on the hive's org (or
	// auto-discovery never found it). GitHub answers
	// POST /app/installations/0/access_tokens with a 404, which the repo-scope
	// classifier reads as "that repository is unmintable" and the hub then
	// tells contributors to fix the repo list (hivecommons/hive#14002). Say
	// what is actually missing before any request leaves.
	installationID := a.InstallationID()
	if installationID <= 0 {
		return "", fmt.Errorf("%w: creating scoped token for tier %s: installation_id is 0", ErrAppNotInstalled, tier)
	}
	jwtToken, err := a.generateJWT()
	if err != nil {
		return "", fmt.Errorf("generating JWT: %w", err)
	}
	perms := permissionsForTier(tier)

	opts := &gh.InstallationTokenOptions{Permissions: perms}
	// C4: when the caller named repositories, restrict the token to them so it
	// cannot reach any other repo the installation covers. Repositories is keyed on
	// the bare repo name within the installation's org.
	if len(repos) > 0 {
		opts.Repositories = repos
	}
	jwtClient := newJWTClient(jwtToken, a.apiURL)
	// hivecommons/hive#22836: never mint on an installation whose account
	// is off github.allowed_installation_accounts.
	checkCtx, checkCancel := mintContext(ctx)
	err = a.checkInstallationAllowed(checkCtx, jwtClient, installationID)
	checkCancel()
	if err != nil {
		return "", err
	}
	mint := func() (*gh.InstallationToken, error) {
		mintCtx, cancel := mintContext(ctx)
		defer cancel()
		tok, _, err := jwtClient.Apps.CreateInstallationToken(mintCtx, installationID, opts)
		return tok, err
	}
	warnAlertsDropped := func(err error) {
		a.logger.Warn("scoped token mint with vulnerability_alerts:read failed; retrying without it — "+
			"the sec-check Dependabot alerts call will 403 until the App grants Dependabot alerts read-only and the installation re-accepts it; see docs/github-app-setup.md",
			"tier", tier, "error", err)
	}
	installToken, err := mint()
	if isPermissionNotGrantedMintError(err) && perms.VulnerabilityAlerts != nil {
		// GitHub does not say which requested permission the installation
		// has not accepted. Drop the alerts grant first (the newest one,
		// #17426) and retry.
		perms.VulnerabilityAlerts = nil
		if perms.Workflows == nil {
			warnAlertsDropped(err)
		}
		refusedErr := err
		installToken, err = mint()
		switch {
		case err == nil && perms.Workflows != nil:
			warnAlertsDropped(refusedErr)
		case isPermissionNotGrantedMintError(err) && perms.Workflows != nil:
			// Still refused without alerts, so Workflows is (at least) what
			// the installation lacks. Restore the alerts grant so the
			// Workflows retry below keeps Dependabot alerts read on an
			// installation that accepted it but not Workflows (#17496);
			// if that retry is refused too, both are dropped.
			perms.VulnerabilityAlerts = gh.Ptr("read")
		}
	}
	if err != nil && perms.Workflows != nil {
		// The installation has likely not accepted the Workflows permission
		// on the App yet — GitHub refuses to mint a token requesting a
		// permission the installation does not grant. Degrade honestly
		// rather than failing every trusted-tier mint: retry without
		// workflows and surface exactly what the operator must flip (#4677).
		a.logger.Warn("scoped token mint with workflows:write failed; retrying without it — "+
			"pushes touching .github/workflows will be rejected until the App grants Workflows read & write "+
			"(App settings → Permissions → Workflows → Read and write, then re-accept on the installation; see docs/github-app-setup.md)",
			"tier", tier, "error", err)
		perms.Workflows = nil
		installToken, err = mint()
		if isPermissionNotGrantedMintError(err) && perms.VulnerabilityAlerts != nil {
			// Neither optional grant is accepted: mint the bare trusted set.
			warnAlertsDropped(err)
			perms.VulnerabilityAlerts = nil
			installToken, err = mint()
		}
	}
	if err != nil {
		return "", fmt.Errorf("creating scoped token for tier %s: %w", tier, err)
	}

	a.logger.Info("scoped token minted", "tier", tier, "repos", len(repos), "expires_at", installToken.GetExpiresAt().Format(time.RFC3339))
	return installToken.GetToken(), nil
}

// TierPermissions returns the permissions requested when minting a token for
// tier. It shares the mint's source of truth, including optional grants.
func TierPermissions(tier agentmode.TokenTier) map[string]string {
	return installationPermissionMap(permissionsForTier(tier))
}

func permissionsForTier(tier agentmode.TokenTier) *gh.InstallationPermissions {
	var perms *gh.InstallationPermissions
	switch tier {
	case agentmode.TokenTierSharedUIDRead:
		// Shared-UID agents cannot isolate credentials from one another.
		// Never deliver a write-capable token, regardless of the agent's role.
		perms = &gh.InstallationPermissions{
			Metadata:     gh.Ptr("read"),
			Contents:     gh.Ptr("read"),
			Actions:      gh.Ptr("read"),
			Checks:       gh.Ptr("read"),
			PullRequests: gh.Ptr("read"),
			Issues:       gh.Ptr("read"),
		}
	case agentmode.TokenTierNewcomer:
		// Newcomers (ISSUES_ONLY agents) can comment on and file issues, and
		// READ code — filing a meaningful issue requires reading the repo it
		// is about (#4289). Write remains impossible: contents:write is
		// absent, so any push authenticates but is rejected server-side by
		// GitHub with 403.
		perms = &gh.InstallationPermissions{
			Issues:   gh.Ptr("write"),
			Contents: gh.Ptr("read"),
			Metadata: gh.Ptr("read"),
		}
	case agentmode.TokenTierContributor:
		perms = &gh.InstallationPermissions{
			Issues:       gh.Ptr("write"),
			Contents:     gh.Ptr("write"),
			PullRequests: gh.Ptr("write"),
			Metadata:     gh.Ptr("read"),
		}
	case "spektacular-read":
		perms = &gh.InstallationPermissions{
			Issues:       gh.Ptr("read"),
			Contents:     gh.Ptr("read"),
			PullRequests: gh.Ptr("read"),
			Metadata:     gh.Ptr("read"),
		}
	case agentmode.SecCheckTier:
		// The sec-check role refinement of the contributor tier (#17426,
		// agentmode.TokenTierForRole): the contributor set plus Dependabot
		// alerts read so the agent can call dependabot/alerts. Scoped to
		// this one role so no other ISSUES_AND_PRS agent's token carries
		// it. Optional like Workflows: the mint below retries without it
		// when the installation has not accepted the App permission.
		perms = &gh.InstallationPermissions{
			Issues:              gh.Ptr("write"),
			Contents:            gh.Ptr("write"),
			PullRequests:        gh.Ptr("write"),
			Metadata:            gh.Ptr("read"),
			VulnerabilityAlerts: gh.Ptr("read"),
		}
	case agentmode.TokenTierTrusted, agentmode.TokenTierMerger, agentmode.SecCheckTrustedTier:
		perms = &gh.InstallationPermissions{
			Issues:       gh.Ptr("write"),
			Contents:     gh.Ptr("write"),
			PullRequests: gh.Ptr("write"),
			Checks:       gh.Ptr("read"),
			Metadata:     gh.Ptr("read"),
			// Workflows:write lets trusted-tier agents push branches that
			// touch .github/workflows (#4677) — without it GitHub rejects
			// such pushes server-side ("refusing to allow a GitHub App to
			// create or update workflow ... without workflows permission").
			// A requested permission must be a subset of what the App
			// installation grants, so if the installation has not accepted
			// Workflows read & write yet, the mint below falls back to a
			// token without it and logs the missing grant instead of
			// breaking every trusted-tier mint.
			Workflows: gh.Ptr("write"),
		}
		if tier == agentmode.SecCheckTrustedTier {
			// The sec-check role refinement of trusted (#17496): adds
			// Dependabot alerts read, optional like Workflows (the mint
			// below retries without it).
			perms.VulnerabilityAlerts = gh.Ptr("read")
		}
	case agentmode.TokenTierReviewer:
		// The reviewer tier is the advisor tier under a distinct name: the
		// role plumbing (agentmode.TokenTierForRole) stays, the permission
		// level does not widen.
		//
		// #7469 briefly gave this tier PullRequests:write so an ADVISORY
		// reviewer could post the verdict it computed rather than write it to
		// a merge-eligibility file nobody reads on a spoke that never runs a
		// merge sweep. That grant was narrowed again in #7487, because hive
		// already had a sanctioned route to the same outcome and it is a
		// better one: the review-request relay (review_request_watcher.go).
		//
		// Everywhere else in hive the GOVERNOR performs the write, not the
		// agent — issue_request_watcher.go, pr_request_watcher.go and
		// merge_request_watcher.go all take a request file from an agent and
		// execute it with the App token. The review watcher is the review
		// analogue, and routing through it is not merely equivalent to a
		// direct `gh pr review`; it is strictly better on three axes:
		//
		//   - Attribution. The relayed review is authored by the App bot. A
		//     direct-token review is authored by the agent's own identity,
		//     outside the App's activity trail.
		//   - Observability. Hive never sees a direct `gh pr review`, so it
		//     lands on no audit trail and counts toward no activity or SLA
		//     accounting. The relay records it.
		//   - Canary / exfiltration. The relay runs review bodies through
		//     scanCanaryText under a fail-closed contract. A direct-token
		//     review skips that scan entirely.
		//
		// Leaving both routes open would mean the easier one wins, and the
		// easier one is the one that cannot be observed. So PullRequests
		// stays at read: the reviewer reads the PR, computes the verdict, and
		// drops a request file for the governor to submit.
		//
		// Contents:read is required for the same reason as the advisor tier:
		// reading the repository at the merge-base is what makes the review
		// worth writing (#4289). Issues is absent on purpose — GitHub cannot
		// separate commenting on an issue from creating one — and
		// Contents:write is absent, so merging and pushing stay impossible.
		perms = &gh.InstallationPermissions{
			Contents:     gh.Ptr("read"),
			Metadata:     gh.Ptr("read"),
			PullRequests: gh.Ptr("read"),
		}
	case agentmode.TokenTierAdvisor:
		// Advisors review agent PRs and audit repo contents — their core
		// function is READING the repo, so Contents:read is required (#4289:
		// without it every contents/tarball API call and git fetch 403s no
		// matter what the installation grants). They must not write:
		// contents:write is absent, so pushes are rejected server-side by
		// GitHub. Don't request issues permission at all to prevent creation.
		perms = &gh.InstallationPermissions{
			Contents:     gh.Ptr("read"),
			Metadata:     gh.Ptr("read"),
			PullRequests: gh.Ptr("read"),
		}
	default:
		perms = &gh.InstallationPermissions{
			Metadata: gh.Ptr("read"),
		}
	}
	return perms
}

// isPermissionNotGrantedMintError reports whether an installation-token mint
// was refused because the request named a permission the installation has
// not accepted (GitHub answers 422 "The permissions requested are not granted
// to this installation."). A timeout, a repo-scope 422 (IsRepoScopeMintError)
// or any other failure is not that case and must not earn a second mint: the
// retry would double the bounded mint window and break the one-mint-per-repo
// accounting the hub relies on to exclude an unmintable repo.
func isPermissionNotGrantedMintError(err error) bool {
	var ghErr *gh.ErrorResponse
	if !errors.As(err, &ghErr) || ghErr.Response == nil {
		return false
	}
	return ghErr.Response.StatusCode == http.StatusUnprocessableEntity &&
		strings.Contains(strings.ToLower(ghErr.Message), "permission")
}

// IsRepoScopeMintError reports whether an installation-token mint failed
// because of the REPOSITORY the token was scoped to, not the tier or the App.
// GitHub answers a token request naming a repository the installation cannot
// see with 422 ("There is at least one repository that does not exist or is
// not accessible to the parent installation") — the shape a renamed repo, a
// deleted repo, or a repo removed from the installation all take (hivecommons/hive#7869).
// A 404 is the same class from an older API surface. Every other failure (bad
// key, permission the installation has not accepted, network, 5xx) is not
// repo-specific and would recur for any candidate.
func IsRepoScopeMintError(err error) bool {
	var ghErr *gh.ErrorResponse
	if !errors.As(err, &ghErr) || ghErr.Response == nil {
		return false
	}
	return ghErr.Response.StatusCode == http.StatusUnprocessableEntity ||
		ghErr.Response.StatusCode == http.StatusNotFound
}

// AgentTokenCachePath returns the per-agent token cache file path.
func AgentTokenCachePath(agentName string) string {
	return crux.AgentTokenCachePath(agentTokenCacheDir, agentName)
}

// BotLoginFilePath returns the trusted bot-identity file path read by
// gh-wrapper.sh's author gate (#4044).
func BotLoginFilePath() string {
	return agentTokenCacheDir + "/" + botLoginFileName
}

// SetBotLogin records the App bot login ("<app-slug>[bot]") so token delivery
// can publish it to the trusted bot-identity file. Empty (no usable App)
// leaves the file unwritten and the wrapper's author gate fail-closed.
func (a *AppAuth) SetBotLogin(login string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.botLogin = login
}

// publishBotLogin writes the trusted bot-identity file the gh wrapper's author
// gate reads (#4044). Failure is deliberately SOFT (warn, never error): the
// file only widens what an agent can list; without it the gate stays exactly
// as fail-closed as before this file existed, whereas failing token delivery
// over it would take down every GitHub operation to protect a listing.
func (a *AppAuth) publishBotLogin() {
	a.mu.RLock()
	login := a.botLogin
	a.mu.RUnlock()
	if login == "" {
		return
	}

	path := BotLoginFilePath()
	if cur, err := os.ReadFile(path); err == nil && string(cur) == login {
		return // already current — skip the write (called on every token refresh)
	}

	// Write-temp-then-rename, the OPPOSITE of the token caches' in-place rule:
	// this file is dev-owned world-readable (no pre-created ownership to
	// preserve), it is shared by every agent, and concurrent launch paths call
	// this without coordination — rename keeps every reader seeing a complete
	// login, never a torn write.
	tmp, err := os.CreateTemp(agentTokenCacheDir, botLoginFileName+".tmp-")
	if err != nil {
		a.logger.Warn("cannot publish bot identity file — author-gated gh listing will stay fail-closed for staff agents (#4044)", "path", path, "error", err)
		return
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // no-op after a successful rename
	_, werr := tmp.WriteString(login)
	if werr == nil {
		werr = tmp.Chmod(botLoginFilePerms)
	}
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), path)
	}
	if werr != nil {
		a.logger.Warn("cannot publish bot identity file — author-gated gh listing will stay fail-closed for staff agents (#4044)", "path", path, "error", werr)
	}
}

// WriteAgentToken mints a tier-scoped token for the given agent and writes it
// into that agent's pre-created cache file.
//
// Delivery model (no chown at runtime):
//
// The hive binary drops privileges to dev (UID 1001) and therefore CANNOT
// chown — handing a file to a different UID requires CAP_CHOWN, which is not
// granted in the hardened/OpenShift environments hive targets (the same
// container already fails NET_ADMIN for iptables). The previous
// implementation wrote a temp file and chowned it to the agent UID; that
// chown ALWAYS failed with EPERM, the temp file was deleted, and no agent on
// any hive ever received a token.
//
// Instead, entrypoint.sh pre-creates the cache file as root, before the
// privilege drop, as dev:hive-<agent> mode 0640 (see the per-agent user loop
// there). That gives us:
//
//   - owner dev  -> this process can rewrite the contents in place
//   - group hive-<agent>, whose only member is that agent -> only the owning
//     agent can read it (NOT group "node", which every agent shares)
//
// The write must therefore be IN PLACE. A write-temp-then-rename would
// replace the pre-created inode with a fresh dev:node one and silently
// destroy both the ownership and the isolation guarantee.
func (a *AppAuth) WriteAgentToken(ctx context.Context, agentName string, tier agentmode.TokenTier, agentUID int) error {
	token, err := a.ScopedToken(ctx, tier)
	if err != nil {
		return fmt.Errorf("minting scoped token for %s: %w", agentName, err)
	}

	// #1861 (proxy-side credential injection, opt-in): with the flag on, the
	// real scoped token never reaches anything the agent can read. It goes into
	// the in-memory registry the MITM proxy injects from, and the cache file —
	// the single choke point every agent-side consumer reads (gh-wrapper.sh's
	// GH_TOKEN, git-credential-hive.sh's password, the manager's GITHUB_TOKEN
	// env push for the MCP server) — receives a visibly-fake placeholder
	// instead. The attack this closes: a prompt-injected agent exfiltrating its
	// own credential; after this divert, everything in the agent's reach is the
	// inert `hive-proxy-injected-<agent>` string. Flag off (the default): the
	// registry is never populated and the file receives the real token,
	// byte-identical to the pre-#1861 behavior.
	fileToken := token
	if proxyInjectGHAuth() {
		storeAgentProxyToken(agentName, token)
		fileToken = AgentDummyToken(agentName)
	}

	if err := os.MkdirAll(agentTokenCacheDir, agentTokenCacheDirPerms); err != nil {
		return fmt.Errorf("creating agent token dir: %w", err)
	}

	// Publish the trusted bot-identity file alongside the token (#4044). Every
	// mint/refresh path re-asserts it, so a pod that lost /var/run self-heals
	// within one token-refresh interval. Soft-fails internally — see doc.
	a.publishBotLogin()

	cachePath := AgentTokenCachePath(agentName)
	// pre_created means entrypoint.sh made this file for the agent, not just
	// that a file is there: one this process created on an earlier write is
	// still dev:node 0600 and the agent still cannot read it.
	existed, preCreated := false, false
	if info, statErr := os.Stat(cachePath); statErr == nil {
		existed = true
		preCreated = crux.AgentTokenCachePreCreated(info)
	}

	// O_TRUNC (not O_APPEND) so a shorter token fully replaces a longer one.
	// The perm argument only applies if the file does not already exist; when
	// entrypoint pre-created it, the existing 0640 dev:hive-<agent> mode wins.
	f, err := os.OpenFile(cachePath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, agentTokenCachePerms)
	if err != nil {
		return fmt.Errorf("opening agent token cache %s: %w", cachePath, err)
	}
	// Shared-UID mode has no private agent group; keep this owner-only even
	// if a previous deployment pre-created a group-readable cache.
	if agentUID == 0 && tier == agentmode.TokenTierSharedUIDRead {
		if err := f.Chmod(agentTokenCachePerms); err != nil {
			_ = f.Close()
			return fmt.Errorf("securing shared-UID token cache %s: %w", cachePath, err)
		}
	}
	if _, err := f.WriteString(fileToken); err != nil {
		_ = f.Close() // best-effort cleanup; the write error is what's returned
		return fmt.Errorf("writing agent token cache %s: %w", cachePath, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("closing agent token cache %s: %w", cachePath, err)
	}

	if !preCreated && agentUID > 0 {
		// The file did not exist, so we just created it as dev:node 0600, or
		// it is the 0600 file an earlier write created (existing=true). The
		// agent UID cannot read it either way. This is a real, silent-auth-
		// failure condition, not a benign fallback: state it plainly and
		// actionably, on every write until the entrypoint re-owns the file at
		// the next boot. Do NOT attempt a chown here; it cannot succeed
		// without CAP_CHOWN and the failure path is what caused this bug in
		// the first place.
		a.logger.Warn("agent token cache was not pre-created by entrypoint — the agent CANNOT read it and will fall back to the shared full-privilege token (least-privilege scoping lost); ensure entrypoint.sh created this file as dev:hive-<agent> 0640",
			"agent", agentName, "uid", agentUID, "path", cachePath, "existing", existed)
	}

	// proxy_injected says which delivery mode produced this cache write (#1861):
	// true = the file holds the inert placeholder and the real token went to the
	// proxy's in-memory registry. Never log token material itself — not even a
	// prefix — on either path.
	a.logger.Info("per-agent token cached", "agent", agentName, "tier", tier, "uid", agentUID, "pre_created", preCreated, "proxy_injected", fileToken != token)
	return nil
}

// InstallationInfo describes the GitHub App installation this hive is
// authenticating as, resolved live from the GitHub API via the app JWT.
type InstallationInfo struct {
	InstallationID int64
	Account        string // login of the org/user the installation belongs to
	AccountType    string // "User" or "Organization"; empty when GitHub did not say
	AppSlug        string // the App's URL slug, for its Permissions & events page
	IssuesPerm     string // granted issues permission: "read", "write", or "" (none)
	// Permissions is the full granted permission map (name → "read" /
	// "write" / "admin"), for the capability probe that asks whether a
	// blocker's missing permission has been granted (hivecommons/hive#15099).
	Permissions map[string]string
}

// Granted reports whether the installation holds permission name at least
// at level ("read" or "write"; "admin" satisfies "write").
func (i *InstallationInfo) Granted(name, level string) bool {
	if i == nil {
		return false
	}
	got := strings.ToLower(strings.TrimSpace(i.Permissions[strings.ToLower(strings.TrimSpace(name))]))
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "read":
		return got == "read" || got == "write" || got == "admin"
	case "write":
		return got == "write" || got == "admin"
	case "admin":
		return got == "admin"
	}
	return got != ""
}

// VerifyInstallation resolves the configured installation and returns the
// account it belongs to plus the granted issues permission. A successful
// token mint alone does not prove write access: a stale installation_id can
// mint valid tokens for a DIFFERENT org (public reads still work, writes 403
// with "Resource not accessible by integration"), and an installation can be
// granted less than the app requests until the org owner approves.
func (a *AppAuth) VerifyInstallation(ctx context.Context) (*InstallationInfo, error) {
	installationID := a.InstallationID()
	jwtToken, err := a.generateJWT()
	if err != nil {
		return nil, fmt.Errorf("generating JWT: %w", err)
	}

	mintCtx, cancel := mintContext(ctx)
	defer cancel()
	jwtClient := newJWTClient(jwtToken, a.apiURL)
	inst, _, err := jwtClient.Apps.GetInstallation(mintCtx, installationID)
	if err != nil {
		return nil, fmt.Errorf("resolving installation %d: %w", installationID, err)
	}

	info := &InstallationInfo{
		InstallationID: installationID,
		Account:        inst.GetAccount().GetLogin(),
		AccountType:    inst.GetAccount().GetType(),
		AppSlug:        inst.GetAppSlug(),
		IssuesPerm:     inst.GetPermissions().GetIssues(),
		Permissions:    installationPermissionMap(inst.GetPermissions()),
	}
	a.rememberInstallation(info)
	return info, nil
}

// VerifyRepoRead proves the ADVISORY-TIER repository read path works for
// owner/repo: it mints an advisor scoped token restricted to that single repo
// (exactly the credential an L2 guide agent receives) and performs a real
// Contents read with it. This is the verification gate for closing #2575's
// "no clone mechanism / no repository access mechanism" findings — a digest
// post only proves issues:write, while those findings are about Contents
// read, which the advisor tier lacked entirely before #4291. A nil return
// means the read demonstrably succeeded; any error means the finding's
// condition may still hold and the caller must not close it.
func (a *AppAuth) VerifyRepoRead(ctx context.Context, owner, repo string) error {
	if owner == "" || repo == "" {
		return fmt.Errorf("verifying repo read: owner and repo are required")
	}
	token, err := a.ScopedTokenForRepos(ctx, "advisor", []string{repo})
	if err != nil {
		return fmt.Errorf("minting advisor token for %s/%s: %w", owner, repo, err)
	}
	readCtx, cancel := mintContext(ctx)
	defer cancel()
	client := newTokenClient(token, a.apiURL)
	// Root directory listing: works on any non-empty repo with Contents:read,
	// unlike a README fetch, which 404s on repos without one.
	if _, _, _, err := client.Repositories.GetContents(readCtx, owner, repo, "", nil); err != nil {
		return fmt.Errorf("reading contents of %s/%s with advisor token: %w", owner, repo, err)
	}
	return nil
}

type appTransport struct {
	auth *AppAuth
	base http.RoundTripper
	// restCallerPrefix, when set, prefixes the REST caller tag of every
	// request so its rate-limit headers are accounted to a separate
	// installation bucket (the reviewer identity, #20153 requirement 9).
	restCallerPrefix string
	// pacer, when set, replaces the process-wide sharedSlowStartState for
	// this transport's requests, so a rate-limit 403 on a separate
	// installation (the reviewer identity, #20153) does not pace the author
	// App's traffic and vice versa.
	pacer *slowStartState
}

func (t *appTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	token, err := t.auth.Token(req.Context())
	if err != nil {
		return nil, fmt.Errorf("getting app token: %w", err)
	}

	ctx := req.Context()
	if t.restCallerPrefix != "" {
		ctx = WithRESTCaller(ctx, t.restCallerPrefix+restCallerFromContext(ctx))
	}
	req2 := req.Clone(ctx)
	req2.Header.Set("Authorization", "Bearer "+token)
	base := t.base
	if base == nil {
		// The App client carries the bulk of the hive's GitHub traffic (every
		// enumeration, sweep and preflight), yet it used to hit the raw shared
		// transport — outside the post-rate-limit pacing every OTHER client
		// got, and with no conditional requests (#7430). Same chain as
		// proxyTrustingHTTPClient now.
		if t.pacer != nil {
			base = otelWrap(&slowStartTransport{
				inner: githubUnpacedTransportChain(sharedProxyTrust.sharedTransport()),
				state: t.pacer,
			})
		} else {
			base = githubTransportChain(sharedProxyTrust.sharedTransport())
		}
	}
	return base.RoundTrip(req2)
}

func NewClientFromApp(auth *AppAuth, org string, repos []string, logger *slog.Logger) *Client {
	return NewClientFromAppWithBotLogin(auth, org, repos, logger, "")
}

func NewClientFromAppWithBotLogin(auth *AppAuth, org string, repos []string, logger *slog.Logger, appBotLogin string) *Client {
	// This factory is the one place where the AppAuth that mints agent tokens
	// meets the resolved bot login (cfg.GitHub.BotLogin()), including every
	// config-refresh/reinit path in main.go. Recording it here is what lets
	// WriteAgentToken publish the trusted bot-identity file for the gh
	// wrapper's author gate (#4044) without threading the login through each
	// call site separately.
	auth.SetBotLogin(appBotLogin)
	transport := &appTransport{
		auth: auth,
	}
	const appClientTimeout = 30 * time.Second
	httpClient := &http.Client{Transport: transport, Timeout: appClientTimeout}
	client := gh.NewClient(httpClient)
	setBaseURL(client, auth.apiURL)

	return &Client{
		client:      client,
		org:         org,
		repos:       repos,
		logger:      logger,
		appAuth:     auth,
		appBotLogin: appBotLogin,
		prDetailTTL: func() time.Duration { return (config.GitHubConfig{}).PRDetailTTL() },
	}
}

// installationPermissionMap flattens the granted permissions go-github
// returns into name → level, dropping ungranted ones.
func installationPermissionMap(p *gh.InstallationPermissions) map[string]string {
	out := map[string]string{}
	if p == nil {
		return out
	}
	put := func(name, level string) {
		if level = strings.TrimSpace(level); level != "" {
			out[name] = level
		}
	}
	put("actions", p.GetActions())
	put("administration", p.GetAdministration())
	put("checks", p.GetChecks())
	put("contents", p.GetContents())
	put("issues", p.GetIssues())
	put("metadata", p.GetMetadata())
	put(PermissionOrganizationHooks, p.GetOrganizationHooks())
	put("pull_requests", p.GetPullRequests())
	put(PermissionRepositoryHooks, p.GetRepositoryHooks())
	put("secrets", p.GetSecrets())
	put(PermissionStatuses, p.GetStatuses())
	put("vulnerability_alerts", p.GetVulnerabilityAlerts())
	put("workflows", p.GetWorkflows())
	return out
}
