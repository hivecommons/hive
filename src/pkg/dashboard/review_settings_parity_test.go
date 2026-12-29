package dashboard

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// The newly editable review.* keys round-trip through PUT /api/config/review;
// invalid values are rejected without changing anything and an absent key
// leaves its value untouched.
func TestReviewConfigPutParityBatch5RoundTrip(t *testing.T) {
	s := covApiServer(t)
	before := s.deps.Config.Review

	for _, bad := range []map[string]any{
		{"max_redispatch": -1},
		{"max_out_of_scope_backlog_issues": -1},
		{"event_driven_mode": "sometimes"},
		{"event_debounce_s": -1},
		{"event_debounce_s": 3601},
		{"pending_ttl": "forty minutes"},
		{"post_comments": true, "pending_ttl": "soon"},
		{"self_authored_decision_policy": "maybe"},
		{"spare_ci_pending": "sometimes"},
		{"spare_ci_pending": "when_headroom_above:101"},
		{"post_comments": true, "spare_ci_pending": "when_headroom_above"},
	} {
		if rec := doPut(s, "/api/config/review", bad); rec.Code != http.StatusBadRequest {
			t.Fatalf("%v: expected 400, got %d", bad, rec.Code)
		}
	}
	if s.deps.Config.Review.PostComments != before.PostComments || s.deps.Config.Review.PendingTTL != before.PendingTTL ||
		s.deps.Config.Review.SpareCIPending != before.SpareCIPending {
		t.Fatal("a rejected PUT changed the config")
	}

	if rec := doPut(s, "/api/config/review", map[string]any{
		"post_comments":                   true,
		"event_driven_mode":               "off",
		"event_debounce_s":                120,
		"pending_ttl":                     " 30m ",
		"max_redispatch":                  5,
		"out_of_scope_backlog_disabled":   true,
		"max_out_of_scope_backlog_issues": 2,
		"max_reviews_per_head":            -1,
		"self_authored_decision_policy":   "escalate",
		"spare_ci_pending":                " When_Headroom_Above: 25.0 ",
	}); rec.Code != http.StatusOK {
		t.Fatalf("review PUT: %d — %s", rec.Code, rec.Body.String())
	}
	rc := s.deps.Config.Review
	if !rc.PostComments || rc.EventDriven == nil || *rc.EventDriven || rc.EventDebounceS != 120 || rc.PendingTTL != "30m" ||
		rc.MaxRedispatch != 5 || !rc.OutOfScopeBacklogDisabled || rc.MaxOutOfScopeBacklogIssues != 2 || rc.MaxReviewsPerHead != -1 ||
		rc.SelfAuthoredDecisionPolicy != "escalate" || rc.SpareCIPending != "when_headroom_above:25" {
		t.Fatalf("review settings not applied: %+v", rc)
	}

	// A partial PUT changes only what it carries; auto clears event_driven
	// back to unset.
	if rec := doPut(s, "/api/config/review", map[string]any{"event_driven_mode": "auto", "pending_ttl": ""}); rec.Code != http.StatusOK {
		t.Fatalf("partial PUT: %d — %s", rec.Code, rec.Body.String())
	}
	rc = s.deps.Config.Review
	if rc.EventDriven != nil || rc.PendingTTL != "" || rc.EventDebounceS != 120 || rc.MaxRedispatch != 5 || !rc.PostComments || rc.SelfAuthoredDecisionPolicy != "escalate" ||
		rc.SpareCIPending != "when_headroom_above:25" {
		t.Fatalf("partial PUT changed unrelated keys or did not reset: %+v", rc)
	}
	// always is a choice of its own: it must be stored, or the default (never)
	// would answer for it.
	if rec := doPut(s, "/api/config/review", map[string]any{"spare_ci_pending": "always", "checks_max_wait": "90m", "no_checks_wait": "5m"}); rec.Code != http.StatusOK ||
		s.deps.Config.Review.SpareCIPending != config.SpareCIPendingAlways ||
		s.deps.Config.Review.EffectiveChecksMaxWait() != 90*time.Minute || s.deps.Config.Review.EffectiveNoChecksWait() != 5*time.Minute {
		t.Fatalf("always and the waits: %d, stored %+v", rec.Code, s.deps.Config.Review)
	}
	if rec := doPut(s, "/api/config/review", map[string]any{"checks_max_wait": "soon"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("checks_max_wait soon = %d, want 400", rec.Code)
	}
	// never is the default, stored as unset.
	if rec := doPut(s, "/api/config/review", map[string]any{"spare_ci_pending": "never"}); rec.Code != http.StatusOK || s.deps.Config.Review.SpareCIPending != "" {
		t.Fatalf("spare_ci_pending never: %d, stored %q", rec.Code, s.deps.Config.Review.SpareCIPending)
	}
}

// Every review.* key this batch exposes is rendered on the Features tab with
// its YAML-key hint and a control bound to the review dirty map.
func TestReviewSettingsRenderEveryKey(t *testing.T) {
	body := extractJSFunction(t, indexHTML(t), "renderGovFeatures")
	for _, c := range []struct{ yaml, control string }{
		{"review.fan_out", `data-section="review" data-key="fan_out"`},
		{"review.max_parallel_reviews", `data-change-action="gh73"`},
		{"review.max_perspectives_per_pr", `data-change-action="gh81"`},
		{"review.combined_perspectives", `data-section="review" data-key="combined_perspectives"`},
		{"review.all_authors", `data-section="review" data-key="all_authors"`},
		{"review.fix_human_prs", `data-section="review" data-key="fix_human_prs"`},
		{"review.post_comments", `data-section="review" data-key="post_comments"`},
		{"review.acknowledge_no_findings", `data-section="review" data-key="acknowledge_no_findings"`},
		{"review.confidence_score", `data-section="review" data-key="confidence_score"`},
		{"review.priority_labels", `data-section="review" data-key="priority_labels"`},
		{"review.fixer_agent", `data-arg0="review" data-arg1="fixer_agent" data-arg-types="s,s,w"`},
		{"review.fixer_fallback_agents[]", `data-change-action="markDirtyReviewFixerFallbackAgents" data-arg-types="w"`},
		{"review.fixer_fallback_after_undeliverable", `data-arg0="review" data-arg1="fixer_fallback_after_undeliverable" data-arg-types="s,s,N"`},
		{"review.human_decision_label", `data-arg0="review" data-arg1="human_decision_label" data-arg-types="s,s,w"`},
		{"review.self_authored_decision_policy", `data-arg0="review" data-arg1="self_authored_decision_policy" data-arg-types="s,s,v"`},
		{"review.max_reviews_per_head", `data-arg0="review" data-arg1="max_reviews_per_head" data-arg-types="s,s,N"`},
		{"review.revise_verdicts_before", `data-arg0="review" data-arg1="revise_verdicts_before" data-arg-types="s,s,w"`},
		{"review.event_driven", `data-arg0="review" data-arg1="event_driven_mode" data-arg-types="s,s,v"`},
		{"review.event_debounce_s", `data-arg0="review" data-arg1="event_debounce_s" data-arg-types="s,s,N"`},
		{"review.pending_ttl", `data-arg0="review" data-arg1="pending_ttl" data-arg-types="s,s,w"`},
		{"review.spare_ci_pending", `id="rv-spare-ci-pending-mode" data-change-action="markDirtyReviewSpareCIPending"`},
		{"review.checks_max_wait", `data-arg0="review" data-arg1="checks_max_wait" data-arg-types="s,s,w"`},
		{"review.no_checks_wait", `data-arg0="review" data-arg1="no_checks_wait" data-arg-types="s,s,w"`},
		{"review.max_redispatch", `data-arg0="review" data-arg1="max_redispatch" data-arg-types="s,s,N"`},
		{"review.out_of_scope_backlog_disabled", `data-section="review" data-key="out_of_scope_backlog_disabled"`},
		{"review.max_out_of_scope_backlog_issues", `data-arg0="review" data-arg1="max_out_of_scope_backlog_issues" data-arg-types="s,s,N"`},
		{"review.recommendations.enabled", `id="rec-enabled-switch" data-action="gh82"`},
		{"review.recommendations.min_ready_to_open", `id="rec-minready-input"`},
	} {
		if !strings.Contains(body, "yamlHint('"+c.yaml+"')") {
			t.Errorf("%s has no YAML-key hint", c.yaml)
		}
		if !strings.Contains(body, c.control) {
			t.Errorf("%s has no Features control (%s)", c.yaml, c.control)
		}
	}
}

func TestReviewFixerFallbackConfigPut(t *testing.T) {
	s := covApiServer(t)
	if rec := doPut(s, "/api/config/review", map[string]any{
		"fixer_fallback_agents":              []string{" fixer ", "", "spare"},
		"fixer_fallback_after_undeliverable": 4,
	}); rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", rec.Code, rec.Body.String())
	}
	rc := s.deps.Config.Review
	if len(rc.FixerFallbackAgents) != 2 || rc.FixerFallbackAgents[0] != "fixer" || rc.FixerFallbackAgents[1] != "spare" || rc.FixerFallbackAfterUndeliverable != 4 {
		t.Fatalf("fallback settings did not round-trip: %+v", rc)
	}
	if rec := doPut(s, "/api/config/review", map[string]any{
		"fixer_fallback_agents": []string{}, "fixer_fallback_after_undeliverable": -1,
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("negative threshold: %d", rec.Code)
	}
	if len(s.deps.Config.Review.FixerFallbackAgents) != 2 {
		t.Fatal("rejected PUT mutated fallback settings")
	}
	if rec := doPut(s, "/api/config/review", map[string]any{"fixer_agent": "scanner"}); rec.Code != http.StatusOK {
		t.Fatalf("partial PUT: %d", rec.Code)
	}
	if s.deps.Config.Review.FixerFallbackAfterUndeliverable != 4 || len(s.deps.Config.Review.FixerFallbackAgents) != 2 {
		t.Fatal("partial PUT changed fallback settings")
	}
	if rec := doPut(s, "/api/config/review", map[string]any{"fixer_fallback_agents": []string{}}); rec.Code != http.StatusOK {
		t.Fatalf("clear PUT: %d", rec.Code)
	}
	if s.deps.Config.Review.EffectiveFixerFallbackAfterUndeliverable() != 0 {
		t.Fatal("empty list did not disable fallback routing")
	}
}
