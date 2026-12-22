package dashboard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// validateGitHubToken checks a GitHub personal access token against the GitHub API
// and returns the authenticated username, or empty string on failure.
var (
	ghTokenCacheMu sync.RWMutex
	ghTokenCache   = map[string]ghTokenCacheEntry{}
)

const (
	// ghTokenSuccessTTL is how long a validated token→login mapping is
	// trusted. It is deliberately generous: every worker in a fleet asks the
	// hive's gate on every cycle, and a short TTL turned that into one
	// https://api.github.com/user call per worker per cycle — tens of
	// requests a minute against the same 5000/hour budget the agents need
	// for real work. A revoked token is still refused within this window,
	// and revocation is a rare, human action, so the trade is the budget
	// against a bounded delay in noticing one.
	ghTokenSuccessTTL = 15 * time.Minute

	// ghTokenRejectedTTL is how long a token GitHub answered 401 for is
	// remembered as invalid. That answer is a property of the credential, not
	// of the moment, so it can be cached longer than a transient failure:
	// re-asking GitHub cannot make a revoked token valid, and a stale-client
	// retry loop must not burn budget proving it.
	ghTokenRejectedTTL = 5 * time.Minute

	// ghTokenRetryTTL is the negative-cache TTL for a validation that failed
	// for a reason that may clear on its own: GitHub rate-limiting us (403
	// with x-ratelimit-remaining: 0) or a transient network/5xx failure. It
	// stays short because the answer can flip: once the window resets a
	// valid token must be accepted again without a hive restart. Caching it
	// at all is what stops a rate-limited window from turning every gate
	// check in the fleet into another refused call — the failure mode that
	// answered 401 to every request for the rest of the window.
	ghTokenRetryTTL = 60 * time.Second

	// ghTokenStaleGrace is how long past a success a token GitHub verified
	// keeps its login while the re-check cannot be answered (GitHub rate
	// limiting the check, or unreachable). The re-check falls due every
	// ghTokenSuccessTTL for every worker of a farm at once, and a farm's
	// token is the one most likely to be rate limited; without the grace a
	// refused re-check answered 429 to every renew and heartbeat of the whole
	// fleet for ghTokenRetryTTL, claims lapsed under live workers, and their
	// finished reviews were refused as stale (hivecommons/hive#26188). A
	// re-check GitHub answers 401 for is a rejection and ends the login at
	// once: the grace covers only answers that say nothing about the
	// credential.
	ghTokenStaleGrace = 15 * time.Minute

	// ghTokenCacheMaxEntries bounds the process-wide cache. Failures are
	// cached now too, and a failure is reachable by anyone who can send a
	// bearer token to a public /api/contribute route, so the map needs a cap
	// it did not need when it only ever held tokens GitHub had accepted.
	// Expired entries are swept first; a still-full cache drops an arbitrary
	// entry rather than refusing the answer.
	ghTokenCacheMaxEntries = 4096

	// tokenValidateTimeout bounds one token check.
	tokenValidateTimeout = 10 * time.Second
)

// ghTokenFailure* name why a token validation did not yield a login, so a
// caller can tell a revoked credential from a budget problem. They are
// distinct because the operator action differs: rotate the token, or wait.
const (
	// ghTokenFailureMissing is an empty bearer token: nothing to check.
	ghTokenFailureMissing = "missing"
	// ghTokenFailureRejected is GitHub's 401: the credential is not valid.
	ghTokenFailureRejected = "rejected"
	// ghTokenFailureRateLimited is GitHub's 403 rate-limit answer. The token
	// may be perfectly good; the hive has no budget to prove it right now.
	ghTokenFailureRateLimited = "rate_limited"
	// ghTokenFailureUnavailable is every other failure (transport error, 5xx,
	// a 403 that is not a rate limit). Unknown, so the caller must not treat
	// it as a revoked credential.
	ghTokenFailureUnavailable = "unavailable"
)

type ghTokenCacheEntry struct {
	username  string
	failure   string
	expiresAt time.Time
	// verifiedAt is when GitHub last answered for this login with a 200. It
	// is carried across a grace extension, so the grace is measured from the
	// real verification and cannot renew itself.
	verifiedAt time.Time
}

// ghTokenCacheKey hashes a bearer token so the process-wide cache never holds
// credential material as a map key (a heap dump of the cache would otherwise
// be a list of live tokens).
func ghTokenCacheKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// ghTokenFailureFromResponse classifies a non-200 token check. GitHub's
// rate-limit answer is a 403 carrying x-ratelimit-remaining: 0, or a
// Retry-After for the secondary limit; both mean "ask again later", never
// "this token is bad".
func ghTokenFailureFromResponse(resp *http.Response) string {
	switch {
	case resp == nil:
		return ghTokenFailureUnavailable
	case resp.StatusCode == http.StatusUnauthorized:
		return ghTokenFailureRejected
	case resp.StatusCode == http.StatusForbidden &&
		(resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.Header.Get("Retry-After") != ""):
		return ghTokenFailureRateLimited
	default:
		return ghTokenFailureUnavailable
	}
}

// validateGitHubToken checks a token against the GitHub API user endpoint.
// apiURL overrides the API base for GHE; pass empty for default github.com.
// Callers that must explain a refusal use validateGitHubTokenDetail.
func validateGitHubToken(token, apiURL string) string {
	username, _ := validateGitHubTokenDetail(token, apiURL)
	return username
}

// ghTokenCheckResult is one token check's answer, as shared between the
// callers that asked for the same token while it ran.
type ghTokenCheckResult struct {
	username string
	failure  string
}

// ghTokenChecks shares one live check among every caller presenting the same
// token while that check runs (hivecommons/hive#25981). The cache alone did
// not do that: when an entry lapsed, every worker of a fleet that called
// before the first check returned made its own GET /user with the same
// token, which is the same-second burst GitHub's secondary rate limit
// refuses and, against a slow GitHub, a pile of ten-second waits. Keyed by
// the token hash, like the cache.
var ghTokenChecks inflightGroup[ghTokenCheckResult]

// ghTokenCached returns the live cache entry for key, if there is one.
func ghTokenCached(key string) (ghTokenCacheEntry, bool) {
	ghTokenCacheMu.RLock()
	defer ghTokenCacheMu.RUnlock()
	entry, ok := ghTokenCache[key]
	if !ok || !time.Now().Before(entry.expiresAt) {
		return ghTokenCacheEntry{}, false
	}
	return entry, true
}

// validateGitHubTokenDetail resolves token to a GitHub login, or returns the
// reason it could not. Both successes and failures are cached (keyed by token
// hash) so a fleet-wide gate check costs at most one GitHub call per token per
// TTL, even while GitHub is refusing the check, and callers that arrive while
// that one call is in flight wait for its answer instead of making their own.
//
// Revocation is unchanged by the sharing: a shared answer is exactly the
// answer the cache would have given a moment later, a success is trusted for
// ghTokenSuccessTTL and no longer, and a failure never yields a login.
func validateGitHubTokenDetail(token, apiURL string) (username, failure string) {
	if token == "" {
		return "", ghTokenFailureMissing
	}

	key := ghTokenCacheKey(token)
	if entry, ok := ghTokenCached(key); ok {
		return entry.username, entry.failure
	}

	res, _ := ghTokenChecks.do(key, func() ghTokenCheckResult {
		// A caller that missed the cache just as the previous check stored
		// its answer must not repeat that check.
		if entry, ok := ghTokenCached(key); ok {
			return ghTokenCheckResult{username: entry.username, failure: entry.failure}
		}
		username, failure, ttl := checkGitHubToken(token, apiURL)

		now := time.Now()
		verifiedAt := now
		ghTokenCacheMu.Lock()
		if prev, ok := ghTokenCache[key]; ok && ghTokenKeepsLogin(prev, failure, now) {
			// The re-check could not be answered and says nothing about the
			// credential: keep the login GitHub last verified, and ask again
			// after the retry TTL.
			username, failure, verifiedAt = prev.username, "", prev.verifiedAt
		}
		for cachedKey, entry := range ghTokenCache {
			if !now.Before(entry.expiresAt) {
				delete(ghTokenCache, cachedKey)
			}
		}
		for cachedKey := range ghTokenCache {
			if len(ghTokenCache) < ghTokenCacheMaxEntries {
				break
			}
			delete(ghTokenCache, cachedKey)
		}
		ghTokenCache[key] = ghTokenCacheEntry{username: username, failure: failure, expiresAt: now.Add(ttl), verifiedAt: verifiedAt}
		ghTokenCacheMu.Unlock()
		return ghTokenCheckResult{username: username, failure: failure}
	})
	return res.username, res.failure
}

// ghTokenKeepsLogin reports whether a token whose re-check just failed with
// failure keeps the login in prev, its previous cache entry: prev is a
// success GitHub verified within ghTokenStaleGrace past its own TTL, and the
// failure is one that says nothing about the credential. A rejection (401),
// and a token never verified, keep nothing.
func ghTokenKeepsLogin(prev ghTokenCacheEntry, failure string, now time.Time) bool {
	if failure != ghTokenFailureRateLimited && failure != ghTokenFailureUnavailable {
		return false
	}
	if prev.username == "" || prev.verifiedAt.IsZero() {
		return false
	}
	return now.Before(prev.verifiedAt.Add(ghTokenSuccessTTL + ghTokenStaleGrace))
}

// checkGitHubToken performs one live validation and returns the login (empty
// on failure), the failure reason, and how long that answer may be cached.
func checkGitHubToken(token, apiURL string) (username, failure string, ttl time.Duration) {
	userEndpoint := config.DefaultGitHubAPIURL + "/user"
	ctx := context.Background()
	if apiURL != "" && apiURL != config.DefaultGitHubAPIURL {
		userEndpoint = apiURL + "/user"
		// A configured API URL is intentionally chosen and may be private;
		// githubTokenTransport still pins and checks every dial to it.
		ctx = context.WithValue(ctx, githubTokenConfiguredTargetKey{}, true)
	}

	client := &http.Client{
		Timeout:       tokenValidateTimeout,
		Transport:     githubTokenRoundTripper(),
		CheckRedirect: githubTokenCheckRedirect,
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, userEndpoint, nil)
	if err != nil {
		// A locally malformed request never reaches GitHub, so there is no
		// answer to cache; the retry TTL just keeps the contract uniform.
		return "", ghTokenFailureUnavailable, ghTokenRetryTTL
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := client.Do(req)
	if err != nil {
		return "", ghTokenFailureUnavailable, ghTokenRetryTTL
	}
	defer closeHTTPBody(resp.Body)

	if resp.StatusCode != http.StatusOK {
		failure := ghTokenFailureFromResponse(resp)
		ttl := ghTokenRetryTTL
		if failure == ghTokenFailureRejected {
			ttl = ghTokenRejectedTTL
		}
		return "", failure, ttl
	}

	var user struct {
		Login string `json:"login"`
	}
	if json.NewDecoder(resp.Body).Decode(&user) != nil || strings.TrimSpace(user.Login) == "" {
		// A 200 with no usable login is a GitHub-side oddity, not proof the
		// credential is bad: cache briefly and let a later check retry.
		return "", ghTokenFailureUnavailable, ghTokenRetryTTL
	}
	return user.Login, "", ghTokenSuccessTTL
}

// refuseUnverifiedGitHubIdentity writes the response for a caller whose GitHub
// identity could not be resolved. It names the real reason: a rate-limited
// window answers 429 with Retry-After (back off, the credential may be fine),
// an unreachable GitHub answers 503, and only a genuine 401 is reported as an
// unknown identity. Before this, every failure was flattened into 401, so a
// worker holding a valid token discarded it during a rate-limit window.
func refuseUnverifiedGitHubIdentity(w http.ResponseWriter, failure, purpose string) {
	switch failure {
	case ghTokenFailureRateLimited:
		w.Header().Set("Retry-After", strconv.Itoa(int(ghTokenRetryTTL.Seconds())))
		jsonError(w, "GitHub is rate limiting this hive, so the caller's identity cannot be checked right now; the credential was not rejected. Retry after "+
			strconv.Itoa(int(ghTokenRetryTTL.Seconds()))+"s. "+purpose, http.StatusTooManyRequests)
	case ghTokenFailureUnavailable:
		w.Header().Set("Retry-After", strconv.Itoa(int(ghTokenRetryTTL.Seconds())))
		jsonError(w, "GitHub could not be reached to check the caller's identity; the credential was not rejected. Retry after "+
			strconv.Itoa(int(ghTokenRetryTTL.Seconds()))+"s. "+purpose, http.StatusServiceUnavailable)
	default:
		jsonError(w, purpose, http.StatusUnauthorized)
	}
}

// resolveVerifiedContributorIdentityDetail is the contributor-identity resolver
// reporting WHY a token-backed identity could not be resolved (the
// ghTokenFailure* constants), so a handler can answer 429 or 503 instead of
// calling a rate-limited but valid credential "unknown". It deliberately
// repeats the header/token/config reads of resolveVerifiedContributorIdentity
// (api_contribute.go) rather than editing that function: the api-reference
// cites api_contribute.go by line, and a re-based resolver would rewrite
// citations for routes this change never touches. Keep the two in step.
func (s *Server) resolveVerifiedContributorIdentityDetail(r *http.Request) (username, failure string) {
	if user := strings.TrimSpace(r.Header.Get("X-Hive-User")); user != "" {
		return user, ""
	}
	token := registrationTokenFromAuthorization(r)
	if token == "" {
		return "", ghTokenFailureMissing
	}
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return "", ghTokenFailureUnavailable
	}
	return validateGitHubTokenDetail(token, s.deps.Config.GitHub.OAuthAPIURL())
}
