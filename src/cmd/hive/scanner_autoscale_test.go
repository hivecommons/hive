package main

import (
	"context"
	"io"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/governor"
	"github.com/hivecommons/hive/pkg/review/autoscale"
)

func TestScannerDemandKeysExcludesUnworkableIssues(t *testing.T) {
	actionable := &github.ActionableResult{Issues: github.IssueResult{Items: []github.Issue{
		{Repo: "o/r", Number: 1},
		{Repo: "o/r", Number: 2, ClaimedBy: "scanner-2"},
		{Repo: "o/r", Number: 3, IsTracker: true},
		{Repo: "o/r", Number: 4, Labels: []string{"hold"}},
		{Repo: "o/r", Number: 5, Labels: []string{"needs-human"}},
		{Repo: "o/r", Number: 6, Lane: "reviewer"},
		{Repo: "o/r", Number: 7, Lane: "scanner"},
		{Repo: "linear", ExternalID: "LIN-9", SourceType: "linear"},
	}}}
	got, covered := scannerDemandKeys(actionable, "scanner", false, 0, time.Time{})
	want := []string{"o/r#1", "o/r#7", "linear:LIN-9"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("demand keys = %v, want %v", got, want)
	}
	if covered != 0 {
		t.Fatalf("covered by PRs = %d, want 0", covered)
	}
}

// TestScannerDemandKeysExcludesPREvidence mixes every PR-evidence shape the
// dispatcher suppresses with the other exclusions and genuine work, and checks
// both the demand count and the oldest-wait age (hivecommons/hive#21427).
func TestScannerDemandKeysExcludesPREvidence(t *testing.T) {
	actionable := &github.ActionableResult{Issues: github.IssueResult{Items: []github.Issue{
		{Repo: "o/r", Number: 1}, // genuine
		{Repo: "o/r", Number: 2, LinkedPRs: []github.IssueLinkedPR{{Number: 20, State: "open"}}}, // covered
		{Repo: "o/r", Number: 3, ClaimContext: &github.IssueClaimContext{}},                      // covered
		{Repo: "o/r", Number: 4, Labels: []string{github.CoveredByPRLabel}},                      // covered
		{Repo: "o/r", Number: 5, Labels: []string{github.LikelyDoneLabel}},                       // covered
		{Repo: "o/r", Number: 6, ClaimedBy: "scanner-2"},                                         // claimed
		{Repo: "o/r", Number: 7, Labels: []string{"hold"}},                                       // held
		{Repo: "o/r", Number: 8, IsTracker: true},                                                // tracker
		{Repo: "o/r", Number: 9, Lane: "reviewer"},                                               // other lane
		{Repo: "o/r", Number: 10},                                                                // genuine
	}}}
	keys, covered := scannerDemandKeys(actionable, "scanner", false, 0, time.Time{})
	want := []string{"o/r#1", "o/r#10"}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("demand keys = %v, want %v", keys, want)
	}
	if covered != 4 {
		t.Fatalf("covered by PRs = %d, want 4", covered)
	}

	// The controller ages the demand keys: with only the two genuine issues
	// waiting, backlog is 2 and the oldest wait is the qualifying issue's age.
	ctrl := autoscale.NewLane(scannerTestBand(5), autoscale.Lane{Name: "scanner"}, "scanner")
	t0 := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	rs := []autoscale.Reviewer{{Name: "scanner", Index: 1}}
	ctrl.Observe(autoscale.Observation{Now: t0, Reviewers: rs, WaitingKeys: keys, ExcludedPREvidence: covered, ProviderHeadroomPct: -1})
	d := ctrl.Observe(autoscale.Observation{Now: t0.Add(3 * time.Minute), Reviewers: rs, WaitingKeys: keys, ExcludedPREvidence: covered, ProviderHeadroomPct: -1})

	st := ctrl.Status()
	if st.Backlog != 2 {
		t.Fatalf("backlog = %d, want 2", st.Backlog)
	}
	if st.OldestWait != "3m0s" {
		t.Fatalf("oldest wait = %q, want 3m0s", st.OldestWait)
	}
	if d.Reason != "backlog=2 oldest=3m0s (4 covered by PRs)" {
		t.Fatalf("reason = %q, want the covered-by-PR count named", d.Reason)
	}
}

// TestScannerDemand21334Shape reproduces the live report: 13 candidates, 7 of
// them already covered by open PRs. The demand signal must be 6, which keeps a
// three-scanner lane at hold instead of climbing to max on phantom backlog.
func TestScannerDemand21334Shape(t *testing.T) {
	items := make([]github.Issue, 0, 13)
	for n := 1; n <= 7; n++ {
		items = append(items, github.Issue{Repo: "o/r", Number: n, LinkedPRs: []github.IssueLinkedPR{{Number: 100 + n, State: "open"}}})
	}
	for n := 8; n <= 13; n++ {
		items = append(items, github.Issue{Repo: "o/r", Number: n})
	}
	keys, covered := scannerDemandKeys(&github.ActionableResult{Issues: github.IssueResult{Items: items}}, "scanner", false, 0, time.Time{})
	if len(keys) != 6 {
		t.Fatalf("demand = %d keys, want 6", len(keys))
	}
	if covered != 7 {
		t.Fatalf("covered by PRs = %d, want 7", covered)
	}

	t0 := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	rs := []autoscale.Reviewer{{Name: "scanner", Index: 1}, {Name: "scanner-2", Index: 2}, {Name: "scanner-3", Index: 3}}
	ctrl := autoscale.NewLane(scannerTestBand(5), autoscale.Lane{Name: "scanner"}, "scanner")
	var d autoscale.Decision
	for i := 0; i < 3; i++ {
		d = ctrl.Observe(autoscale.Observation{Now: t0.Add(time.Duration(i) * time.Minute), Reviewers: rs, WaitingKeys: keys, ExcludedPREvidence: covered, ProviderHeadroomPct: -1})
	}
	if d.Action != autoscale.ActionHold {
		t.Fatalf("action with 3 scanners = %s (%s), want hold", d.Action, d.Reason)
	}
	if d.To == 5 {
		t.Fatalf("lane climbed to max on phantom backlog: %+v", d)
	}
}

// TestReviewerLaneReasonUnchanged guards the shared controller: the reviewer
// lane never sets ExcludedPREvidence, so its old reason/log shape must survive.
func TestReviewerLaneReasonUnchanged(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	rs := []autoscale.Reviewer{{Name: "reviewer", Index: 1}}
	ctrl := autoscale.NewLane(config.ReviewerAutoscaleConfig{
		Enabled: true, Min: 1, Max: 4, TargetBacklogPerReviewer: 2,
		ScaleUpCycles: 2, ScaleDownCycles: 3, Cooldown: "5m",
	}, autoscale.Lane{Name: "reviewer"}, "reviewer")
	var d autoscale.Decision
	for i := 0; i < 2; i++ {
		d = ctrl.Observe(autoscale.Observation{
			Now: t0.Add(time.Duration(i) * time.Minute), Reviewers: rs,
			WaitingKeys:         []string{"o/r#a@sha", "o/r#b@sha", "o/r#c@sha"},
			ProviderHeadroomPct: -1,
		})
	}
	if got, want := d.String(), "reviewer autoscale: 1→2 reason=backlog=3 oldest=1m0s"; got != want {
		t.Fatalf("reviewer decision = %q, want %q", got, want)
	}
}

func scannerTestBand(max int) config.ScannerAutoscaleConfig {
	return config.ScannerAutoscaleConfig{
		Enabled:                 true,
		Min:                     1,
		Max:                     max,
		TargetBacklogPerScanner: 2,
		ScaleUpCycles:           2,
		ScaleDownCycles:         5,
		Cooldown:                "5m",
	}
}

func TestScannerDemandKeysNil(t *testing.T) {
	got, covered := scannerDemandKeys(nil, "", false, 0, time.Time{})
	if got != nil || covered != 0 {
		t.Fatalf("nil actionable = %v, %d; want nil, 0", got, covered)
	}
}

// TestScannerDemandKeysExcludesFiledForHelpScanner verifies that issues
// carrying a filed-for-help marker for any replica of the scanner lane's base
// agent are excluded from scannerDemandKeys until
// project.filed_for_help_release_after releases them, while issues filed for
// help by other agents still count, and that RunScanner sizes the pool from
// N-K rather than N (hivecommons/hive#23543).
func TestScannerDemandKeysExcludesFiledForHelpScanner(t *testing.T) {
	now := time.Date(2026, 12, 13, 10, 30, 0, 0, time.UTC)
	created := now.Add(-48 * time.Hour)
	items := []github.Issue{
		{Repo: "o/r", Number: 1},
		{Repo: "o/r", Number: 2, Body: "finding\n\n" + github.FiledForHelpMarker("scanner"), CreatedAt: created},
		{Repo: "o/r", Number: 3, Body: github.FiledForHelpMarker("scanner-2"), CreatedAt: created},
		{Repo: "o/r", Number: 4, Body: github.FiledForHelpMarker("scanner-3"), CreatedAt: created},
		{Repo: "o/r", Number: 5, Body: github.FiledForHelpMarker("sec-check"), CreatedAt: created},
		{Repo: "o/r", Number: 6},
	}
	actionable := &github.ActionableResult{Issues: github.IssueResult{Items: items}}

	keys, _ := scannerDemandKeys(actionable, "scanner", false, 0, now)
	if want := []string{"o/r#1", "o/r#5", "o/r#6"}; !reflect.DeepEqual(keys, want) {
		t.Fatalf("demand keys = %v, want %v (N-K = 6-3)", keys, want)
	}

	// Released after 24h: the 48h-old issues count again.
	if keys, _ := scannerDemandKeys(actionable, "scanner", false, 24*time.Hour, now); len(keys) != len(items) {
		t.Fatalf("released demand = %v, want all %d issues", keys, len(items))
	}
	// Not yet released after 72h: still refused.
	if keys, _ := scannerDemandKeys(actionable, "scanner", false, 72*time.Hour, now); len(keys) != 3 {
		t.Fatalf("unreleased demand = %v, want 3 issues", keys)
	}
	// Binding off: no marker refuses anyone.
	if keys, _ := scannerDemandKeys(actionable, "scanner", true, 0, now); len(keys) != len(items) {
		t.Fatalf("binding-off demand = %v, want all %d issues", keys, len(items))
	}

	// RunScanner sizes the pool from N-K=2 (within TargetBacklogPerScanner=2
	// for 1 scanner, so it holds at 1) when no release duration is set, and
	// scales up once filed_for_help_release_after releases those issues.
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	poolItems := append([]github.Issue(nil), items...)
	poolItems[4] = github.Issue{Repo: "o/r", Number: 5, Body: github.FiledForHelpMarker("scanner"), CreatedAt: created}
	poolActionable := &github.ActionableResult{Issues: github.IssueResult{Items: poolItems}}

	cfg := &config.Config{}
	cfg.Agents = map[string]config.AgentConfig{
		"scanner": {Role: "scanner", Enabled: true},
	}
	cfg.Scanner.Autoscale = scannerTestBand(3)
	rt := &scannerAutoscaleRuntime{lane: autoscale.Lane{Name: "scanner"}}
	for i := 0; i < 2; i++ {
		rt.RunScanner(context.Background(), cfg, poolActionable, nil, nil, logger, now.Add(time.Duration(i)*time.Minute))
	}
	if got := rt.Status().Backlog; got != 2 {
		t.Fatalf("unreleased RunScanner backlog = %d, want 2 (N-K = 6-4)", got)
	}
	if cfg.ScannerAutoscaleActive != 1 {
		t.Fatalf("unreleased ScannerAutoscaleActive = %d, want 1", cfg.ScannerAutoscaleActive)
	}

	cfg.Project.FiledForHelpReleaseAfter = "24h"
	for i := 2; i < 4; i++ {
		rt.RunScanner(context.Background(), cfg, poolActionable, nil, nil, logger, now.Add(time.Duration(i)*time.Minute))
	}
	if got := rt.Status().Backlog; got != 6 {
		t.Fatalf("released RunScanner backlog = %d, want 6", got)
	}
	if cfg.ScannerAutoscaleActive != 2 {
		t.Fatalf("released ScannerAutoscaleActive = %d, want 2", cfg.ScannerAutoscaleActive)
	}
}

func TestScannerAutoscaleBoostSelection(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := &config.Config{}
	cfg.Agents = map[string]config.AgentConfig{
		"scanner": {Role: "scanner", Enabled: true},
		"fixer":   {Role: "fixer", Enabled: true},
	}
	for _, tc := range []struct {
		name     string
		selector string
		want     int
	}{
		{"selected", "scanner", 2},
		{"not selected", "fixer", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gov := governor.New(cfg.Governor, cfg.Agents, logger)
			if _, err := gov.StartBoost(time.Hour, []string{tc.selector}, true, "tester"); err != nil {
				t.Fatal(err)
			}
			runtime := &scannerAutoscaleRuntime{lane: autoscale.Lane{Name: "scanner"}}
			active, target := 0, 0
			obs := autoscale.Observation{
				Now:                 time.Now(),
				Reviewers:           []autoscale.Reviewer{{Name: "scanner", Index: 1}},
				ProviderHeadroomPct: -1,
			}
			runtime.apply(context.Background(), cfg, scannerTestBand(3), "scanner", true, obs, &active,
				func(n int) error { target = n; return nil }, nil, gov, logger)
			if target != tc.want {
				t.Fatalf("setActive target = %d, want %d", target, tc.want)
			}
		})
	}
}
