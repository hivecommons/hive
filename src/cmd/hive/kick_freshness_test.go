package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fleetreport"
	"github.com/hivecommons/hive/pkg/fleetreport/slogfeed"
	"github.com/hivecommons/hive/pkg/forgestate"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/scheduler"
)

func freshKickMsgs(refs ...[]string) []scheduler.KickMessage {
	out := make([]scheduler.KickMessage, 0, len(refs))
	for i, r := range refs {
		out = append(out, scheduler.KickMessage{Agent: fmt.Sprintf("agent-%d", i), IssueRefs: r})
	}
	return out
}

// A stale repo's refs are withheld; a message whose refs all failed is
// dropped; a message with no refs passes through; the guard is consulted
// through the PR endpoint for refs the snapshot classified as PRs.
func TestFreshenKickMessages_WithholdsStaleAndClosed(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	actionable := &github.ActionableResult{
		PRs: github.PRResult{Items: []github.PullRequest{{Repo: "acme/web", Number: 9}}},
	}
	var prChecks, issueChecks atomic.Int64
	guard := github.IrreversibleGuard(func(_ context.Context, repo string, number int, isPR bool) error {
		if isPR {
			prChecks.Add(1)
		} else {
			issueChecks.Add(1)
		}
		switch {
		case repo == "acme/stale":
			return fmt.Errorf("%s#%d: %w", repo, number, github.ErrSnapshotStaleForDecision)
		case number == 5:
			return fmt.Errorf("%s#%d: %w", repo, number, github.ErrItemNotOpen)
		}
		return nil
	})
	in := freshKickMsgs(
		[]string{"acme/web#1", "acme/web#5", "acme/web#9"},
		[]string{"acme/stale#2", "acme/stale#3"},
		nil,
		[]string{"acme/web!ENG-7"},
	)
	out := freshenKickMessages(context.Background(), guard, actionable, in, logger)
	if len(out) != 3 {
		t.Fatalf("got %d messages, want 3 (stale-only message withheld): %+v", len(out), out)
	}
	if got := out[0].IssueRefs; len(got) != 2 || got[0] != "acme/web#1" || got[1] != "acme/web#9" {
		t.Fatalf("message 0 refs = %v, want closed #5 dropped", got)
	}
	if out[1].Agent != "agent-2" || len(out[1].IssueRefs) != 0 {
		t.Fatalf("ref-less message not passed through: %+v", out[1])
	}
	if out[2].Agent != "agent-3" || out[2].IssueRefs[0] != "acme/web!ENG-7" {
		t.Fatalf("external ref not passed through: %+v", out[2])
	}
	if prChecks.Load() != 1 || issueChecks.Load() != 4 {
		t.Fatalf("guard calls = %d pr / %d issue, want 1 / 4", prChecks.Load(), issueChecks.Load())
	}
}

// A refusal from the API budget or rate-limit caution window is the designed
// back-off, not a fault: it is withheld but logged below WARN so the fleet
// self-report feed does not file it as an unclassified repeated error
// (#15465). A re-read that finds the item closed is likewise the guard
// working as designed and repeats every cycle until the cache catches up,
// so it logs below WARN with reason=closed (#17518). A stale repo is refused
// on every kick while its cache stays last-good, and the stale repo already
// logs its own WARN where it is produced, so that refusal logs below WARN too
// (#18470). Only an unexplained read error still logs at WARN.
func TestFreshenKickMessages_DeferredReadLogsBelowWarn(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantWarn   bool
		wantReason string
	}{
		{"budget critical", github.ErrAPIBudgetCritical, false, "github read deferred"},
		{"caution window", github.ErrRateLimitCaution, false, "github read deferred"},
		{"stale snapshot", github.ErrSnapshotStaleForDecision, false, "stale snapshot"},
		{"item closed", github.ErrItemNotOpen, false, "closed"},
		{"read error", errors.New("private endpoint failed"), true, "re-read"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
			guard := github.IrreversibleGuard(func(_ context.Context, repo string, number int, _ bool) error {
				return fmt.Errorf("confirming %s#%d before irreversible action: %w", repo, number, tc.err)
			})
			out := freshenKickMessages(context.Background(), guard, nil, freshKickMsgs([]string{"acme/web#1"}), logger)
			if len(out) != 0 {
				t.Fatalf("message not withheld: %+v", out)
			}
			log := buf.String()
			if !strings.Contains(log, "kick ref withheld") {
				t.Fatalf("withheld ref not logged: %q", log)
			}
			if got := strings.Contains(log, "level=WARN"); got != tc.wantWarn {
				t.Fatalf("WARN logged = %v, want %v: %q", got, tc.wantWarn, log)
			}
			if want := "reason=" + strconv.Quote(tc.wantReason); !strings.Contains(log, want) && !strings.Contains(log, "reason="+tc.wantReason) {
				t.Fatalf("reason not logged, want %s: %q", want, log)
			}
		})
	}
}

func TestFreshenKickMessages_FleetReportIncludesFailureCategories(t *testing.T) {
	var diagnostics string
	logger := slog.New(slogfeed.NewWithObserver(slog.NewTextHandler(io.Discard, nil),
		func(class, _, _, detail string) {
			if class == fleetreport.ClassKickFreshnessWithheld {
				diagnostics = detail
			}
		}))
	guard := github.IrreversibleGuard(func(_ context.Context, _ string, number int, _ bool) error {
		switch number {
		case 1:
			return fmt.Errorf("private-repo#1: %w", github.ErrSnapshotStaleForDecision)
		case 2:
			return fmt.Errorf("private-repo#2: %w", github.ErrItemNotOpen)
		case 3:
			return github.ErrAPIBudgetCritical
		default:
			return errors.New("private endpoint failed")
		}
	})
	out := freshenKickMessages(context.Background(), guard, nil,
		freshKickMsgs([]string{"acme/private#1", "acme/private#2", "acme/private#3", "acme/private#4"}), logger)
	if len(out) != 0 {
		t.Fatalf("message not withheld: %+v", out)
	}
	for _, field := range []string{"stale=1", "closed=1", "deferred=1", "read_error=1"} {
		if !strings.Contains(diagnostics, field) {
			t.Errorf("fleet diagnostics missing %q: %q", field, diagnostics)
		}
	}
	if strings.Contains(diagnostics, "private") {
		t.Fatalf("fleet diagnostics exposed a ref or error: %q", diagnostics)
	}
}

// Without a guard (no snapshot to bound against) the messages are untouched.
func TestFreshenKickMessages_NilGuardPassesThrough(t *testing.T) {
	in := freshKickMsgs([]string{"acme/web#1"})
	if out := freshenKickMessages(context.Background(), nil, nil, in, nil); len(out) != 1 || out[0].IssueRefs[0] != "acme/web#1" {
		t.Fatalf("nil guard altered messages: %+v", out)
	}
}

// The real guard built from a snapshot: a fresh copy costs no call, a stale
// repo refuses, and an old copy is confirmed with one GET.
func TestFreshenKickMessages_SnapshotGuard(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	now := time.Now()
	actionable := &github.ActionableResult{
		GeneratedAt: now,
		StaleRepos:  []string{"acme/stale"},
		ItemPatches: map[string]github.ItemPatchMeta{
			github.ItemPatchKey("acme/web", 1, false): {FetchedAt: now},
		},
	}
	var c *github.Client
	guard := c.SnapshotFreshnessGuard(actionable, func() time.Time { return now })
	if guard != nil {
		t.Fatal("nil client built a guard")
	}
	out := freshenKickMessages(context.Background(), guard, actionable, freshKickMsgs([]string{"acme/stale#2"}), logger)
	if len(out) != 1 {
		t.Fatalf("nil guard must not withhold: %+v", out)
	}
}

// The startup gate: no store returns at once; a store that becomes ready
// releases the gate; a cancelled context releases it with ctx.Err().
func TestWaitForgeStateReady(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := waitForgeStateReady(context.Background(), nil, logger, time.Millisecond); err != nil {
		t.Fatalf("nil store = %v, want nil", err)
	}

	fetcher := &gateFetcher{}
	store, err := forgestate.New(forgestate.Options{Repos: []string{"acme/web"}, Fetcher: fetcher, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := waitForgeStateReady(ctx, store, logger, 5*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("gate before the first reconcile = %v, want ctx deadline", err)
	}

	if err := store.Reconcile(context.Background(), "acme/web"); err != nil {
		t.Fatal(err)
	}
	if err := waitForgeStateReady(context.Background(), store, logger, time.Millisecond); err != nil {
		t.Fatalf("gate after the first reconcile = %v, want nil", err)
	}
}

// #23732: stale refs are re-read concurrently (bounded) and a ref shared by
// two messages is checked once; the assembled output keeps the original
// order and drops only the refused ref.
func TestFreshenKickMessages_ConcurrentDedupedGuard(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	var calls, cur, maxCur atomic.Int64
	overlap := make(chan struct{})
	guard := github.IrreversibleGuard(func(_ context.Context, _ string, number int, _ bool) error {
		n := calls.Add(1)
		c := cur.Add(1)
		for {
			m := maxCur.Load()
			if c <= m || maxCur.CompareAndSwap(m, c) {
				break
			}
		}
		if n == 2 {
			close(overlap)
		}
		// Rendezvous with a second concurrent call instead of sleeping
		// (the testutil sleep ratchet forbids new fixed sleeps). The
		// timeout keeps a serial regression failing on maxCur below
		// instead of hanging.
		select {
		case <-overlap:
		case <-time.After(2 * time.Second):
		}
		cur.Add(-1)
		if number == 99 {
			return fmt.Errorf("acme/web#99: %w", github.ErrItemNotOpen)
		}
		return nil
	})
	in := freshKickMsgs(
		[]string{"acme/web#1", "acme/web#99", "acme/web#2"},
		[]string{"acme/web#99", "acme/web#3", "acme/web#4", "acme/web#5", "acme/web#6"},
	)
	out := freshenKickMessages(context.Background(), guard, nil, in, logger)
	if got := calls.Load(); got != 7 {
		t.Fatalf("guard calls = %d, want 7 unique refs", got)
	}
	if got := maxCur.Load(); got < 2 {
		t.Fatalf("guard max concurrency = %d, want >1 (checks must overlap)", got)
	}
	if len(out) != 2 {
		t.Fatalf("got %d messages, want 2: %+v", len(out), out)
	}
	if got := out[0].IssueRefs; len(got) != 2 || got[0] != "acme/web#1" || got[1] != "acme/web#2" {
		t.Fatalf("message 0 refs = %v, want closed #99 dropped, order kept", got)
	}
	if got := out[1].IssueRefs; len(got) != 4 || got[0] != "acme/web#3" {
		t.Fatalf("message 1 refs = %v, want closed #99 dropped, order kept", got)
	}
}

type gateFetcher struct{}

func (gateFetcher) List(context.Context, string, string) (forgestate.ListResult, error) {
	return forgestate.ListResult{}, nil
}
func (gateFetcher) Issue(context.Context, string, int) (forgestate.Item, error) {
	return forgestate.Item{}, forgestate.ErrNotFound
}
func (gateFetcher) PR(context.Context, string, int) (forgestate.Item, error) {
	return forgestate.Item{}, forgestate.ErrNotFound
}
