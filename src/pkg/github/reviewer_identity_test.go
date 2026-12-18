package github

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	reviewerTestAuthorToken   = "author-installation-token"
	reviewerTestReviewerToken = "reviewer-installation-token"
)

// reviewerTestAuth is an AppAuth with a cached token, so requests sign without
// a mint and the test sees which installation token each client sends.
func reviewerTestAuth(t *testing.T, token, apiURL string) *AppAuth {
	t.Helper()
	a := newTestAppAuth(t, filepath.Join(t.TempDir(), "token.cache"))
	a.apiURL = apiURL
	a.cachedToken = token
	a.tokenExpiry = time.Now().Add(2 * time.Hour)
	return a
}

func reviewerTestServer(t *testing.T, onRequest func(w http.ResponseWriter, r *http.Request)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		onRequest(w, r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"name":"repo","full_name":"owner/repo"}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestReviewerClientSignsWithReviewerInstallationToken(t *testing.T) {
	var gotAuth []string
	srv := reviewerTestServer(t, func(_ http.ResponseWriter, r *http.Request) {
		gotAuth = append(gotAuth, r.Header.Get("Authorization"))
	})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	authorAuth := reviewerTestAuth(t, reviewerTestAuthorToken, srv.URL+"/")
	reviewerAuth := reviewerTestAuth(t, reviewerTestReviewerToken, srv.URL+"/")

	client := NewClientFromAppWithBotLogin(authorAuth, "owner", []string{"repo"}, logger, "author-app[bot]")
	if _, _, ok := client.reviewerClient(); ok {
		t.Fatal("reviewerClient() ok = true before SetReviewerIdentity, want false (identities absent)")
	}

	client.SetReviewerIdentity(NewReviewerGitHubClient(reviewerAuth), "reviewer-app[bot]")
	rc, login, ok := client.reviewerClient()
	if !ok || rc == nil {
		t.Fatal("reviewerClient() ok = false after SetReviewerIdentity, want true")
	}
	if login != "reviewer-app[bot]" {
		t.Fatalf("reviewer login = %q, want reviewer-app[bot]", login)
	}
	reviewerAuth.mu.RLock()
	reviewerBotLogin := reviewerAuth.botLogin
	reviewerAuth.mu.RUnlock()
	if reviewerBotLogin != "" {
		t.Fatalf("reviewer AppAuth bot login = %q, want empty so WriteAgentToken never publishes it", reviewerBotLogin)
	}

	if _, _, err := rc.Repositories.Get(context.Background(), "owner", "reviewer-repo"); err != nil {
		t.Fatalf("reviewer Repositories.Get: %v", err)
	}
	if _, _, err := client.GoGitHub().Repositories.Get(context.Background(), "owner", "author-repo"); err != nil {
		t.Fatalf("author Repositories.Get: %v", err)
	}
	if len(gotAuth) != 2 {
		t.Fatalf("fake GitHub saw %d requests, want 2", len(gotAuth))
	}
	if gotAuth[0] != "Bearer "+reviewerTestReviewerToken {
		t.Fatalf("reviewer request Authorization = %q, want the reviewer installation token", gotAuth[0])
	}
	if gotAuth[1] != "Bearer "+reviewerTestAuthorToken {
		t.Fatalf("author request Authorization = %q, want the author installation token", gotAuth[1])
	}

	client.SetReviewerIdentity(nil, "reviewer-app[bot]")
	if _, _, ok := client.reviewerClient(); ok {
		t.Fatal("reviewerClient() ok = true after clearing, want false")
	}
}

func TestReviewerResponseDoesNotMoveAuthorCoreBucket(t *testing.T) {
	resetRESTAccountingForTest(t, time.Now())
	t.Cleanup(ResetRateLimitBudgetForTest)
	srv := reviewerTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Resource", "core")
		w.Header().Set("X-RateLimit-Reset", "1800000000")
		if r.Header.Get("Authorization") == "Bearer "+reviewerTestReviewerToken {
			w.Header().Set("X-RateLimit-Limit", "5000")
			w.Header().Set("X-RateLimit-Remaining", "1")
			return
		}
		w.Header().Set("X-RateLimit-Limit", "15000")
		w.Header().Set("X-RateLimit-Remaining", "12000")
	})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := NewClientFromAppWithBotLogin(reviewerTestAuth(t, reviewerTestAuthorToken, srv.URL+"/"), "owner", []string{"repo"}, logger, "author-app[bot]")
	client.SetReviewerIdentity(NewReviewerGitHubClient(reviewerTestAuth(t, reviewerTestReviewerToken, srv.URL+"/")), "reviewer-app[bot]")

	if _, _, err := client.GoGitHub().Repositories.Get(context.Background(), "owner", "author-bucket"); err != nil {
		t.Fatalf("author Repositories.Get: %v", err)
	}
	before, _, ok := CoreRateLimitSnapshot()
	if !ok || before != 12000 {
		t.Fatalf("author core snapshot = (%d, %v), want (12000, true)", before, ok)
	}

	rc, _, ok := client.reviewerClient()
	if !ok {
		t.Fatal("reviewerClient() ok = false, want true")
	}
	if _, _, err := rc.Repositories.Get(context.Background(), "owner", "reviewer-bucket"); err != nil {
		t.Fatalf("reviewer Repositories.Get: %v", err)
	}
	after, _, ok := CoreRateLimitSnapshot()
	if !ok || after != before {
		t.Fatalf("author core snapshot after reviewer request = (%d, %v), want unchanged %d", after, ok, before)
	}

	var sawReviewer bool
	for _, c := range RESTTopConsumers(50) {
		if strings.HasPrefix(c.Caller, reviewerRESTCallerPrefix) {
			sawReviewer = true
		}
	}
	if !sawReviewer {
		t.Fatal("reviewer request not attributed to a reviewer REST caller in RESTTopConsumers")
	}
}

func TestReviewerTokenCachePathIsSeparate(t *testing.T) {
	if ReviewerTokenCachePath == TokenCachePath || ReviewerTokenCachePath == DocsTokenCachePath {
		t.Fatalf("ReviewerTokenCachePath %q must differ from the author and docs caches", ReviewerTokenCachePath)
	}
	if filepath.Dir(ReviewerTokenCachePath) != filepath.Dir(TokenCachePath) {
		t.Fatalf("ReviewerTokenCachePath dir = %q, want the author cache dir %q", filepath.Dir(ReviewerTokenCachePath), filepath.Dir(TokenCachePath))
	}
}

func TestReviewerIdentityFallbackStatus(t *testing.T) {
	ClearReviewerIdentityFallback()
	t.Cleanup(ClearReviewerIdentityFallback)
	if _, ok := ReviewerIdentityFallback(); ok {
		t.Fatal("ReviewerIdentityFallback() ok = true with nothing recorded")
	}
	RecordReviewerIdentityFallback("reviewer App key could not be loaded")
	reason, ok := ReviewerIdentityFallback()
	if !ok || reason != "reviewer App key could not be loaded" {
		t.Fatalf("ReviewerIdentityFallback() = (%q, %v), want the recorded reason", reason, ok)
	}
}

// A reviewer rate-limit 403 must engage only the reviewer's pacing ledger,
// never the process-wide one the author App's traffic queues behind.
func TestReviewerRateLimitDoesNotPaceAuthorTraffic(t *testing.T) {
	ResetRateLimitPacingForTest()
	t.Cleanup(ResetRateLimitPacingForTest)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"message":"You have exceeded a secondary rate limit."}`)
	}))
	t.Cleanup(srv.Close)

	rc := NewReviewerGitHubClient(reviewerTestAuth(t, reviewerTestReviewerToken, srv.URL+"/"))
	_, _, _ = rc.Repositories.Get(context.Background(), "owner", "reviewer-limited")

	now := time.Now()
	if !reviewerSlowStartState.cautious(now) {
		t.Fatal("reviewer pacing not engaged after a reviewer secondary-limit 403")
	}
	if sharedSlowStartState.cautious(now) {
		t.Fatal("shared (author) pacing engaged by a reviewer 403, want it untouched")
	}
}
