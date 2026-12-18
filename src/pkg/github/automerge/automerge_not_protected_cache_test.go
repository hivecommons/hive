package automerge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	hgithub "github.com/hivecommons/hive/pkg/github"
)

// Regression test for hivecommons/hive#23224: on a ruleset-only repository,
// consecutive automerge-sweep evaluations of the same branch must make at most
// one billed GET .../protection/required_status_checks call per TTL, while a
// rules-read error is still never treated as "nothing required".
func TestAutoMergeSweepCachesBranchNotProtectedAndFailsClosedOnRulesError(t *testing.T) {
	const ttl = 15 * time.Minute
	now := time.Unix(1_800_000_000, 0)
	t.Cleanup(hgithub.ResetClassicNotProtectedCacheForTest(func() time.Time { return now }, ttl))

	var protectionCalls, rulesCalls atomic.Int32
	var rulesFailing atomic.Bool
	var onlyLintCheck atomic.Bool

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/branches/main/protection/required_status_checks":
			protectionCalls.Add(1)
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "Branch not protected"})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/rules/branches/main":
			rulesCalls.Add(1)
			if rulesFailing.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": "unavailable"})
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"type": "required_status_checks",
					"parameters": map[string]any{
						"required_status_checks": []map[string]any{
							{"context": "build"},
						},
					},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/status":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": "success", "total_count": 0})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/check-runs":
			name := "build"
			if onlyLintCheck.Load() {
				name = "lint"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count": 1,
				"check_runs": []map[string]string{
					{"name": name, "status": "completed", "conclusion": "success"},
				},
			})
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer api.Close()

	ctx := context.Background()
	c := newAutoMergeSweepClient(api.URL)

	const evaluations = 5
	for i := 0; i < evaluations; i++ {
		st, actualKnown, err := c.commitCIForPRSkipping(ctx, "acme", "widget", "main", "sha", 0, time.Time{}, nil, nil)
		if err != nil {
			t.Fatalf("evaluation %d returned error: %v", i, err)
		}
		if !st.Green || !actualKnown {
			t.Fatalf("evaluation %d = (green=%v reason=%q actualKnown=%v), want green with known ruleset policy", i, st.Green, st.Reason, actualKnown)
		}
	}
	if got := protectionCalls.Load(); got != 1 {
		t.Fatalf("required_status_checks calls across %d evaluations = %d, want 1", evaluations, got)
	}
	if got := rulesCalls.Load(); got != evaluations {
		t.Fatalf("rules calls across %d evaluations = %d, want %d", evaluations, got, evaluations)
	}

	// A rules-read error while "Branch not protected" is cached must NOT be
	// treated as "nothing required": without configured fallback the policy is
	// unknown (actualKnown=false), and with a configured fallback the missing
	// configured check still blocks instead of letting an unrelated green check
	// satisfy an empty set.
	rulesFailing.Store(true)
	if set, known := c.requiredStatusCheckContexts(ctx, "acme", "widget", "main"); known || set != nil {
		t.Fatalf("requiredStatusCheckContexts during rules error = (%v, %v), want (nil, false)", set, known)
	}
	if _, actualKnown, err := c.commitCIForPRSkipping(ctx, "acme", "widget", "main", "sha", 0, time.Time{}, nil, nil); err != nil || actualKnown {
		t.Fatalf("commitCIForPRSkipping during rules error (no config) = (actualKnown=%v err=%v), want (false, nil)", actualKnown, err)
	}

	c.SetRequiredChecks(map[string]bool{"build": true})
	onlyLintCheck.Store(true)
	st, actualKnown, err := c.commitCIForPRSkipping(ctx, "acme", "widget", "main", "sha", 0, time.Time{}, nil, nil)
	if err != nil {
		t.Fatalf("commitCIForPRSkipping during rules error (with config) returned error: %v", err)
	}
	if st.Green || actualKnown {
		t.Fatalf("rules error treated as nothing required: green=%v reason=%q actualKnown=%v, want blocked via config fallback", st.Green, st.Reason, actualKnown)
	}
	if got := protectionCalls.Load(); got != 1 {
		t.Fatalf("required_status_checks calls during rules error = %d, want 1", got)
	}

	// Still cached just inside the TTL; re-queried once after the TTL expires.
	rulesFailing.Store(false)
	onlyLintCheck.Store(false)
	c.SetRequiredChecks(nil)
	now = now.Add(ttl - time.Second)
	if green, reason, err := c.commitGreen(ctx, "acme", "widget", "main", "sha"); err != nil || !green {
		t.Fatalf("evaluation just inside TTL = (%v, %q, %v), want green", green, reason, err)
	}
	if got := protectionCalls.Load(); got != 1 {
		t.Fatalf("required_status_checks calls just inside TTL = %d, want 1", got)
	}

	now = now.Add(2 * time.Second)
	if green, reason, err := c.commitGreen(ctx, "acme", "widget", "main", "sha"); err != nil || !green {
		t.Fatalf("evaluation after TTL = (%v, %q, %v), want green", green, reason, err)
	}
	if got := protectionCalls.Load(); got != 2 {
		t.Fatalf("required_status_checks calls after TTL = %d, want 2", got)
	}
}
