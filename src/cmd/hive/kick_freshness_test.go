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
// (#18470). An unexplained read error is not a refusal at all: it is retried
// and then kept as unknown (#23871), covered by
// TestFreshenKickMessages_UnreadableRefDoesNotWithholdKick.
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

// #23871: a ref whose confirming re-read errored is not a ref that "failed"
// the check. The report's shape is one ref, zero stale, zero closed, zero
// deferred and one read error; the kick was withheld and the WARN summary
// filed a kick_freshness_withheld self-report every cycle. An unreadable ref
// must be recorded as unknown and the kick must still go out.
func TestFreshenKickMessages_UnreadableRefDoesNotWithholdKick(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	guard := github.IrreversibleGuard(func(_ context.Context, repo string, number int, _ bool) error {
		return fmt.Errorf("confirming %s#%d before irreversible action: %w", repo, number, errors.New("private endpoint failed"))
	})
	out := freshenKickMessages(context.Background(), guard, nil, freshKickMsgs([]string{"acme/web#1"}), logger)
	if len(out) != 1 || len(out[0].IssueRefs) != 1 || out[0].IssueRefs[0] != "acme/web#1" {
		t.Fatalf("unreadable ref withheld the kick: %+v", out)
	}
	log := buf.String()
	if !strings.Contains(log, "kick ref unreadable") || !strings.Contains(log, "acme/web#1") {
		t.Fatalf("unreadable ref not named in the warning: %q", log)
	}
	if strings.Contains(log, "kick withheld: every ref failed the freshness check") {
		t.Fatalf("read error reported as every ref failing the check: %q", log)
	}
}

// The same shape with several refs: one read error must not take the other
// refs down with it, and the unreadable one is kept as unknown rather than
// dropped.
func TestFreshenKickMessages_UnreadableRefKeptAlongsideReadableRefs(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	guard := github.IrreversibleGuard(func(_ context.Context, _ string, number int, _ bool) error {
		if number == 2 {
			return fmt.Errorf("private-repo#2: %w", errors.New("private endpoint failed"))
		}
		return nil
	})
	out := freshenKickMessages(context.Background(), guard, nil,
		freshKickMsgs([]string{"acme/web#1", "acme/web#2", "acme/web#3"}), logger)
	if len(out) != 1 {
		t.Fatalf("kick withheld by one unreadable ref: %+v", out)
	}
	if got := out[0].IssueRefs; len(got) != 3 || got[1] != "acme/web#2" {
		t.Fatalf("refs = %v, want the unreadable ref kept as unknown", got)
	}
	log := buf.String()
	if !strings.Contains(log, "kick ref unreadable") || !strings.Contains(log, "acme/web#2") {
		t.Fatalf("unreadable ref not named in the warning: %q", log)
	}
	if strings.Contains(log, "kick withheld: every ref failed the freshness check") {
		t.Fatalf("read error reported as every ref failing the check: %q", log)
	}
}

// A transient read error is retried once before the ref is called unknown, so
// one gateway blip neither withholds the kick nor emits the unknown warning.
func TestFreshenKickMessages_RetriesTransientReadErrorOnce(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	var calls atomic.Int64
	guard := github.IrreversibleGuard(func(_ context.Context, _ string, _ int, _ bool) error {
		if calls.Add(1) == 1 {
			return errors.New("transient transport failure")
		}
		return nil
	})
	out := freshenKickMessages(context.Background(), guard, nil, freshKickMsgs([]string{"acme/web#1"}), logger)
	if len(out) != 1 || len(out[0].IssueRefs) != 1 {
		t.Fatalf("kick withheld after a retryable read error: %+v", out)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("guard calls = %d, want 2 (one retry)", got)
	}
	if strings.Contains(buf.String(), "kick ref unreadable") {
		t.Fatalf("a recovered read was called unknown: %q", buf.String())
	}
}

// A ref that genuinely resolved stale or closed is still dropped: the degrade
// path only applies to refs whose read errored, and a message left with only
// such refusals is still withheld (below WARN, so it cannot file the
// self-report).
func TestFreshenKickMessages_GenuinelyStaleRefsStillWithhold(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	guard := github.IrreversibleGuard(func(_ context.Context, repo string, number int, _ bool) error {
		if number == 3 {
			return fmt.Errorf("confirming %s#%d before irreversible action: %w", repo, number, errors.New("private endpoint failed"))
		}
		return fmt.Errorf("%s#%d: %w", repo, number, github.ErrSnapshotStaleForDecision)
	})
	out := freshenKickMessages(context.Background(), guard, nil,
		freshKickMsgs([]string{"acme/web#1", "acme/web#2"}, []string{"acme/web#3"}), logger)
	if len(out) != 1 {
		t.Fatalf("got %d messages, want the stale-only message withheld: %+v", len(out), out)
	}
	if out[0].Agent != "agent-1" || len(out[0].IssueRefs) != 1 || out[0].IssueRefs[0] != "acme/web#3" {
		t.Fatalf("unknown ref not kept on its own: %+v", out[0])
	}
	log := buf.String()
	if !strings.Contains(log, "kick withheld: every ref failed the freshness check") {
		t.Fatalf("stale-only message not summarised: %q", log)
	}
	if strings.Contains(log, "level=WARN agent=agent-0 msg=") {
		t.Fatalf("stale-only withhold logged at WARN: %q", log)
	}
}

// A withheld kick still summarises its refusal categories for the local log,
// but below WARN, so the fleet feed stops filing kick_freshness_withheld for
// the guard working as designed (#18470, #23871). An unreadable ref does not
// file it either: that ref no longer withholds the kick.
func TestFreshenKickMessages_WithheldSummaryStaysOutOfFleetReport(t *testing.T) {
	var observed []string
	var buf bytes.Buffer
	logger := slog.New(slogfeed.NewWithObserver(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}),
		func(class, _, msg, _ string) {
			observed = append(observed, class+": "+msg)
		}))
	guard := github.IrreversibleGuard(func(_ context.Context, _ string, number int, _ bool) error {
		switch number {
		case 1:
			return fmt.Errorf("private-repo#1: %w", github.ErrSnapshotStaleForDecision)
		case 2:
			return fmt.Errorf("private-repo#2: %w", github.ErrItemNotOpen)
		default:
			return github.ErrAPIBudgetCritical
		}
	})
	out := freshenKickMessages(context.Background(), guard, nil,
		freshKickMsgs([]string{"acme/private#1", "acme/private#2", "acme/private#3"}), logger)
	if len(out) != 0 {
		t.Fatalf("message not withheld: %+v", out)
	}
	log := buf.String()
	for _, field := range []string{"level=INFO", "stale=1", "closed=1", "deferred=1"} {
		if !strings.Contains(log, field) {
			t.Errorf("local summary missing %q: %q", field, log)
		}
	}
	for _, line := range strings.Split(log, "\n") {
		if strings.Contains(line, "kick withheld: every ref failed the freshness check") && strings.Contains(line, "private") {
			t.Fatalf("summary exposed a ref or error: %q", line)
		}
	}
	for _, got := range observed {
		if strings.Contains(got, fleetreport.ClassKickFreshnessWithheld) {
			t.Fatalf("withholding the guard's own refusals filed %s: %q", fleetreport.ClassKickFreshnessWithheld, got)
		}
	}

	observed = nil
	readErrGuard := github.IrreversibleGuard(func(_ context.Context, repo string, number int, _ bool) error {
		return fmt.Errorf("confirming %s#%d before irreversible action: %w", repo, number, errors.New("private endpoint failed"))
	})
	if out := freshenKickMessages(context.Background(), readErrGuard, nil,
		freshKickMsgs([]string{"acme/private#4"}), logger); len(out) != 1 {
		t.Fatalf("read error withheld the kick: %+v", out)
	}
	for _, got := range observed {
		if strings.Contains(got, "kick withheld: every ref failed the freshness check") {
			t.Fatalf("read error filed the withhold summary: %q", got)
		}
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
		// Bump cur before calls: the call that draws n == 2 releases the
		// rendezvous, so every earlier call must already be counted in cur
		// or a preempted first caller could miss the overlap (flaky under
		// -race).
		c := cur.Add(1)
		n := calls.Add(1)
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

func TestFreshenKickMessages_AllReposStale(t *testing.T) {
	now := time.Now()
	snapshot := &github.ActionableResult{
		GeneratedAt: now.Add(-time.Minute),
		TotalByRepo: map[string]github.RepoCounts{"acme/web": {}, "acme/other": {}},
	}
	snapshot.MarkAllStale()
	guard := func(context.Context, string, int, bool) error { return github.ErrSnapshotStaleForDecision }
	in := freshKickMsgs([]string{"acme/web#1"})
	if out := freshenKickMessages(context.Background(), guard, snapshot, in, nil); len(out) != 1 || len(out[0].IssueRefs) != 1 {
		t.Fatalf("hive-wide outage withheld last-good refs: %+v", out)
	}
	snapshot.StaleRepos = []string{"acme/web"}
	if out := freshenKickMessages(context.Background(), guard, snapshot, in, nil); len(out) != 0 {
		t.Fatalf("partial outage allowed stale refs: %+v", out)
	}
}
