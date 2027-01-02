package dashboard

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/review/autoscale"
	"github.com/hivecommons/hive/pkg/rotation"
)

func TestBuildReviewCapacity(t *testing.T) {
	now := time.Now()
	reading := func(provider string, pct int) rotation.Headroom {
		return rotation.Headroom{Provider: provider, Available: true, PctRemaining: pct, CapturedAt: time.Now()}
	}
	failedProbe := rotation.Headroom{Provider: "anthropic", PctRemaining: 0, ProbeErr: errors.New("probe failed"), ProbeErrCause: rotation.ProbeCauseProbeFailed}
	pending := func(n int, head string) review.PendingReview {
		return review.PendingReview{Repo: "o/r", Number: n, HeadSHA: head, Perspective: review.PerspectiveCorrectness}
	}
	reviewers := []string{"anthropic"}
	headroom := func(readings ...rotation.Headroom) rotation.HeadroomResponse {
		return rotation.HeadroomResponse{Providers: readings}
	}
	tests := []struct {
		name         string
		in           reviewCapacityInput
		wantPct      *float64
		wantThrottle bool
		wantReason   string
		wantTotal    int
		wantFree     int
		wantPersp    int
		wantBand     bool
	}{
		{name: "no reading is unknown and not throttled", in: reviewCapacityInput{ReviewerProviders: reviewers}, wantTotal: 5, wantFree: 5, wantPersp: 5},
		{name: "failed probe is no reading", in: reviewCapacityInput{ReviewerProviders: reviewers, Headroom: headroom(failedProbe)}, wantTotal: 5, wantFree: 5, wantPersp: 5},
		{name: "at the floor is not throttled", in: reviewCapacityInput{ReviewerProviders: reviewers, Headroom: headroom(reading("anthropic", 10))}, wantPct: ptr(10.0), wantTotal: 5, wantFree: 5, wantPersp: 5},
		{name: "below the floor throttles on the lowest reviewer provider", in: reviewCapacityInput{ReviewerProviders: []string{"anthropic", "openai"}, Headroom: headroom(reading("anthropic", 80), reading("openai", 7))}, wantPct: ptr(7.0), wantThrottle: true, wantReason: autoscale.GuardProviderHeadroom, wantTotal: 5, wantFree: 5, wantPersp: 5},
		{name: "budget latch throttles without a reading", in: reviewCapacityInput{ReviewerProviders: reviewers, BudgetExceeded: true}, wantThrottle: true, wantReason: autoscale.GuardProviderBudget, wantTotal: 5, wantFree: 5, wantPersp: 5},
		{name: "slots count distinct heads, not perspectives", in: reviewCapacityInput{ReviewerProviders: reviewers, MaxParallelReviews: 3, Pending: []review.PendingReview{pending(1, "a"), pending(1, "a"), pending(2, "b")}}, wantTotal: 3, wantFree: 1, wantPersp: 5},
		{name: "free slots never go negative", in: reviewCapacityInput{ReviewerProviders: reviewers, MaxParallelReviews: 1, Pending: []review.PendingReview{pending(1, "a"), pending(2, "b")}}, wantTotal: 1, wantFree: 0, wantPersp: 5},
		{name: "a new head of the same PR is another review", in: reviewCapacityInput{ReviewerProviders: reviewers, Pending: []review.PendingReview{pending(1, "a"), pending(1, "b")}}, wantTotal: 5, wantFree: 3, wantPersp: 5},
		{name: "expired pending heads free their slots", in: reviewCapacityInput{ReviewerProviders: reviewers, Now: now, PendingTTL: time.Minute, Pending: []review.PendingReview{{Repo: "o/r", Number: 1, HeadSHA: "a", Dispatched: now.Add(-2 * time.Minute)}}}, wantTotal: 5, wantFree: 5, wantPersp: 5},
		{name: "blocked assigned agents free their slots", in: reviewCapacityInput{ReviewerProviders: reviewers, Now: now, Pending: []review.PendingReview{{Repo: "o/r", Number: 1, HeadSHA: "a", Agent: "r1", Dispatched: now}}, AgentBlocked: func(agent string) bool { return agent == "r1" }}, wantTotal: 5, wantFree: 5, wantPersp: 5},
		{name: "configured perspectives and enabled autoscale band", in: reviewCapacityInput{ReviewerProviders: reviewers, PerspectivesPerHead: 3, Autoscale: &autoscale.Status{Enabled: true, Min: 1, Max: 5, Current: 2}}, wantTotal: 5, wantFree: 5, wantPersp: 3, wantBand: true},
		{name: "disabled autoscale is omitted", in: reviewCapacityInput{ReviewerProviders: reviewers, Autoscale: &autoscale.Status{Min: 1, Max: 5}}, wantTotal: 5, wantFree: 5, wantPersp: 5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildReviewCapacity(tt.in)
			if (got.HeadroomPct == nil) != (tt.wantPct == nil) || (tt.wantPct != nil && *got.HeadroomPct != *tt.wantPct) {
				t.Errorf("HeadroomPct = %v, want %v", got.HeadroomPct, tt.wantPct)
			}
			if got.HeadroomFloorPct != autoscale.MinProviderHeadroomPct {
				t.Errorf("HeadroomFloorPct = %v", got.HeadroomFloorPct)
			}
			if got.Throttled != tt.wantThrottle || got.ThrottleReason != tt.wantReason {
				t.Errorf("throttle = %v %q, want %v %q", got.Throttled, got.ThrottleReason, tt.wantThrottle, tt.wantReason)
			}
			if got.TotalReviewerSlots != tt.wantTotal || got.FreeReviewerSlots != tt.wantFree || got.PerspectivesPerHead != tt.wantPersp {
				t.Errorf("slots = %d/%d perspectives %d, want %d/%d %d", got.FreeReviewerSlots, got.TotalReviewerSlots, got.PerspectivesPerHead, tt.wantFree, tt.wantTotal, tt.wantPersp)
			}
			if (got.ReviewerAutoscale != nil) != tt.wantBand {
				t.Errorf("ReviewerAutoscale = %+v, want present=%v", got.ReviewerAutoscale, tt.wantBand)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

// The review lane's headroom guard must read only the providers its own
// reviewers spend; a Copilot premium-request reading (provider "github") when
// no reviewer runs on copilot, or a provider whose probe
// failed, must never stop reviews, while a genuinely exhausted reviewer
// provider still must (hivecommons/hive#25260).
func TestReviewCapacityHeadroomReadsReviewerProvidersOnly(t *testing.T) {
	now := time.Now()
	reading := func(provider string, pct int) rotation.Headroom {
		return rotation.Headroom{Provider: provider, Available: true, PctRemaining: pct, CapturedAt: now}
	}
	probeFailed := func(provider string, cause rotation.ProbeErrorCause) rotation.Headroom {
		return rotation.Headroom{Provider: provider, Available: true, PctRemaining: 0, CapturedAt: now, ProbeErr: errors.New("probe failed"), ProbeErrCause: cause}
	}
	// The live snapshot measured on hive's own hive: reviewer provider
	// anthropic at 98%, the Copilot premium-request quota (provider "github",
	// which no reviewer ran on) at 2%, and probe failures on
	// kiro (no credentials), google (probe killed) and openai (auth required).
	live := rotation.HeadroomResponse{Providers: []rotation.Headroom{
		reading("anthropic", 98),
		{Provider: "github", Available: false, PctRemaining: 2, CapturedAt: now},
		probeFailed("aws-kiro", rotation.ProbeCauseNoCredentials),
		probeFailed("google", rotation.ProbeCauseProbeFailed),
		probeFailed("openai", rotation.ProbeCauseAPIKeyLogin),
	}}
	tests := []struct {
		name         string
		in           reviewCapacityInput
		wantPct      *float64
		wantThrottle bool
		wantReason   string
	}{
		{
			name:    "a non-reviewer github reading of 2% does not throttle reviewers at 98%",
			in:      reviewCapacityInput{Headroom: live, ReviewerProviders: []string{"anthropic"}},
			wantPct: ptr(98.0),
		},
		{
			// github is the Copilot premium-request quota, an inference
			// quota: when a reviewer backend can run on copilot it belongs in
			// the set and a nearly spent plan must still throttle the lane.
			name:         "a reviewer that can run on copilot still throttles on a 2% premium quota",
			in:           reviewCapacityInput{Headroom: live, ReviewerProviders: []string{"anthropic", "github"}},
			wantPct:      ptr(2.0),
			wantThrottle: true,
			wantReason:   autoscale.GuardProviderHeadroom,
		},
		{
			name:         "a genuinely low reviewer provider still throttles",
			in:           reviewCapacityInput{Headroom: rotation.HeadroomResponse{Providers: []rotation.Headroom{reading("anthropic", 5)}}, ReviewerProviders: []string{"anthropic"}},
			wantPct:      ptr(5.0),
			wantThrottle: true,
			wantReason:   autoscale.GuardProviderHeadroom,
		},
		{
			name:    "no readable reviewer provider is unknown, not throttled",
			in:      reviewCapacityInput{Headroom: live, ReviewerProviders: []string{"openai", "aws-kiro"}},
			wantPct: nil,
		},
		{
			name:    "no reviewer provider resolved is unknown, not throttled",
			in:      reviewCapacityInput{Headroom: live},
			wantPct: nil,
		},
		{
			name:    "a probe-failed provider at 0% never throttles",
			in:      reviewCapacityInput{Headroom: live, ReviewerProviders: []string{"anthropic", "openai", "google", "aws-kiro"}},
			wantPct: ptr(98.0),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildReviewCapacity(tt.in)
			if (got.HeadroomPct == nil) != (tt.wantPct == nil) || (tt.wantPct != nil && *got.HeadroomPct != *tt.wantPct) {
				t.Fatalf("HeadroomPct = %v, want %v", got.HeadroomPct, tt.wantPct)
			}
			if got.Throttled != tt.wantThrottle || got.ThrottleReason != tt.wantReason {
				t.Fatalf("throttle = %v %q, want %v %q", got.Throttled, got.ThrottleReason, tt.wantThrottle, tt.wantReason)
			}
		})
	}
}

// fixedHeadroomReporter serves one headroom snapshot to reviewCapacityNow.
type fixedHeadroomReporter rotation.HeadroomResponse

func (f fixedHeadroomReporter) HeadroomResponse() rotation.HeadroomResponse {
	return rotation.HeadroomResponse(f)
}

// reviewCapacityConfig is a hive with one reviewer on claude and one scanner
// on copilot, so only anthropic is a reviewer provider.
func reviewCapacityConfig(t *testing.T) *config.Config {
	t.Helper()
	return &config.Config{
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{
				"reviewer": {Backend: "claude", Enabled: true},
				"scanner":  {Backend: "copilot", Enabled: true},
			},
		},
	}
}

func TestReviewerUsageProvidersFollowsReviewerBackends(t *testing.T) {
	cfg := reviewCapacityConfig(t)
	s := &Server{deps: &Dependencies{Config: cfg}}
	if got := s.reviewerUsageProviders(nil); strings.Join(got, ",") != "anthropic" {
		t.Fatalf("reviewer providers = %v, want [anthropic]", got)
	}

	// A perspective pinned to another backend spends that backend's provider
	// too, so an exhausted one throttles the lane.
	cfg.Review.PerspectiveModels = map[string]config.ReviewModelPoolEntry{
		"correctness": {Backend: "codex"},
	}
	if got := s.reviewerUsageProviders(nil); strings.Join(got, ",") != "anthropic,openai" {
		t.Fatalf("reviewer providers with a perspective pin = %v, want [anthropic openai]", got)
	}

	// The runtime route (a dashboard backend switch) wins over the saved
	// config, exactly as /api/providers/headroom groups its rows.
	cfg.Review.PerspectiveModels = nil
	routes := map[string]agentRoute{"reviewer": {Backend: "copilot"}}
	if got := s.reviewerUsageProviders(routes); strings.Join(got, ",") != "github" {
		t.Fatalf("reviewer providers with a runtime switch = %v, want [github]", got)
	}

	// A review_models pool entry on another backend is what an independent
	// review actually runs on, so its provider counts.
	routes = nil
	cfg.Agents["reviewer"] = config.AgentConfig{Backend: "claude", Enabled: true, ReviewModels: config.ReviewModelsConfig{
		Pool: []config.ReviewModelPoolEntry{{Backend: "copilot", Model: "gpt-6"}},
	}}
	if got := s.reviewerUsageProviders(routes); strings.Join(got, ",") != "anthropic,github" {
		t.Fatalf("reviewer providers with a copilot review_models pool = %v, want [anthropic github]", got)
	}
	// A pool entry that names no backend adds nothing.
	cfg.Agents["reviewer"] = config.AgentConfig{Backend: "claude", Enabled: true, ReviewModels: config.ReviewModelsConfig{
		Pool: []config.ReviewModelPoolEntry{{Model: "gpt-6"}},
	}}
	if got := s.reviewerUsageProviders(routes); strings.Join(got, ",") != "anthropic" {
		t.Fatalf("reviewer providers with a backend-less pool entry = %v, want [anthropic]", got)
	}

	// The review bot-author-model setting may pin its own backend.
	cfg.Agents["reviewer"] = config.AgentConfig{Backend: "claude", Enabled: true}
	cfg.Review.BotAuthorModel = "codex/gpt-6-luna"
	if got := s.reviewerUsageProviders(routes); strings.Join(got, ",") != "anthropic,openai" {
		t.Fatalf("reviewer providers with a bot_author_model backend = %v, want [anthropic openai]", got)
	}
	// A bare bot_author_model names no backend and adds nothing.
	cfg.Review.BotAuthorModel = "gpt-6-luna"
	if got := s.reviewerUsageProviders(routes); strings.Join(got, ",") != "anthropic" {
		t.Fatalf("reviewer providers with a bare bot_author_model = %v, want [anthropic]", got)
	}
	cfg.Review.BotAuthorModel = ""

	// A backend no provider is known for resolves to nothing: unknown
	// headroom rather than a floor of 0.
	routes = map[string]agentRoute{"reviewer": {Backend: "mystery-cli"}}
	if got := s.reviewerUsageProviders(routes); len(got) != 0 {
		t.Fatalf("reviewer providers for an unknown backend = %v, want none", got)
	}
}

// reviewCapacityServerWithHeadroom is a hive whose one reviewer runs on claude
// and whose scanner runs on copilot, serving resp as its headroom snapshot.
func reviewCapacityServerWithHeadroom(t *testing.T, resp rotation.HeadroomResponse) *Server {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
	s := NewServer(0, logger)
	deps := testDeps(t)
	deps.Config = reviewCapacityConfig(t)
	deps.HeadroomPublisher = fixedHeadroomReporter(resp)
	s.RegisterAPI(deps)
	return s
}

// A scanner on copilot spends the Copilot premium-request quota (provider
// "github"); with every reviewer on claude that quota must not hold the
// review lane's floor.
func TestReviewCapacityNowIgnoresANonReviewerCopilotQuota(t *testing.T) {
	now := time.Now()
	s := reviewCapacityServerWithHeadroom(t, rotation.HeadroomResponse{Providers: []rotation.Headroom{
		{Provider: "anthropic", Available: true, PctRemaining: 98, CapturedAt: now},
		{Provider: "github", Available: false, PctRemaining: 2, CapturedAt: now},
	}})
	got := s.reviewCapacityNow(review.DispatchState{})
	if got.Throttled || got.HeadroomPct == nil || *got.HeadroomPct != 98 {
		t.Fatalf("capacity = %+v, want anthropic 98%% and not throttled", got)
	}
	if got.FreeReviewerSlots != got.TotalReviewerSlots {
		t.Fatalf("free slots = %d/%d", got.FreeReviewerSlots, got.TotalReviewerSlots)
	}

	// The guard is not weakened: an exhausted reviewer provider still
	// throttles, even with a healthy github reading alongside it.
	s = reviewCapacityServerWithHeadroom(t, rotation.HeadroomResponse{Providers: []rotation.Headroom{
		{Provider: "anthropic", Available: true, PctRemaining: 5, CapturedAt: now},
		{Provider: "github", Available: true, PctRemaining: 90, CapturedAt: now},
	}})
	got = s.reviewCapacityNow(review.DispatchState{})
	if !got.Throttled || got.ThrottleReason != autoscale.GuardProviderHeadroom || got.HeadroomPct == nil || *got.HeadroomPct != 5 {
		t.Fatalf("capacity = %+v, want provider-headroom at 5%%", got)
	}
}

func TestReviewCapacityEndpointsAndQueueFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "review-verdicts.json")
	if err := review.WriteArtifact(path, review.Artifact{Items: []review.Aggregate{{
		Repo: "myorg/repo1", Number: 1, HeadSHA: "h1", Verdict: review.VerdictApprove,
		Confidence: review.Confidence{Score: review.ConfidenceMax},
	}}}); err != nil {
		t.Fatalf("WriteArtifact: %v", err)
	}
	s := reviewQueueTestServer(t, path)

	q := decodeReviewQueue(t, doOwnerGet(s, "/api/review/queue"))
	if q.Capacity.TotalReviewerSlots < 1 || q.Capacity.HeadroomFloorPct != autoscale.MinProviderHeadroomPct {
		t.Fatalf("queue capacity = %+v", q.Capacity)
	}
	for _, it := range q.Items {
		if want := it.Number == 1; it.RequiredReviewsSatisfied != want || it.RestackBound {
			t.Errorf("#%d satisfied=%v restack=%v, want satisfied=%v restack=false", it.Number, it.RequiredReviewsSatisfied, it.RestackBound, want)
		}
	}

	rec := doOwnerGet(s, "/api/review/capacity")
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"headroom_pct", "headroom_floor_pct", "throttled", "throttle_reason", "free_reviewer_slots", "total_reviewer_slots", "perspectives_per_head"} {
		if _, ok := raw[key]; !ok {
			t.Errorf("missing %q in %s", key, rec.Body.String())
		}
	}
	if string(raw["headroom_pct"]) != "null" {
		t.Errorf("headroom_pct = %s, want null without a reading", raw["headroom_pct"])
	}
}
