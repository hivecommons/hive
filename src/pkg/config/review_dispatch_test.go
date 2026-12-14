package config

import (
	"strings"
	"testing"
	"time"
)

func TestReviewEventDrivenEnabled(t *testing.T) {
	on, off := true, false
	tests := []struct {
		name     string
		cfg      ReviewConfig
		webhooks bool
		want     bool
	}{
		{"unset follows webhooks on", ReviewConfig{RequireApproval: true, FanOut: true}, true, true},
		{"unset follows webhooks off", ReviewConfig{RequireApproval: true, FanOut: true}, false, false},
		{"explicit off wins", ReviewConfig{RequireApproval: true, FanOut: true, EventDriven: &off}, true, false},
		{"explicit on without webhooks", ReviewConfig{RequireApproval: true, FanOut: true, EventDriven: &on}, false, true},
		{"swarm off: no approval gate", ReviewConfig{FanOut: true, EventDriven: &on}, true, false},
		// require_approval implies fan-out (ADR-0029): this is no longer the
		// "swarm off" combination, so event-driven follows the explicit on.
		{"enforcing implies fan-out", ReviewConfig{RequireApproval: true, EventDriven: &on}, true, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.ReviewEventDrivenEnabled(tc.webhooks); got != tc.want {
				t.Fatalf("ReviewEventDrivenEnabled(%v) = %v, want %v", tc.webhooks, got, tc.want)
			}
		})
	}
}

func TestReviewEventDebounce(t *testing.T) {
	tests := []struct {
		s    int
		want time.Duration
	}{
		{0, DefaultReviewEventDebounceS * time.Second},
		{-5, DefaultReviewEventDebounceS * time.Second},
		{30, 30 * time.Second},
	}
	for _, tc := range tests {
		if got := (ReviewConfig{EventDebounceS: tc.s}).ReviewEventDebounce(); got != tc.want {
			t.Fatalf("ReviewEventDebounce(%d) = %v, want %v", tc.s, got, tc.want)
		}
	}
}

func TestValidateReviewEventDispatch(t *testing.T) {
	tests := []struct {
		s       int
		wantErr bool
	}{
		{0, false},
		{90, false},
		{MaxReviewEventDebounceS, false},
		{-1, true},
		{MaxReviewEventDebounceS + 1, true},
	}
	for _, tc := range tests {
		err := (ReviewConfig{EventDebounceS: tc.s}).ValidateReviewEventDispatch()
		if (err != nil) != tc.wantErr {
			t.Fatalf("ValidateReviewEventDispatch(%d) err = %v, wantErr %v", tc.s, err, tc.wantErr)
		}
		if err != nil && !strings.Contains(err.Error(), "event_debounce_s") {
			t.Fatalf("error does not name the key: %v", err)
		}
	}
}

func TestPendingReviewTTL(t *testing.T) {
	cases := []struct {
		raw  string
		want time.Duration
	}{
		{"", DefaultPendingReviewTTL},
		{"0", DefaultPendingReviewTTL},
		{"garbage", DefaultPendingReviewTTL},
		{"20m", 20 * time.Minute},
		{" 2h ", 2 * time.Hour},
		{"-1s", -time.Second},
	}

	for _, tc := range cases {
		if got := (ReviewConfig{PendingTTL: tc.raw}).PendingReviewTTL(); got != tc.want {
			t.Fatalf("PendingReviewTTL(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
	if err := (ReviewConfig{PendingTTL: "garbage"}).ValidatePendingReviewTTL(); err == nil {
		t.Fatal("ValidatePendingReviewTTL accepted a non-duration")
	}
	if err := (ReviewConfig{PendingTTL: "45m"}).ValidatePendingReviewTTL(); err != nil {
		t.Fatalf("ValidatePendingReviewTTL rejected 45m: %v", err)
	}
	if got := (ReviewConfig{}).EffectiveMaxRedispatch(); got != DefaultMaxRedispatch {
		t.Fatalf("EffectiveMaxRedispatch() = %d, want %d", got, DefaultMaxRedispatch)
	}

	if got := (ReviewConfig{MaxRedispatch: 5}).EffectiveMaxRedispatch(); got != 5 {
		t.Fatalf("EffectiveMaxRedispatch(5) = %d", got)
	}
}

// review.pending_fix_ttl reaches the planner's PendingFixTTL; before
// hivecommons/hive#14643 the 2h default could only be changed in code.
func TestPendingReviewFixTTL(t *testing.T) {
	cases := []struct {
		raw  string
		want time.Duration
	}{
		{"", DefaultPendingFixTTL},
		{"0", DefaultPendingFixTTL},
		{"garbage", DefaultPendingFixTTL},
		{"30m", 30 * time.Minute},
		{" 6h ", 6 * time.Hour},
		{"-1s", -time.Second},
	}
	for _, tc := range cases {
		if got := (ReviewConfig{PendingFixTTL: tc.raw}).PendingReviewFixTTL(); got != tc.want {
			t.Fatalf("PendingReviewFixTTL(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
	if DefaultPendingFixTTL != 2*time.Hour {
		t.Fatalf("DefaultPendingFixTTL = %v, want 2h (review.DefaultPendingFixTTL)", DefaultPendingFixTTL)
	}
	err := (ReviewConfig{PendingFixTTL: "soon"}).ValidatePendingFixTTL()
	if err == nil || !strings.Contains(err.Error(), "pending_fix_ttl") {
		t.Fatalf("ValidatePendingFixTTL(soon) = %v, want an error naming pending_fix_ttl", err)
	}
	for _, ok := range []string{"", "2h", "-1s"} {
		if err := (ReviewConfig{PendingFixTTL: ok}).ValidatePendingFixTTL(); err != nil {
			t.Fatalf("ValidatePendingFixTTL(%q) rejected: %v", ok, err)
		}
	}
	// Config.Validate rejects it too, so a typo fails at load instead of
	// silently running on the default.
	cfg := validatableConfig(nil)
	cfg.Review.PendingFixTTL = "soon"
	if err := cfg.ValidateWithOptions(ValidateOptions{}); err == nil || !strings.Contains(err.Error(), "pending_fix_ttl") {
		t.Fatalf("Config.Validate() = %v, want a pending_fix_ttl error", err)
	}
}

func TestEffectiveSelfAuthoredDecisionPolicy(t *testing.T) {
	if got := (ReviewConfig{}).EffectiveSelfAuthoredDecisionPolicy(); got != ReviewSelfAuthoredDecisionResolve {
		t.Fatalf("unset policy = %q, want resolve", got)
	}
	if got := (ReviewConfig{SelfAuthoredDecisionPolicy: "escalate"}).EffectiveSelfAuthoredDecisionPolicy(); got != ReviewSelfAuthoredDecisionEscalate {
		t.Fatalf("escalate policy = %q", got)
	}
	if got := (ReviewConfig{SelfAuthoredDecisionPolicy: "unknown"}).EffectiveSelfAuthoredDecisionPolicy(); got != ReviewSelfAuthoredDecisionResolve {
		t.Fatalf("unknown policy = %q, want resolve", got)
	}
}

func TestReviewBotAuthorRouteConfig(t *testing.T) {
	var r ReviewConfig
	if got := r.EffectiveBotAuthors(); len(got) != len(DefaultReviewBotAuthors) || got[0] != "dependabot[bot]" || got[len(got)-1] != "*[bot]" {
		t.Fatalf("default bot_authors = %v", got)
	}
	if got := r.EffectiveBotAuthorFullReviewPaths(); len(got) != len(DefaultReviewBotAuthorFullReviewPaths) || got[0] != ".github/workflows/**" {
		t.Fatalf("default full-review paths = %v", got)
	}
	r.BotAuthors = []string{" dependabot[bot] ", ""}
	r.BotAuthorFullReviewPaths = []string{}
	if got := r.EffectiveBotAuthors(); len(got) != 1 || got[0] != "dependabot[bot]" {
		t.Fatalf("explicit bot_authors = %v", got)
	}
	if got := r.EffectiveBotAuthorFullReviewPaths(); len(got) != 0 {
		t.Fatalf("explicit empty full-review paths = %v, want none (no exceptions)", got)
	}
	for in, want := range map[string][2]string{"": {"", ""}, "gpt-6-luna": {"", "gpt-6-luna"}, " copilot/gemini-flash-3-5 ": {"copilot", "gemini-flash-3-5"}} {
		b, m := (ReviewConfig{BotAuthorModel: in}).BotAuthorModelRef()
		if b != want[0] || m != want[1] {
			t.Fatalf("bot_author_model %q -> %q/%q, want %q/%q", in, b, m, want[0], want[1])
		}
	}
}

func TestReviewDeltaRereviewConfig(t *testing.T) {
	off := false
	if !(ReviewConfig{}).DeltaRereviewEnabled() {
		t.Fatal("delta_rereview unset should be on")
	}
	if (ReviewConfig{DeltaRereview: &off}).DeltaRereviewEnabled() {
		t.Fatal("delta_rereview: false still on")
	}
	for in, want := range map[int]int{0: DefaultReviewDeltaTrivialLines, 5: 5, -1: 0} {
		if got := (ReviewConfig{DeltaTrivialLines: in}).EffectiveDeltaTrivialLines(); got != want {
			t.Fatalf("delta_trivial_lines %d -> %d, want %d", in, got, want)
		}
	}
	for in, want := range map[string]time.Duration{"": DefaultReviewDeltaMaxAge, "24h": 24 * time.Hour, "garbage": DefaultReviewDeltaMaxAge, "-1h": DefaultReviewDeltaMaxAge} {
		if got := (ReviewConfig{DeltaMaxAge: in}).EffectiveDeltaMaxAge(); got != want {
			t.Fatalf("delta_max_age %q -> %s, want %s", in, got, want)
		}
	}
	if err := (ReviewConfig{DeltaMaxAge: "garbage"}).ValidateDeltaMaxAge(); err == nil {
		t.Fatal("ValidateDeltaMaxAge accepted a non-duration")
	}
	if err := (ReviewConfig{DeltaMaxAge: "36h"}).ValidateDeltaMaxAge(); err != nil {
		t.Fatalf("ValidateDeltaMaxAge rejected 36h: %v", err)
	}
	if err := (ReviewConfig{}).ValidateDeltaMaxAge(); err != nil {
		t.Fatalf("ValidateDeltaMaxAge rejected unset: %v", err)
	}
}

func TestReviewFixerFallbackConfig(t *testing.T) {
	r := ReviewConfig{FixerFallbackAfterUndeliverable: 2}
	if r.EffectiveFixerFallbackAfterUndeliverable() != 0 {
		t.Fatal("threshold alone enabled fallback routing")
	}
	r.FixerFallbackAgents = []string{" ", " fixer "}
	if got := r.EffectiveFixerFallbackAgents(); len(got) != 1 || got[0] != "fixer" {
		t.Fatalf("fallback names = %v", got)
	}
	if r.EffectiveFixerFallbackAfterUndeliverable() != 2 {
		t.Fatal("explicit threshold was not used")
	}
	r.FixerFallbackAfterUndeliverable = 0
	if r.EffectiveFixerFallbackAfterUndeliverable() != 3 {
		t.Fatal("opted-in default must be three refusals")
	}
	r.FixerFallbackAfterUndeliverable = -1
	if r.ValidateFixerFallback() == nil {
		t.Fatal("negative threshold accepted")
	}
}
