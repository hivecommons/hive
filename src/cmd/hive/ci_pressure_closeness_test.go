package main

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/cipressure"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/redmain"
)

// The publisher turns the facts one cycle already holds into the closeness
// the fix queue and push watcher rank by (#22651): approval, failing
// required checks, the queue front, fix-main, carried.
func TestPublishCIPressureCloseness(t *testing.T) {
	t.Cleanup(func() { cipressure.DefaultBook.Replace(nil) })
	actionable := &github.ActionableResult{
		PRs: github.PRResult{
			Items: []github.PullRequest{
				{
					Repo: "widget", Number: 1, HeadRef: "fix/one",
					Protection: &github.ProtectionFacts{
						ReviewDecision:        github.ReviewDecisionApproved,
						RequiredChecksKnown:   true,
						FailingRequiredChecks: []string{"unit"},
					},
				},
				{
					Repo: "widget", Number: 2, HeadRef: "fix/two",
					Mergeable:  github.MergeableYes,
					Protection: &github.ProtectionFacts{ReviewDecision: github.ReviewDecisionApproved, RequiredChecksKnown: true, RequiredChecksPassed: true},
				},
				{Repo: "api", Number: 3, HeadRef: "fix/three"},
			},
			Held: []github.PullRequest{
				{Repo: "widget", Number: 4, HeadRef: "fix/four", FailingChecks: []string{"unit", "lint"}},
			},
		},
		RedMain: map[string]*redmain.Fact{
			"acme/api": {Repo: "acme/api", FixPRs: []redmain.FixPR{{Number: 3}}},
		},
	}
	carried := func(repo string, number int) bool { return repo == "acme/widget" && number == 2 }

	publishCIPressureCloseness(actionable, "acme", carried)

	for _, tc := range []struct {
		name   string
		repo   string
		number int
		want   cipressure.Closeness
	}{
		{"approved one red", "acme/widget", 1, cipressure.Closeness{Approved: true, RedChecks: 1}},
		{"queue front", "acme/widget", 2, cipressure.Closeness{Approved: true, QueueFront: true, Carried: true}},
		{"fix main", "acme/api", 3, cipressure.Closeness{FixMain: true}},
		{"unknown required set counts every failing check", "acme/widget", 4, cipressure.Closeness{RedChecks: 2}},
	} {
		if got := cipressure.DefaultBook.Get(tc.repo, tc.number); got != tc.want {
			t.Errorf("%s: closeness %+v, want %+v", tc.name, got, tc.want)
		}
	}
	// A lookup the push watcher installs resolves the same record by branch.
	if got := cipressure.DefaultBook.ForBranch("acme/widget", "fix/one"); got != (cipressure.Closeness{Approved: true, RedChecks: 1}) {
		t.Errorf("ForBranch = %+v", got)
	}
	// A cycle with no enumeration is no evidence that a PR closed: the last
	// published snapshot stands.
	publishCIPressureCloseness(nil, "acme", carried)
	if got := cipressure.DefaultBook.Get("acme/widget", 1); got != (cipressure.Closeness{Approved: true, RedChecks: 1}) {
		t.Errorf("nil cycle must keep the last snapshot, got %+v", got)
	}
}

func TestClosenessFromPullRequestApproval(t *testing.T) {
	for _, tc := range []struct {
		name string
		pr   github.PullRequest
		want cipressure.Closeness
	}{
		{
			"changes requested is not approved",
			github.PullRequest{Protection: &github.ProtectionFacts{ReviewDecision: github.ReviewDecisionChangesRequested, RequiredChecksKnown: true}},
			cipressure.Closeness{},
		},
		{
			"no review decision is not approved",
			github.PullRequest{Protection: &github.ProtectionFacts{RequiredChecksKnown: true}},
			cipressure.Closeness{},
		},
		{
			"approved with a pending required check is no queue front",
			github.PullRequest{Mergeable: github.MergeableYes, Protection: &github.ProtectionFacts{ReviewDecision: github.ReviewDecisionApproved, RequiredChecksKnown: true}},
			cipressure.Closeness{Approved: true},
		},
	} {
		if got := closenessFromPullRequest(tc.pr, nil); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// observeCIPressure feeds the admission gate: enforce records every repo's
// level, observe and off clear it, and a repo that drops out stops gating.
func TestObserveCIPressureFeedsAdmissionGate(t *testing.T) {
	gate := &cipressure.Gate{}
	prev := ciPressureAdmissionGate
	ciPressureAdmissionGate = gate
	t.Cleanup(func() { ciPressureAdmissionGate = prev })

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := config.GovernorConfig{}.CIPressure()
	cfg.Mode = config.CIPressureModeEnforce
	cfg.Scope = config.CIPressureScopeRepo
	probe := func(_ context.Context, repo string, _ time.Time) (github.CIPressureProbe, error) {
		if repo == "b" {
			return github.CIPressureProbe{}, io.ErrUnexpectedEOF
		}
		return github.CIPressureProbe{Queued: 40}, nil
	}
	if got := observeCIPressure(context.Background(), cfg, []string{"a", "b"}, probe, time.Now(), logger); len(got) != 1 {
		t.Fatalf("a failed probe keeps no entry: %+v", got)
	}
	if !gate.Saturated("a") {
		t.Fatal("enforce must gate a saturated repo")
	}
	if gate.Saturated("b") {
		t.Fatal("a repo whose probe failed must not gate")
	}

	cfg.Mode = config.CIPressureModeObserve
	observeCIPressure(context.Background(), cfg, []string{"a"}, probe, time.Now(), logger)
	if gate.Saturated("a") {
		t.Fatal("observe must clear the enforced level")
	}

	cfg.Mode = config.CIPressureModeEnforce
	observeCIPressure(context.Background(), cfg, []string{"a"}, probe, time.Now(), logger)
	cfg.Mode = config.CIPressureModeOff
	observeCIPressure(context.Background(), cfg, []string{"a"}, probe, time.Now(), logger)
	if gate.Saturated("") || gate.Saturated("a") {
		t.Fatal("off must clear every enforced level")
	}
}
