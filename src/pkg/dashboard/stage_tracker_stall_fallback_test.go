package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stallfallback"
)

// stallFallbackGH is the forge stand-in for the stall-budget sweep tests: a
// test server that records the order of the write calls applyStallFallback
// makes and can fail the issue-label write on demand, the way a GitHub App
// without issues:write would (403).
type stallFallbackGH struct {
	mu       sync.Mutex
	calls    []string
	failNext bool
	// blocker8State is what GET /repos/myorg/repo1/issues/8 serves: the
	// blocker a blocked verdict names in the worker-finding tests. "open"
	// unless a test closes it between two reports.
	blocker8State string
}

func (f *stallFallbackGH) server(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	// EnsureIssueLabel's existence probe (adoption/supersede is not an
	// origin/* label, so it takes the plain GetLabel path).
	mux.HandleFunc("/repos/myorg/repo1/labels/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("labels probe method = %s, want GET", r.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"name": "adoption/supersede"})
	})
	// IssueSummary's read of the blocker a blocked verdict names
	// (verdictBlockerStillOpen): myorg/repo1#8 in the worker-finding tests.
	mux.HandleFunc("/repos/myorg/repo1/issues/8", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		state := f.blocker8State
		f.mu.Unlock()
		if state == "" {
			state = "open"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"number": 8, "state": state, "title": "the blocker"})
	})
	mux.HandleFunc("/repos/myorg/repo1/pulls/7/files", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"filename":"src/a.go"}]`))
	})
	mux.HandleFunc("/repos/myorg/repo1/issues/7/labels", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.calls = append(f.calls, "labels")
		fail := f.failNext
		f.failNext = false
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if fail {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Resource not accessible by integration"})
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{"name": "adoption/supersede"}})
	})
	mux.HandleFunc("/repos/myorg/repo1/issues/7/comments", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.calls = append(f.calls, "comment")
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 1})
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

func (f *stallFallbackGH) record() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// stallFallbackServer wires a Server whose GHClient is the fake forge above.
func stallFallbackServer(t *testing.T, fake *stallFallbackGH) *Server {
	t.Helper()
	s := NewServer(0, covBLogger())
	deps := testDeps(t)
	deps.GHClient = ghpkg.NewClientForTest(fake.server(t).URL, "myorg", []string{"repo1"}, covBLogger())
	s.RegisterAPI(deps)
	return s
}

func stallFallbackItem() StageTrackerItem {
	return StageTrackerItem{Kind: "pr", Repo: "myorg/repo1", Number: 7, Head: "abc123", Title: "Stalled PR"}
}

func stallFallbackSpent(action stallfallback.Action) stallfallback.Stall {
	return stallfallback.Stall{
		Reason: "author-permission-missing", Class: "author-permission-missing", Head: "abc123",
		Cycles: 1, Budget: 1, Action: action, Actor: stallfallback.ActorHive,
		Outcome: "the fallback ran", Spent: true,
	}
}

// A failed label write must leave no comment behind: the comment is the one
// write a sweep retry would duplicate, and the ledger entry is only written
// once the whole fallback succeeded, so the comment has to come last
// (review of #25748 — partial failure re-posted the stall comment every
// sweep).
func TestApplyStallFallback_LabelFailurePostsNoComment(t *testing.T) {
	fake := &stallFallbackGH{failNext: true}
	s := stallFallbackServer(t, fake)

	err := s.applyStallFallback(context.Background(), stallFallbackItem(), stallfallback.Adopt, stallFallbackSpent(stallfallback.Adopt))
	if err == nil {
		t.Fatal("applyStallFallback with a failing label write must return an error")
	}
	if calls := fake.record(); len(calls) != 1 || calls[0] != "labels" {
		t.Fatalf("calls = %v, want the label write only — no comment before it", calls)
	}

	// The retry the sweep performs: labels succeed now, and exactly one
	// comment follows them.
	if err := s.applyStallFallback(context.Background(), stallFallbackItem(), stallfallback.Adopt, stallFallbackSpent(stallfallback.Adopt)); err != nil {
		t.Fatalf("applyStallFallback retry: %v", err)
	}
	calls := fake.record()
	if len(calls) != 3 || calls[0] != "labels" || calls[1] != "labels" || calls[2] != "comment" {
		t.Fatalf("calls = %v, want labels, labels (retry), comment — the comment last", calls)
	}
}

// The needs-human branch keeps the same order: the label write is idempotent,
// the escalation comment is not, so a failed label write leaves nothing to
// duplicate on the next sweep.
func TestApplyStallFallback_NeedsHumanLabelFailurePostsNoComment(t *testing.T) {
	fake := &stallFallbackGH{failNext: true}
	s := stallFallbackServer(t, fake)

	err := s.applyStallFallback(context.Background(), stallFallbackItem(), stallfallback.NeedsHuman, stallFallbackSpent(stallfallback.NeedsHuman))
	if err == nil {
		t.Fatal("applyStallFallback with a failing label write must return an error")
	}
	if calls := fake.record(); len(calls) != 1 || calls[0] != "labels" {
		t.Fatalf("calls = %v, want the label write only — no comment before it", calls)
	}

	if err := s.applyStallFallback(context.Background(), stallFallbackItem(), stallfallback.NeedsHuman, stallFallbackSpent(stallfallback.NeedsHuman)); err != nil {
		t.Fatalf("applyStallFallback retry: %v", err)
	}
	calls := fake.record()
	if len(calls) != 3 || calls[2] != "comment" {
		t.Fatalf("calls = %v, want the comment exactly once, after the label writes", calls)
	}
}
