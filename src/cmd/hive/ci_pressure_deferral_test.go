package main

// Tests for #22650: with governor.ci_pressure in enforce and the published
// level busy or worse, the speculative CI producers are parked for the
// cycle; observe and a normal queue keep them running.

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/holdguard"
)

// setTestCIPressure publishes one repo's level for the test and clears the
// signal afterwards.
func setTestCIPressure(t *testing.T, level string) {
	t.Helper()
	github.SetCIPressure(map[string]github.CIPressureStatus{
		"widgets": {Level: level, Queued: 6, InProgress: 2, OldestQueuedAgeS: 720},
	})
	t.Cleanup(func() { github.SetCIPressure(nil) })
}

// ciPressureTestConfig is escalationTestConfig plus a ci_pressure mode.
func ciPressureTestConfig(mode string) *config.Config {
	cfg := escalationTestConfig()
	cfg.Governor.CIPressureSetting.Mode = mode
	return cfg
}

func TestDecideCIPressureDeferral(t *testing.T) {
	for _, tc := range []struct {
		name        string
		mode        string
		busyOrWorse bool
		wantDefer   bool
	}{
		{"enforce busy defers", config.CIPressureModeEnforce, true, true},
		{"enforce saturated defers", config.CIPressureModeEnforce, true, true},
		{"enforce normal runs", config.CIPressureModeEnforce, false, false},
		{"observe busy runs", config.CIPressureModeObserve, true, false},
		{"off busy runs", config.CIPressureModeOff, true, false},
	} {
		d := decideCIPressureDeferral(tc.mode, tc.busyOrWorse)
		if d.Defer != tc.wantDefer {
			t.Errorf("%s: defer = %v, want %v", tc.name, d.Defer, tc.wantDefer)
		}
		if tc.wantDefer && len(d.SkippedSteps) != len(ciPressureDeferredProducers) {
			t.Errorf("%s: skipped steps = %v, want all of %v", tc.name, d.SkippedSteps, ciPressureDeferredProducers)
		}
		if !tc.wantDefer && len(d.SkippedSteps) != 0 {
			t.Errorf("%s: skipped steps = %v, want none", tc.name, d.SkippedSteps)
		}
	}
}

// Every deferred producer's gate: parked in enforce with the queue busy or
// worse, running in observe and while the level is normal.
func TestCIPressureProducerSkipped_PerProducer(t *testing.T) {
	for _, producer := range ciPressureDeferredProducers {
		setTestCIPressure(t, "busy")
		if !ciPressureProducerSkipped(ciPressureTestConfig(config.CIPressureModeEnforce), producer, discardLogger()) {
			t.Errorf("%s: enforce with a busy queue must park the producer", producer)
		}
		setTestCIPressure(t, "saturated")
		if !ciPressureProducerSkipped(ciPressureTestConfig(config.CIPressureModeEnforce), producer, discardLogger()) {
			t.Errorf("%s: enforce with a saturated queue must park the producer", producer)
		}
		if ciPressureProducerSkipped(ciPressureTestConfig(config.CIPressureModeObserve), producer, discardLogger()) {
			t.Errorf("%s: observe must keep the producer running", producer)
		}
		setTestCIPressure(t, "normal")
		if ciPressureProducerSkipped(ciPressureTestConfig(config.CIPressureModeEnforce), producer, discardLogger()) {
			t.Errorf("%s: a normal queue must keep the producer running", producer)
		}
	}
	if ciPressureProducerSkipped(nil, "stale_red_base_refresh", discardLogger()) {
		t.Error("a nil config must keep the producer running")
	}
}

// The stale-red refresh is parked in enforce with the queue busy and still
// runs in observe and normal; a parked cycle does not spend the pass clock.
func TestRefreshStaleRedBehindPRs_CIPressure(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		mode      string
		level     string
		wantCalls int
	}{
		{"enforce busy parks", config.CIPressureModeEnforce, "busy", 0},
		{"observe busy runs", config.CIPressureModeObserve, "busy", 1},
		{"enforce normal runs", config.CIPressureModeEnforce, "normal", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetStaleRedRefresh(t)
			setTestCIPressure(t, tc.level)
			cfg := ciPressureTestConfig(tc.mode)
			f := &fakeStaleRedRefresher{bases: greenPytestBase("base1"), out: github.StaleRedRefreshOutcome{Updated: true, Settled: true, BehindBy: 3}}
			got := refreshStaleRedBehindPRs(context.Background(), cfg, f, actionableWith(staleRedPR(544, "head1")), nil, discardLogger(), now)
			if len(f.calls) != tc.wantCalls {
				t.Fatalf("refresh calls = %d, want %d", len(f.calls), tc.wantCalls)
			}
			if tc.wantCalls == 0 && got != nil {
				t.Fatalf("parked pass returned %v, want nil so the reaper is not told to skip", got)
			}
		})
	}
	// A parked cycle spends no pass clock: the same instant still refreshes
	// once the level drops.
	resetStaleRedRefresh(t)
	setTestCIPressure(t, "busy")
	f := &fakeStaleRedRefresher{bases: greenPytestBase("base1"), out: github.StaleRedRefreshOutcome{Updated: true, Settled: true, BehindBy: 3}}
	actionable := actionableWith(staleRedPR(544, "head1"))
	refreshStaleRedBehindPRs(context.Background(), ciPressureTestConfig(config.CIPressureModeEnforce), f, actionable, nil, discardLogger(), now)
	if len(f.calls) != 0 {
		t.Fatalf("parked pass made %d refresh calls, want 0", len(f.calls))
	}
	setTestCIPressure(t, "normal")
	refreshStaleRedBehindPRs(context.Background(), ciPressureTestConfig(config.CIPressureModeEnforce), f, actionable, nil, discardLogger(), now)
	if len(f.calls) != 1 {
		t.Fatalf("after the level dropped the same instant made %d refresh calls, want 1 (a parked cycle spends no pass clock)", len(f.calls))
	}
}

// The transient re-run is parked in enforce with the queue busy and still
// runs in observe and normal; the parked re-run stays owed so the reaper
// holds its fix kick.
func TestRerunTransientTriagedPRs_CIPressure(t *testing.T) {
	for _, tc := range []struct {
		name      string
		mode      string
		level     string
		wantCalls int
	}{
		{"enforce busy parks", config.CIPressureModeEnforce, "busy", 0},
		{"observe busy runs", config.CIPressureModeObserve, "busy", 1},
		{"enforce normal runs", config.CIPressureModeEnforce, "normal", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, _ := newTestEscalationStore(t)
			setTestCIPressure(t, tc.level)
			cfg := ciPressureTestConfig(tc.mode)
			actionable := actionableWith(transientRedPR())
			recordRedStaleness(cfg, actionable)
			rerunner := &fakeTransientRerunner{out: github.TransientCIRerunOutcome{Settled: true, RunIDs: []int64{42}}}
			got := rerunTransientTriagedPRs(context.Background(), cfg, rerunner, actionable, map[string]bool{}, nil, discardLogger())
			if len(rerunner.calls) != tc.wantCalls {
				t.Fatalf("re-run calls = %d, want %d", len(rerunner.calls), tc.wantCalls)
			}
			if tc.wantCalls == 0 {
				if got != nil {
					t.Fatalf("parked pass returned %v, want nil", got)
				}
				if !store.TransientRerunOwed("acme/widgets", 7, "abc") {
					t.Fatal("a parked re-run must stay owed so the reaper keeps holding its fix kick")
				}
			}
		})
	}
}

// The held-PR mergeability refresh is parked in enforce with the queue busy
// and still runs in observe and normal. Snapshots and lift checks are
// unaffected: only the update-branch write is withheld.
func TestMaintainHeldPRMergeability_CIPressure(t *testing.T) {
	for _, tc := range []struct {
		name        string
		mode        string
		level       string
		wantUpdates int
	}{
		{"enforce busy parks", config.CIPressureModeEnforce, "busy", 0},
		{"observe busy runs", config.CIPressureModeObserve, "busy", 1},
		{"enforce normal runs", config.CIPressureModeEnforce, "normal", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setTestCIPressure(t, tc.level)
			store := newTestHoldGuardStore(t)
			fake := &holdGuardServer{commits: map[int][]map[string]any{
				7: {ghCommit("c1", "strategist-bot", "docs: plan"), ghMergeCommit("c2", "hive-bot", "Merge branch 'main' into feature", "c1", "b1")},
			}}
			client := newHoldGuardClient(t, fake)
			cfg := ciPressureTestConfig(tc.mode)
			if !store.Snapshot("acme/widgets", 7, "c1", []holdguard.Commit{{SHA: "c1", Author: "strategist-bot"}}) {
				t.Fatal("test setup: snapshot must record")
			}
			held := heldPRsActionable(github.PullRequest{Repo: "widgets", Number: 7, HeadSHA: "c1", BaseSHA: "b1", MergeableState: "behind"})
			if got := enforceHoldGuard(context.Background(), cfg, client, client, held, discardLogger()); len(got) != 0 {
				t.Fatalf("the hold guard must not flag the held PR, got %v", got)
			}
			fake.mu.Lock()
			calls := fake.updateBranchCalls[7]
			fake.mu.Unlock()
			if calls != tc.wantUpdates {
				t.Fatalf("update-branch calls for PR 7 = %d, want %d", calls, tc.wantUpdates)
			}
		})
	}
}
