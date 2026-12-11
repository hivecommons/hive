package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

type fakeDraftFirstReadier struct {
	calls   []int
	outcome string
	err     error
}

func (f *fakeDraftFirstReadier) MarkDraftFirstReady(_ context.Context, _ string, number int, _ string) (string, error) {
	f.calls = append(f.calls, number)
	return f.outcome, f.err
}

func draftFirstRow(number int, head string) github.PullRequest {
	return github.PullRequest{Repo: "acme/widget", Number: number, Draft: true, HeadSHA: head, AppAuthored: true}
}

func TestDraftFirstSweepWaitsForTheHeadToSettle(t *testing.T) {
	cfg := &config.Config{}
	tr := newDraftFirstTracker()
	f := &fakeDraftFirstReadier{outcome: github.DraftFirstReadied}
	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	settle := cfg.DraftFirstSettleDuration()
	ctx := context.Background()

	if n := runDraftFirstReady(ctx, cfg, f, tr, []github.PullRequest{draftFirstRow(7, "aaa")}, nil, t0); n != 0 || len(f.calls) != 0 {
		t.Fatalf("first sight must only start the window: readied=%d calls=%v", n, f.calls)
	}
	// A push restarts the window.
	if n := runDraftFirstReady(ctx, cfg, f, tr, []github.PullRequest{draftFirstRow(7, "bbb")}, nil, t0.Add(settle)); n != 0 || len(f.calls) != 0 {
		t.Fatalf("a moved head must restart the window: readied=%d calls=%v", n, f.calls)
	}
	if n := runDraftFirstReady(ctx, cfg, f, tr, []github.PullRequest{draftFirstRow(7, "bbb")}, nil, t0.Add(settle+time.Minute)); n != 0 {
		t.Fatalf("not settled yet, readied %d", n)
	}
	if n := runDraftFirstReady(ctx, cfg, f, tr, []github.PullRequest{draftFirstRow(7, "bbb")}, nil, t0.Add(2*settle)); n != 1 || len(f.calls) != 1 {
		t.Fatalf("a settled head must be marked ready: readied=%d calls=%v", n, f.calls)
	}
	// Once marked it is not asked about again on the same head.
	runDraftFirstReady(ctx, cfg, f, tr, []github.PullRequest{draftFirstRow(7, "bbb")}, nil, t0.Add(4*settle))
	if len(f.calls) != 1 {
		t.Fatalf("a readied PR was asked about again: %v", f.calls)
	}
}

func TestDraftFirstSweepLeavesAPersonToggledDraft(t *testing.T) {
	cfg := &config.Config{}
	tr := newDraftFirstTracker()
	f := &fakeDraftFirstReadier{outcome: github.DraftFirstPersonToggle}
	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	settle := cfg.DraftFirstSettleDuration()
	rows := []github.PullRequest{draftFirstRow(8, "aaa")}
	runDraftFirstReady(context.Background(), cfg, f, tr, rows, nil, t0)
	runDraftFirstReady(context.Background(), cfg, f, tr, rows, nil, t0.Add(settle))
	runDraftFirstReady(context.Background(), cfg, f, tr, rows, nil, t0.Add(3*settle))
	if len(f.calls) != 1 {
		t.Fatalf("a draft a person moved must be asked about once, got %v", f.calls)
	}
}

func TestDraftFirstSweepRetriesAfterAnError(t *testing.T) {
	cfg := &config.Config{}
	tr := newDraftFirstTracker()
	f := &fakeDraftFirstReadier{err: errors.New("boom")}
	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	settle := cfg.DraftFirstSettleDuration()
	rows := []github.PullRequest{draftFirstRow(9, "aaa")}
	runDraftFirstReady(context.Background(), cfg, f, tr, rows, nil, t0)
	runDraftFirstReady(context.Background(), cfg, f, tr, rows, nil, t0.Add(settle))
	runDraftFirstReady(context.Background(), cfg, f, tr, rows, nil, t0.Add(settle+time.Minute))
	if len(f.calls) != 2 {
		t.Fatalf("a failed mark must be retried on the next tick, calls %v", f.calls)
	}
}

func TestSweepDraftFirstReadyNoDraftsNoCalls(t *testing.T) {
	f := &fakeDraftFirstReadier{outcome: github.DraftFirstReadied}
	sweepDraftFirstReady(context.Background(), &config.Config{}, f, &github.ActionableResult{}, nil, time.Now())
	if len(f.calls) != 0 {
		t.Fatalf("no draft-first rows must mean no calls, got %v", f.calls)
	}
}
