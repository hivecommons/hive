package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// A label name with a slash must be PathEscape'd exactly once. The dashboard's
// Accept triage removes stage/015-triage-needed; an unescaped path
// (/labels/stage/015-triage-needed) is a different route to GitHub.
func TestRemoveLabelEscapesSlashInPath(t *testing.T) {
	var gotURI string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotURI = r.RequestURI
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	c := newTestClient(t, server, "acme", []string{"widgets"})

	if err := c.RemoveLabel(context.Background(), "acme/widgets", 7, "stage/015-triage-needed"); err != nil {
		t.Fatalf("RemoveLabel: %v", err)
	}
	const want = "/repos/acme/widgets/issues/7/labels/stage%2F015-triage-needed"
	if gotURI != want {
		t.Fatalf("request URI = %q, want %q (single PathEscape)", gotURI, want)
	}
}

// retryServer answers each DELETE with the next status in statuses (the last
// repeats) and carries the next Retry-After value when one is set.
type retryServer struct {
	mu       sync.Mutex
	statuses []int
	retry    []string
	deletes  int
}

func newRetryServer(t *testing.T, s *retryServer) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if r.Method != http.MethodDelete {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		n := s.deletes
		if n >= len(s.statuses) {
			n = len(s.statuses) - 1
		}
		s.deletes++
		if n < len(s.retry) && s.retry[n] != "" {
			w.Header().Set("Retry-After", s.retry[n])
		}
		w.WriteHeader(s.statuses[n])
	}))
	t.Cleanup(server.Close)
	return newTestClient(t, server, "acme", []string{"widgets"})
}

func fastLabelRemoveRetry(t *testing.T) {
	t.Helper()
	old := labelRemoveRetryBase
	labelRemoveRetryBase = time.Millisecond
	t.Cleanup(func() { labelRemoveRetryBase = old })
}

// A 500-then-200 sequence is exactly one retry: the operator's click succeeds
// instead of surfacing GitHub's transient error.
func TestRemoveLabelRetryingRetriesServerError(t *testing.T) {
	fastLabelRemoveRetry(t)
	s := &retryServer{statuses: []int{http.StatusInternalServerError, http.StatusOK}}
	c := newRetryServer(t, s)

	if err := c.RemoveLabelRetrying(context.Background(), "acme/widgets", 7, "needs-triage"); err != nil {
		t.Fatalf("RemoveLabelRetrying: %v", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.deletes != 2 {
		t.Fatalf("deletes = %d, want one retry", s.deletes)
	}
}

// Retry-After is honoured (a zero-second value here keeps the test fast) and
// a 503 is retried just like a 500.
func TestRemoveLabelRetryingHonoursRetryAfter(t *testing.T) {
	fastLabelRemoveRetry(t)
	s := &retryServer{statuses: []int{http.StatusServiceUnavailable, http.StatusOK}, retry: []string{"0"}}
	c := newRetryServer(t, s)

	if err := c.RemoveLabelRetrying(context.Background(), "acme/widgets", 7, "needs-triage"); err != nil {
		t.Fatalf("RemoveLabelRetrying: %v", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.deletes != 2 {
		t.Fatalf("deletes = %d, want the 503 retried", s.deletes)
	}
}

// A persistent 5xx ends after the bounded attempt count and stays Unknown, so
// the mutation journal reconciles the next click from observed state.
func TestRemoveLabelRetryingExhaustsAttempts(t *testing.T) {
	fastLabelRemoveRetry(t)
	s := &retryServer{statuses: []int{http.StatusInternalServerError}}
	c := newRetryServer(t, s)
	c.SetMutationBoundary(replayTestBoundary(t))

	err := c.RemoveLabelRetrying(context.Background(), "acme/widgets", 7, "needs-triage")
	if err == nil || !strings.Contains(err.Error(), uncertainEffectMsg) {
		t.Fatalf("err = %v, want the uncertain-effect wrapper", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.deletes != labelRemoveRetryAttempts {
		t.Fatalf("deletes = %d, want %d", s.deletes, labelRemoveRetryAttempts)
	}
}

// RemoveLabel itself keeps its single-attempt contract; the retry is an
// explicit opt-in so existing write paths do not change behaviour.
func TestRemoveLabelDoesNotRetryByDefault(t *testing.T) {
	fastLabelRemoveRetry(t)
	s := &retryServer{statuses: []int{http.StatusInternalServerError, http.StatusOK}}
	c := newRetryServer(t, s)

	if err := c.RemoveLabel(context.Background(), "acme/widgets", 7, "needs-triage"); err == nil {
		t.Fatal("want the first 500 surfaced")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.deletes != 1 {
		t.Fatalf("deletes = %d, want exactly one attempt", s.deletes)
	}
}
