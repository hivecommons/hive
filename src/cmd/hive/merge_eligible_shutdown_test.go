package main

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#24638: an outgoing hive that receives SIGTERM mid-pass must
// stop evaluating PRs and must not rewrite merge-eligible.json with a partial
// verdict set (which could also clobber the replacement process's file).
func TestWriteMergeEligible_StopsAndSkipsWriteWhenContextCanceledMidPass(t *testing.T) {
	origMerge, origFail := mergeEligiblePath, ciFailingPath
	dir := t.TempDir()
	mergeEligiblePath = filepath.Join(dir, "merge-eligible.json")
	ciFailingPath = filepath.Join(dir, "ci-failing.json")
	t.Cleanup(func() {
		mergeEligiblePath = origMerge
		ciFailingPath = origFail
		setMergeEligibleLaneGate(nil)
	})
	const stale = `{"stale":true}`
	for _, p := range []string{mergeEligiblePath, ciFailingPath} {
		if err := os.WriteFile(p, []byte(stale), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls atomic.Int32
	// The gate blocks until its context is done, the way a GitHub call in
	// flight at SIGTERM does; shutdown lands during the first PR's gate.
	setMergeEligibleLaneGate(func(gctx context.Context, _ string, _ int, _ string) (string, error) {
		calls.Add(1)
		cancel()
		<-gctx.Done()
		return "", gctx.Err()
	})

	green := func(number int) github.PullRequest {
		return github.PullRequest{Repo: "hive", Number: number, Author: "trusted-human", CIStatus: "success", Mergeable: github.MergeableYes, HeadSHA: "cafe"}
	}
	actionable := &github.ActionableResult{PRs: github.PRResult{Items: []github.PullRequest{green(1), green(2), green(3)}}}

	done := make(chan struct{})
	go func() {
		defer close(done)
		writeMergeEligible(ctx, actionable, github.HoldResult{}, "hivecommons", nil, false, nil, false, nil, nil, nil, discardLogger())
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("writeMergeEligible did not return promptly after its context was canceled")
	}

	if got := calls.Load(); got != 1 {
		t.Errorf("lane gate called %d times, want 1: no PR may be evaluated after the context is done", got)
	}
	for _, p := range []string{mergeEligiblePath, ciFailingPath} {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != stale {
			t.Errorf("%s rewritten after cancellation: %s", filepath.Base(p), data)
		}
	}
}

func TestRelayLaneRefusal_CanceledParentSkipsGate(t *testing.T) {
	t.Cleanup(func() { setMergeEligibleLaneGate(nil) })
	var called atomic.Bool
	setMergeEligibleLaneGate(func(context.Context, string, int, string) (string, error) {
		called.Store(true)
		return "refused", nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := relayLaneRefusal(ctx, github.PullRequest{Number: 1, HeadSHA: "cafe"}, "hivecommons/hive", discardLogger()); got != "" {
		t.Errorf("refusal = %q, want \"\" for a canceled context", got)
	}
	if called.Load() {
		t.Error("lane gate called with a canceled parent context")
	}
}

// The gate's deadline derives from the caller's ctx, so canceling the
// caller reaches a gate already in flight.
func TestRelayLaneRefusal_GateContextFollowsParent(t *testing.T) {
	t.Cleanup(func() { setMergeEligibleLaneGate(nil) })
	ctx, cancel := context.WithCancel(t.Context())
	setMergeEligibleLaneGate(func(gctx context.Context, _ string, _ int, _ string) (string, error) {
		cancel()
		select {
		case <-gctx.Done():
			return "", gctx.Err()
		case <-time.After(5 * time.Second):
			t.Error("gate context not canceled with its parent")
			return "", nil
		}
	})
	relayLaneRefusal(ctx, github.PullRequest{Number: 1}, "hivecommons/hive", discardLogger())
}

func TestBootEvalContext(t *testing.T) {
	root := t.Context()
	b := &boot{ctx: root}
	if b.evalContext() != root {
		t.Error("evalContext without evalCtx should fall back to b.ctx")
	}
	evalCtx, cancel := context.WithCancel(root)
	defer cancel()
	b.evalCtx = evalCtx
	if b.evalContext() != evalCtx {
		t.Error("evalContext should return evalCtx when set")
	}
}
