package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/proverlap"
)

// The trial sweep is gated by the settings and skips repositories the
// comparison has no heads for. The pass itself is pkg/proverlap's, tested
// there against a real git remote; what is pinned here is that no pass runs
// where it must not.
func TestRunPROverlapTrialsGating(t *testing.T) {
	client := github.NewClientForTest("http://pr-overlap.invalid", "testorg", []string{"widget"}, nil)
	store, err := proverlap.NewStore("")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	store.SetClock(func() time.Time { return at })
	store.Observe(proverlap.Head{Repo: "testorg/widget", Number: 1, Base: "v6", SHA: "a1",
		Files: []proverlap.FileChange{{Path: "a.go", Ranges: []proverlap.LineRange{{Start: 1, End: 2}}, RangesKnown: true}}})
	empty, err := proverlap.NewStore("")
	if err != nil {
		t.Fatal(err)
	}

	var repos []string
	var gotRoot string
	var gotBudget int
	prev := prOverlapTrialPass
	prOverlapTrialPass = func(_ context.Context, merger *proverlap.TrialMerger, repo, _ string, _ []string, _ *proverlap.Store, _ proverlap.Options, budget int) (proverlap.TrialPassStats, error) {
		repos = append(repos, repo)
		gotRoot, gotBudget = merger.Root, budget
		return proverlap.TrialPassStats{}, nil
	}
	t.Cleanup(func() { prOverlapTrialPass = prev })
	logger := sweepTestLogger(&strings.Builder{})
	off := false

	// The comparison's own switch off: no pass, whatever the trial setting.
	cfg := &config.Config{}
	cfg.AutoMerge.PROverlap.Enabled = &off
	runPROverlapTrials(context.Background(), client, cfg, store, logger)
	if len(repos) != 0 {
		t.Fatalf("comparison off: passes ran for %v", repos)
	}

	// The trial switch off: no pass either.
	cfg = &config.Config{}
	cfg.AutoMerge.PROverlap.TrialMerge.Enabled = &off
	runPROverlapTrials(context.Background(), client, cfg, store, logger)
	if len(repos) != 0 {
		t.Fatalf("trial merge off: passes ran for %v", repos)
	}

	// Both on, but the store has no heads for the client's repository: the
	// repository is skipped without a pass.
	cfg = &config.Config{}
	runPROverlapTrials(context.Background(), client, cfg, empty, logger)
	if len(repos) != 0 {
		t.Fatalf("no heads: passes ran for %v", repos)
	}

	// Both on and heads recorded: exactly one pass for the repository, with
	// the configured mirror root and the default budget.
	cfg = &config.Config{}
	cfg.AutoMerge.PROverlap.TrialMerge.MirrorDir = "/tmp/pr-overlap-mirror-test"
	runPROverlapTrials(context.Background(), client, cfg, store, logger)
	if len(repos) != 1 || repos[0] != "testorg/widget" {
		t.Fatalf("passes = %v, want one for testorg/widget", repos)
	}
	if gotRoot != "/tmp/pr-overlap-mirror-test" || gotBudget != config.DefaultPROverlapTrialMergesPerPass {
		t.Fatalf("pass ran with root %q budget %d, want the configured root and the default budget", gotRoot, gotBudget)
	}
}
