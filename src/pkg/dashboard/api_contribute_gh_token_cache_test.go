package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The token validation cache is process-wide, so every test below uses its own
// token string: a shared token would be answered from another test's entry and
// the call counts would mean nothing.

// tokenCheckMock serves /user with a fixed status and headers, counting hits.
func tokenCheckMock(t *testing.T, status int, headers map[string]string, login string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = w.Write([]byte(`{"login":"` + login + `"}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// tokenCacheEntry reads one entry under the cache lock.
func tokenCacheEntry(token string) (ghTokenCacheEntry, bool) {
	ghTokenCacheMu.RLock()
	defer ghTokenCacheMu.RUnlock()
	entry, ok := ghTokenCache[ghTokenCacheKey(token)]
	return entry, ok
}

// expireTokenCacheEntry moves an entry's deadline into the past so the next
// call re-checks, without a test sleeping through a real TTL.
func expireTokenCacheEntry(token string) {
	ghTokenCacheMu.Lock()
	defer ghTokenCacheMu.Unlock()
	key := ghTokenCacheKey(token)
	entry, ok := ghTokenCache[key]
	if !ok {
		panic("expireTokenCacheEntry: no entry for token")
	}
	entry.expiresAt = time.Now().Add(-time.Second)
	ghTokenCache[key] = entry
}

func TestValidateGitHubTokenCachesSuccess(t *testing.T) {
	srv, hits := tokenCheckMock(t, http.StatusOK, nil, "octo-cache")
	token := "ghp_success_cached_case"

	login, failure := validateGitHubTokenDetail(token, srv.URL)
	if login != "octo-cache" || failure != "" {
		t.Fatalf("first check = (%q, %q), want (octo-cache, \"\")", login, failure)
	}
	login, failure = validateGitHubTokenDetail(token, srv.URL)
	if login != "octo-cache" || failure != "" {
		t.Fatalf("cached check = (%q, %q), want (octo-cache, \"\")", login, failure)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("GitHub /user called %d times, want 1 for a cached success", got)
	}

	entry, ok := tokenCacheEntry(token)
	if !ok {
		t.Fatal("success was not cached")
	}
	remaining := time.Until(entry.expiresAt)
	if remaining < ghTokenSuccessTTL-time.Minute || remaining > ghTokenSuccessTTL {
		t.Fatalf("success TTL remaining = %v, want about %v", remaining, ghTokenSuccessTTL)
	}
}

func TestValidateGitHubTokenCachesRateLimitFailure(t *testing.T) {
	srv, hits := tokenCheckMock(t, http.StatusForbidden, map[string]string{"X-RateLimit-Remaining": "0"}, "")
	token := "ghp_ratelimit_cached_case"

	login, failure := validateGitHubTokenDetail(token, srv.URL)
	if login != "" || failure != ghTokenFailureRateLimited {
		t.Fatalf("first check = (%q, %q), want (\"\", %q)", login, failure, ghTokenFailureRateLimited)
	}
	// The second call must be answered from the negative cache: this is the
	// whole point, because during a rate-limit window every miss is another
	// refused GitHub call.
	if _, failure := validateGitHubTokenDetail(token, srv.URL); failure != ghTokenFailureRateLimited {
		t.Fatalf("cached check failure = %q, want %q", failure, ghTokenFailureRateLimited)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("GitHub /user called %d times inside the negative TTL, want 1", got)
	}

	entry, ok := tokenCacheEntry(token)
	if !ok {
		t.Fatal("failure was not cached")
	}
	if entry.failure != ghTokenFailureRateLimited {
		t.Fatalf("cached failure = %q, want %q", entry.failure, ghTokenFailureRateLimited)
	}
	remaining := time.Until(entry.expiresAt)
	if remaining > ghTokenRetryTTL || remaining <= 0 {
		t.Fatalf("rate-limit TTL remaining = %v, want at most %v and positive", remaining, ghTokenRetryTTL)
	}
}

func TestValidateGitHubTokenCachesRejectionLongerThanRateLimit(t *testing.T) {
	srv, hits := tokenCheckMock(t, http.StatusUnauthorized, nil, "")
	token := "ghp_rejected_cached_case"

	if _, failure := validateGitHubTokenDetail(token, srv.URL); failure != ghTokenFailureRejected {
		t.Fatalf("failure = %q, want %q", failure, ghTokenFailureRejected)
	}
	if _, failure := validateGitHubTokenDetail(token, srv.URL); failure != ghTokenFailureRejected {
		t.Fatalf("cached failure = %q, want %q", failure, ghTokenFailureRejected)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("GitHub /user called %d times, want 1 for a cached rejection", got)
	}
	entry, _ := tokenCacheEntry(token)
	remaining := time.Until(entry.expiresAt)
	if remaining <= ghTokenRetryTTL {
		t.Fatalf("rejection TTL remaining = %v, want longer than the retry TTL %v", remaining, ghTokenRetryTTL)
	}
	if remaining > ghTokenRejectedTTL {
		t.Fatalf("rejection TTL remaining = %v, want at most %v", remaining, ghTokenRejectedTTL)
	}
}

func TestValidateGitHubTokenRetriesAfterCachedFailureExpires(t *testing.T) {
	var hits atomic.Int32
	status := http.StatusForbidden
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if status == http.StatusForbidden {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.WriteHeader(status)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"login":"octo-recovered"}`))
	}))
	t.Cleanup(srv.Close)
	token := "ghp_expiry_retry_case"

	if _, failure := validateGitHubTokenDetail(token, srv.URL); failure != ghTokenFailureRateLimited {
		t.Fatalf("failure = %q, want %q", failure, ghTokenFailureRateLimited)
	}

	// The rate-limit window clears: the same token must be accepted on the
	// next call after the cached failure's deadline, without a restart.
	status = http.StatusOK
	if _, failure := validateGitHubTokenDetail(token, srv.URL); failure != ghTokenFailureRateLimited {
		t.Fatalf("inside the TTL the cached failure must still answer, got %q", failure)
	}
	expireTokenCacheEntry(token)
	login, failure := validateGitHubTokenDetail(token, srv.URL)
	if login != "octo-recovered" || failure != "" {
		t.Fatalf("after expiry = (%q, %q), want (octo-recovered, \"\")", login, failure)
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("GitHub /user called %d times, want 2 (one cached failure, one retry)", got)
	}
}

func TestValidateGitHubTokenTransientFailureIsUnavailableNotRejected(t *testing.T) {
	srv, _ := tokenCheckMock(t, http.StatusInternalServerError, nil, "")
	if _, failure := validateGitHubTokenDetail("ghp_transient_case", srv.URL); failure != ghTokenFailureUnavailable {
		t.Fatalf("failure = %q, want %q", failure, ghTokenFailureUnavailable)
	}
}

// A rate-limited hive must not tell a worker its credential is invalid: the
// refusal has to name the budget problem so the worker backs off instead of
// discarding a good token.
func TestReviewQueueRefusalNamesRateLimit(t *testing.T) {
	s := covApiServer(t)
	srv, _ := tokenCheckMock(t, http.StatusForbidden, map[string]string{"X-RateLimit-Remaining": "0"}, "")
	s.deps.Config.GitHub.OAuthAPIURLOverride = srv.URL

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/contribute/review-queue", nil)
	req.Header.Set("Authorization", "Bearer ghp_ratelimit_refusal_case")
	s.handleContributeReviewQueue(rec, req)

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusTooManyRequests)
	}
	if got := rec.Header().Get("Retry-After"); got == "" {
		t.Fatal("a rate-limit refusal must carry Retry-After")
	}
	body := rec.Body.String()
	if !strings.Contains(strings.ToLower(body), "rate limit") {
		t.Fatalf("body %q does not name the rate limit", body)
	}
	if strings.Contains(body, "Invalid or missing GitHub token") {
		t.Fatalf("rate-limited refusal %q still reads as an invalid credential", body)
	}
}

func TestReviewQueueRefusalKeeps401ForRejectedToken(t *testing.T) {
	s := covApiServer(t)
	srv, _ := tokenCheckMock(t, http.StatusUnauthorized, nil, "")
	s.deps.Config.GitHub.OAuthAPIURLOverride = srv.URL

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/contribute/review-queue", nil)
	req.Header.Set("Authorization", "Bearer ghp_rejected_refusal_case")
	s.handleContributeReviewQueue(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 for a rejected token", rec.Code)
	}
}
