package automerge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
)

const (
	laneGuardTestPoll = time.Millisecond
	laneGuardTestHold = 50 * time.Millisecond
	laneGuardTestWait = 10 * time.Second
)

func holdWidgetGuard(t *testing.T, c *Engine) func() {
	t.Helper()
	_, release, err := hgithub.AcquireDestinationMerge(context.Background(), destinationDirectory(c), "acme/widget", "main")
	if err != nil {
		t.Fatal(err)
	}
	return release
}

// A lane pass that meets the guard another lane holds for a moment evaluates
// the pull request once the guard is free (hivecommons/hive#28017). It used
// to answer base-refresh:merge-guard and drop it until the next pass.
func TestLanePassWaitsForABusyDestinationGuard(t *testing.T) {
	const skipped = basePreparationPrefix + "merge-guard"
	pass := func(t *testing.T, c *Engine) string {
		t.Helper()
		var logs bytes.Buffer
		c.logger = slog.New(slog.NewTextHandler(&logs, nil))
		c.preparationOwnerLeasePoll = laneGuardTestPoll
		targets := SweepTargets{}
		targets.add("acme/widget", 2) // not the refresh owner, which waits anyway
		if _, err := c.SweepSelfAuthoredAutoMerges(context.Background(), AutoMergeSweepOptions{Targets: targets}); err != nil {
			t.Fatal(err)
		}
		return logs.String()
	}
	t.Run("guard freed within the wait", func(t *testing.T) {
		_, c := readyOwnerFixture(t)
		c.laneGuardWait, c.laneGuardPassWait = laneGuardTestWait, laneGuardTestWait
		time.AfterFunc(laneGuardTestHold, holdWidgetGuard(t, c))
		if logs := pass(t, c); strings.Contains(logs, skipped) {
			t.Fatalf("the pass lost the pull request to a guard held for a moment: %s", logs)
		}
	})
	t.Run("guard held past the wait", func(t *testing.T) {
		api, c := readyOwnerFixture(t)
		c.laneGuardWait, c.laneGuardPassWait = laneGuardTestHold, laneGuardTestHold
		defer holdWidgetGuard(t, c)()
		if logs := pass(t, c); !strings.Contains(logs, skipped) {
			t.Fatalf("a guard that stayed busy was not reported: %s", logs)
		}
		api.mu.Lock()
		defer api.mu.Unlock()
		if api.merges[2] != 0 || api.updates[2] != 0 {
			t.Fatalf("mutated without the guard: merges=%v updates=%v", api.merges, api.updates)
		}
	})
}

// Every lane pass carries the budget, not only the self-authored one.
func TestEveryLanePassCarriesTheGuardBudget(t *testing.T) {
	src := f3ReadPackage(t, ".")
	for _, name := range []string{"SweepQueuedAutoMerges", "SweepSelfAuthoredAutoMerges", "SweepTrustedAuthorAutoMerges", "SweepContributorLaneAutoMerges"} {
		if !strings.Contains(f3FuncBody(t, src, "func (c *Engine) "+name+"(", name), "ctx = c.withLaneGuardBudget(ctx)") {
			t.Errorf("%s does not wait for a busy destination guard", name)
		}
	}
}

// Nothing read before the wait admits the pull request: it is read again
// under the guard, so a head pushed meanwhile is the one evaluated and a
// retargeted pull request is refused.
func TestLaneGuardWaitKeepsNoStaleEvidence(t *testing.T) {
	for _, retargeted := range []bool{false, true} {
		var waited atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			pr := preparationPR(2, "main", "head2")
			if waited.Load() {
				pr.Head.SHA = gh.Ptr("pushed-during-the-wait")
				if retargeted {
					pr.Base.Ref = gh.Ptr("release")
				}
			}
			_ = json.NewEncoder(w).Encode(pr)
		}))
		c := preparationEngine(srv.URL, NewBasePreparationStore(filepath.Join(t.TempDir(), "preparation")))
		c.laneGuardWait, c.laneGuardPassWait, c.preparationOwnerLeasePoll = laneGuardTestWait, laneGuardTestWait, laneGuardTestPoll
		release := holdWidgetGuard(t, c)
		time.AfterFunc(laneGuardTestHold, func() {
			waited.Store(true)
			release()
		})
		pr, _, unlock, err := c.guardedPR(c.withLaneGuardBudget(context.Background()), "acme", "widget", 2)
		if unlock != nil {
			unlock()
		}
		srv.Close()
		if retargeted {
			if err == nil || !strings.Contains(err.Error(), "destination changed") {
				t.Fatalf("a pull request retargeted during the wait was admitted: %v", err)
			}
			continue
		}
		if err != nil || pr.GetHead().GetSHA() != "pushed-during-the-wait" {
			t.Fatalf("evaluated the head read before the wait: %q %v", pr.GetHead().GetSHA(), err)
		}
	}
}

func TestLaneGuardBudgetBoundsThePass(t *testing.T) {
	_, c := readyOwnerFixture(t)
	c.laneGuardWait, c.preparationOwnerLeasePoll = laneGuardTestHold, laneGuardTestPoll
	c.laneGuardPassWait = laneGuardTestHold + laneGuardTestHold/2
	ctx := c.withLaneGuardBudget(context.Background())
	budget, ok := ctx.Value(laneGuardBudgetKey{}).(*laneGuardBudget)
	if !ok {
		t.Fatal("a lane pass carries no budget")
	}
	if nested := c.withLaneGuardBudget(ctx); nested.Value(laneGuardBudgetKey{}) != any(budget) {
		t.Fatal("a pass inside a pass got a budget of its own")
	}
	release := holdWidgetGuard(t, c)
	for range 2 {
		if _, _, err := c.acquireDestinationMerge(ctx, "acme", "widget", 2); !errors.Is(err, hgithub.ErrDestinationMergeBusy) {
			t.Fatalf("held guard: %v, want busy", err)
		}
	}
	if budget.left > 0 {
		t.Fatalf("two waits past the pass bound left %v", budget.left)
	}
	// Spent: busy at once, whatever one pull request may wait.
	c.laneGuardWait = time.Hour
	if _, _, err := c.acquireDestinationMerge(ctx, "acme", "widget", 2); !errors.Is(err, hgithub.ErrDestinationMergeBusy) {
		t.Fatalf("spent budget: %v, want busy", err)
	}
	release()

	// Time not waited goes back to the pass.
	c.laneGuardWait, c.laneGuardPassWait = laneGuardTestWait, laneGuardTestWait
	ctx = c.withLaneGuardBudget(context.Background())
	time.AfterFunc(laneGuardTestHold, holdWidgetGuard(t, c))
	_, unlock, err := c.acquireDestinationMerge(ctx, "acme", "widget", 2)
	if err != nil {
		t.Fatalf("guard freed within the wait: %v", err)
	}
	unlock()
	if budget, ok = ctx.Value(laneGuardBudgetKey{}).(*laneGuardBudget); !ok || budget.left <= 0 || budget.left >= laneGuardTestWait {
		t.Fatalf("budget after a short wait: %+v", budget)
	}
}
