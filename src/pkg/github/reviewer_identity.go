package github

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/hivecommons/hive/pkg/tracing"
)

// Opt-in reviewer App identity (github.identities.reviewer), phase 1 of
// RFC #20153. A second, least-privilege App posts reviews so they do not come
// from the bot that authored the PR. This file builds its client and records
// whether boot fell back to the author App. The review relay posts with it
// (review_relay_reviewer_identity.go, #20562).

// MetricGitHubReviewerIdentityFallbacks counts boots (and reinits) where a
// configured reviewer identity could not be loaded and reviews fall back to
// the author App (#20153 requirement 8).
const MetricGitHubReviewerIdentityFallbacks = "github.identity.reviewer.fallbacks" // counter {reason}

// NewReviewerGitHubClient builds the go-github client for the reviewer App
// from its own AppAuth. Unlike NewClientFromAppWithBotLogin it never calls
// SetBotLogin: WriteAgentToken publishes an AppAuth's bot login to agents
// (#4044), and agents must never get the reviewer token or key (#20153
// requirement 7). Every request is tagged with a reviewer REST caller so its
// rate-limit headers do not move the author App's core bucket, and is paced
// by reviewerSlowStartState so a reviewer rate-limit 403 does not throttle
// author traffic (and an author 403 does not throttle reviews).
func NewReviewerGitHubClient(auth *AppAuth) *gh.Client {
	transport := &appTransport{auth: auth, restCallerPrefix: reviewerRESTCallerPrefix, pacer: reviewerSlowStartState}
	const reviewerClientTimeout = 30 * time.Second
	client := gh.NewClient(&http.Client{Transport: transport, Timeout: reviewerClientTimeout})
	setBaseURL(client, auth.apiURL)
	return client
}

// reviewerSlowStartState is the reviewer App's own pacing ledger: it is a
// separate installation with its own rate-limit buckets, so it must not share
// sharedSlowStartState with the author App.
var reviewerSlowStartState = newSlowStartState()

var (
	reviewerIdentityMu       sync.RWMutex
	reviewerIdentityFallback string

	reviewerFallbackCounterOnce sync.Once
	reviewerFallbackCounter     metric.Int64Counter
)

// RecordReviewerIdentityFallback records that the configured reviewer
// identity is not in use and reviews fall back to the author App. reason is
// operator-facing and surfaces in the dashboard health check.
func RecordReviewerIdentityFallback(reason string) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "reviewer identity unavailable"
	}
	reviewerIdentityMu.Lock()
	reviewerIdentityFallback = reason
	reviewerIdentityMu.Unlock()
	reviewerFallbackCounterOnce.Do(func() {
		reviewerFallbackCounter, _ = tracing.Meter(githubInstrumentationScope).Int64Counter(
			MetricGitHubReviewerIdentityFallbacks,
			metric.WithDescription("Times a configured reviewer App identity fell back to the author App."))
	})
	if reviewerFallbackCounter != nil {
		reviewerFallbackCounter.Add(context.Background(), 1, metric.WithAttributes(attribute.String("reason", reason)))
	}
}

// ClearReviewerIdentityFallback clears the recorded fallback: the reviewer
// identity is either loaded or not configured.
func ClearReviewerIdentityFallback() {
	reviewerIdentityMu.Lock()
	reviewerIdentityFallback = ""
	reviewerIdentityMu.Unlock()
}

// ReviewerIdentityFallback reports the reason the configured reviewer
// identity fell back to the author App; ok is false when it did not.
func ReviewerIdentityFallback() (reason string, ok bool) {
	reviewerIdentityMu.RLock()
	defer reviewerIdentityMu.RUnlock()
	return reviewerIdentityFallback, reviewerIdentityFallback != ""
}
