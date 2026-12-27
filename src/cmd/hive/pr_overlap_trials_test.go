package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"syscall"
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

// A pass the host cannot fork git for stops the sweep (the next repository
// would fail the same way) and logs one WARN per episode, INFO after, so a
// stretch of process exhaustion is not a WARN per repository per pass
// (hivecommons/hive#27260). A pass that gets past it ends the episode.
func TestRunPROverlapTrialsProcessStartFailure(t *testing.T) {
	client := github.NewClientForTest("http://pr-overlap.invalid", "testorg", []string{"widget", "gadget"}, nil)
	store, err := proverlap.NewStore("")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	store.SetClock(func() time.Time { return at })
	for _, name := range []string{"widget", "gadget"} {
		store.Observe(proverlap.Head{Repo: "testorg/" + name, Number: 1, Base: "v6", SHA: "a1",
			Files: []proverlap.FileChange{{Path: "a.go", Ranges: []proverlap.LineRange{{Start: 1, End: 2}}, RangesKnown: true}}})
	}

	starved := true
	var repos []string
	prev := prOverlapTrialPass
	prOverlapTrialPass = func(_ context.Context, _ *proverlap.TrialMerger, repo, _ string, _ []string, _ *proverlap.Store, _ proverlap.Options, _ int) (proverlap.TrialPassStats, error) {
		repos = append(repos, repo)
		if starved {
			return proverlap.TrialPassStats{}, fmt.Errorf("trial merge: mirror init failed: %w",
				&os.PathError{Op: "fork/exec", Path: "/usr/bin/git", Err: syscall.EAGAIN})
		}
		return proverlap.TrialPassStats{}, nil
	}
	t.Cleanup(func() { prOverlapTrialPass = prev; prOverlapTrialsStarved.Store(false) })
	prOverlapTrialsStarved.Store(false)
	cfg := &config.Config{}

	var first strings.Builder
	runPROverlapTrials(context.Background(), client, cfg, store, sweepTestLogger(&first))
	if len(repos) != 1 {
		t.Fatalf("passes = %v, want the sweep to stop after the first process-start failure", repos)
	}
	if !strings.Contains(first.String(), "level=WARN") || strings.Contains(first.String(), "pass failed") {
		t.Fatalf("first starved pass logged %q, want one WARN naming the host and no per-repository pass failure", first.String())
	}

	var second strings.Builder
	runPROverlapTrials(context.Background(), client, cfg, store, sweepTestLogger(&second))
	if strings.Contains(second.String(), "level=WARN") || !strings.Contains(second.String(), "level=INFO") {
		t.Fatalf("repeat starved pass logged %q, want INFO only", second.String())
	}

	starved, repos = false, nil
	runPROverlapTrials(context.Background(), client, cfg, store, sweepTestLogger(nil))
	if len(repos) != 2 || prOverlapTrialsStarved.Load() {
		t.Fatalf("recovered pass: passes = %v starved = %v, want both repositories and the episode ended", repos, prOverlapTrialsStarved.Load())
	}

	starved = true
	var again strings.Builder
	runPROverlapTrials(context.Background(), client, cfg, store, sweepTestLogger(&again))
	if !strings.Contains(again.String(), "level=WARN") {
		t.Fatalf("new episode logged %q, want a fresh WARN", again.String())
	}
}
