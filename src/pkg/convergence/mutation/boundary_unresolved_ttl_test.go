package mutation

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/effects"
	"github.com/hivecommons/hive/pkg/fleetreport"
	"github.com/hivecommons/hive/pkg/fleetreport/slogfeed"
)

// hivecommons/hive#17693: an issue create left Unknown by an ambiguous
// response, whose caller only ever calls Execute (no Reconcile/Expire of its
// own), was refused and reported stuck every cycle for 15h. Past the kind's
// unresolved TTL the refused call must expire the op to NotApplied, report it
// resolved and - without running the effect in that call - let the
// caller's next attempt create.
func TestBoundaryExpiresRefusedUnknownIssueCreatePastTTL(t *testing.T) {
	b := testBoundary(t, "enforce")
	now := time.Unix(100, 0)
	b.Executor.Now = func() time.Time { return now }
	stuck := 0
	var resolved []string
	b.OnStuck = func(Operation, time.Duration) { stuck++ }
	b.OnResolved = func(id string) { resolved = append(resolved, id) }
	claim := effects.Claim{Repo: "acme/widget", Kind: effects.KindIssueCreate, Target: "advisory"}
	id := boundaryEffect(claim).LogicalID()
	mustNotRun := func(context.Context) (effects.Result, error) {
		t.Fatal("effect must not run on a refused attempt")
		return effects.Result{}, nil
	}

	ambiguous := errors.New("502 Bad Gateway")
	if _, err := b.Execute(context.Background(), claim, func(context.Context) (effects.Result, error) {
		return effects.Result{}, ambiguous
	}); !errors.Is(err, ambiguous) {
		t.Fatalf("first execute err = %v", err)
	}

	// Inside the TTL: refused, still Unknown, and not reported stuck: the
	// boundary expires it on its own once the TTL passes (#20100).
	now = now.Add(DefaultStuckAfter)
	_, err := b.Execute(context.Background(), claim, mustNotRun)
	if !errors.Is(err, effects.ErrNeedsReconciliation) || errors.Is(err, effects.ErrUnresolvedExpired) {
		t.Fatalf("inside TTL err = %v, want a plain refusal", err)
	}
	if op, _ := b.Executor.Journal.Get(id); op.Status != StatusUnknown || stuck != 0 {
		t.Fatalf("inside TTL: status=%s stuck=%d, want Unknown and 0", op.Status, stuck)
	}

	// Past the TTL: still refused this call, but expired and resolved.
	now = now.Add(effects.DefaultUnresolvedTTL)
	_, err = b.Execute(context.Background(), claim, mustNotRun)
	if !errors.Is(err, effects.ErrNeedsReconciliation) || !errors.Is(err, effects.ErrUnresolvedExpired) {
		t.Fatalf("past TTL err = %v, want refusal carrying ErrUnresolvedExpired", err)
	}
	if op, _ := b.Executor.Journal.Get(id); op.Status != StatusNotApplied {
		t.Fatalf("past TTL status = %s, want NotApplied", op.Status)
	}
	if stuck != 0 {
		t.Fatalf("stuck = %d after expiry, want no report", stuck)
	}
	if len(resolved) != 1 || resolved[0] != id {
		t.Fatalf("resolved = %v, want [%s]", resolved, id)
	}

	// The next attempt is a fresh one and runs the effect.
	ran := false
	res, err := b.Execute(context.Background(), claim, func(context.Context) (effects.Result, error) {
		ran = true
		return effects.Result{Provenance: "https://github.example/acme/widget/issues/9"}, nil
	})
	if err != nil || !ran || res.Provenance == "" {
		t.Fatalf("retry = (%+v, %v, ran=%v), want the create to run", res, err, ran)
	}
	if stuck != 0 {
		t.Fatalf("stuck = %d after successful retry", stuck)
	}
}

// Reconciliation still wins inside the TTL: an issue found externally
// resolves the op Applied (replayed without creating), one definitively
// absent releases a retry.
func TestBoundaryReconcileResolvesUnknownIssueCreate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		state  effects.ExternalState
		status string
		runs   bool
	}{
		{"found", effects.ExternalState{Applied: true, Provenance: "https://github.example/acme/widget/issues/7"}, StatusApplied, false},
		{"absent", effects.ExternalState{Applied: false}, StatusNotApplied, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := testBoundary(t, "enforce")
			claim := effects.Claim{Repo: "acme/widget", Kind: effects.KindIssueCreate, Target: "finding"}
			_, _ = b.Execute(context.Background(), claim, func(context.Context) (effects.Result, error) {
				return effects.Result{}, errors.New("connection reset")
			})
			if err := b.Reconcile(context.Background(), claim, tc.state); err != nil {
				t.Fatal(err)
			}
			if op, _ := b.Executor.Journal.Get(boundaryEffect(claim).LogicalID()); op.Status != tc.status {
				t.Fatalf("status = %s, want %s", op.Status, tc.status)
			}
			ran := false
			res, err := b.Execute(context.Background(), claim, func(context.Context) (effects.Result, error) {
				ran = true
				return effects.Result{Provenance: "https://github.example/acme/widget/issues/8"}, nil
			})
			if err != nil || ran != tc.runs {
				t.Fatalf("after reconcile: err=%v ran=%v, want ran=%v", err, ran, tc.runs)
			}
			if !tc.runs && res.Provenance != tc.state.Provenance {
				t.Fatalf("replay provenance = %q, want %q", res.Provenance, tc.state.Provenance)
			}
		})
	}
}

// Kinds without an unresolved TTL keep refusing (and reporting stuck) until
// an explicit Reconcile, however old the entry; an explicit empty map
// disables the default for issue creates too.
func TestBoundaryUnresolvedTTLOnlyForConfiguredKinds(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind string
		ttls map[string]time.Duration
	}{
		{"merge default", effects.KindPullRequestMerge, nil},
		{"issue create disabled", effects.KindIssueCreate, map[string]time.Duration{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := testBoundary(t, "enforce")
			now := time.Unix(100, 0)
			b.Executor.Now = func() time.Time { return now }
			b.UnresolvedTTL = tc.ttls
			stuck := 0
			b.OnStuck = func(Operation, time.Duration) { stuck++ }
			claim := effects.Claim{Repo: "acme/widget", Kind: tc.kind, Target: "7"}
			_, _ = b.Execute(context.Background(), claim, func(context.Context) (effects.Result, error) {
				return effects.Result{}, errors.New("timeout")
			})
			now = now.Add(48 * time.Hour)
			_, err := b.Execute(context.Background(), claim, func(context.Context) (effects.Result, error) {
				t.Fatal("effect must not run")
				return effects.Result{}, nil
			})
			if !errors.Is(err, effects.ErrNeedsReconciliation) || errors.Is(err, effects.ErrUnresolvedExpired) {
				t.Fatalf("err = %v, want a plain refusal", err)
			}
			if op, _ := b.Executor.Journal.Get(boundaryEffect(claim).LogicalID()); op.Status != StatusUnknown || stuck != 1 {
				t.Fatalf("status=%s stuck=%d, want Unknown and 1", op.Status, stuck)
			}
		})
	}
}

// hivecommons/hive#22440: an automerge issue comment (plain Execute, marker
// check before posting) left Unknown by an ambiguous response was refused and
// reported stuck at 40 minutes, and would have stayed refused forever. It now
// shares the issue-create TTL: not reported inside it, expired past it, and
// the caller's next attempt posts.
func TestBoundaryExpiresRefusedUnknownIssueCommentPastTTL(t *testing.T) {
	b := testBoundary(t, "enforce")
	now := time.Unix(100, 0)
	b.Executor.Now = func() time.Time { return now }
	stuck := 0
	b.OnStuck = func(Operation, time.Duration) { stuck++ }
	claim := effects.Claim{Repo: "acme/widget", Kind: effects.KindIssueComment, Target: "1840", Actor: "automerge",
		Inputs: map[string]string{"head_sha": "abc123", "body": effects.StableDigest("<!-- marker -->")}}
	id := boundaryEffect(claim).LogicalID()
	mustNotRun := func(context.Context) (effects.Result, error) {
		t.Fatal("effect must not run on a refused attempt")
		return effects.Result{}, nil
	}

	ambiguous := errors.New("502 Bad Gateway")
	if _, err := b.Execute(context.Background(), claim, func(context.Context) (effects.Result, error) {
		return effects.Result{}, ambiguous
	}); !errors.Is(err, ambiguous) {
		t.Fatalf("first execute err = %v", err)
	}

	now = now.Add(40 * time.Minute)
	if _, err := b.Execute(context.Background(), claim, mustNotRun); !errors.Is(err, effects.ErrNeedsReconciliation) ||
		errors.Is(err, effects.ErrUnresolvedExpired) {
		t.Fatalf("inside TTL err = %v, want a plain refusal", err)
	}
	if stuck != 0 {
		t.Fatalf("stuck = %d inside the TTL, want 0", stuck)
	}

	now = now.Add(effects.DefaultUnresolvedTTL)
	if _, err := b.Execute(context.Background(), claim, mustNotRun); !errors.Is(err, effects.ErrUnresolvedExpired) {
		t.Fatalf("past TTL err = %v, want ErrUnresolvedExpired", err)
	}
	if op, _ := b.Executor.Journal.Get(id); op.Status != StatusNotApplied {
		t.Fatalf("past TTL status = %s, want NotApplied", op.Status)
	}

	ran := false
	if _, err := b.Execute(context.Background(), claim, func(context.Context) (effects.Result, error) {
		ran = true
		return effects.Result{Provenance: "https://github.example/acme/widget/pull/1840#issuecomment-1"}, nil
	}); err != nil || !ran {
		t.Fatalf("retry err=%v ran=%v, want the comment to post", err, ran)
	}
	if stuck != 0 {
		t.Fatalf("stuck = %d, want no report", stuck)
	}
}

// hivecommons/hive#22958: a label mutation from a plain-Execute caller (the
// automerge fork ok-to-test label) left Unknown by an ambiguous response was
// refused and reported stuck at 46 minutes, with nothing to ever expire it.
// A label write is idempotent, so it shares the issue-create TTL: not
// reported inside it, expired past it, and the next attempt applies.
func TestBoundaryExpiresRefusedUnknownLabelMutationPastTTL(t *testing.T) {
	b := testBoundary(t, "enforce")
	now := time.Unix(100, 0)
	b.Executor.Now = func() time.Time { return now }
	stuck := 0
	var resolved []string
	b.OnStuck = func(Operation, time.Duration) { stuck++ }
	b.OnResolved = func(id string) { resolved = append(resolved, id) }
	claim := effects.Claim{Repo: "acme/widget", Kind: effects.KindLabelMutation, Target: "2829", Actor: "automerge",
		Inputs: map[string]string{"label": "ok-to-test", "head_sha": "abc123", "action": "fork_ok_to_test"}}
	id := boundaryEffect(claim).LogicalID()
	mustNotRun := func(context.Context) (effects.Result, error) {
		t.Fatal("effect must not run on a refused attempt")
		return effects.Result{}, nil
	}

	ambiguous := errors.New("502 Bad Gateway")
	if _, err := b.Execute(context.Background(), claim, func(context.Context) (effects.Result, error) {
		return effects.Result{}, ambiguous
	}); !errors.Is(err, ambiguous) {
		t.Fatalf("first execute err = %v", err)
	}

	now = now.Add(46 * time.Minute)
	if _, err := b.Execute(context.Background(), claim, mustNotRun); !errors.Is(err, effects.ErrNeedsReconciliation) ||
		errors.Is(err, effects.ErrUnresolvedExpired) {
		t.Fatalf("inside TTL err = %v, want a plain refusal", err)
	}
	if stuck != 0 {
		t.Fatalf("stuck = %d inside the TTL, want 0", stuck)
	}

	now = now.Add(effects.DefaultUnresolvedTTL)
	if _, err := b.Execute(context.Background(), claim, mustNotRun); !errors.Is(err, effects.ErrUnresolvedExpired) {
		t.Fatalf("past TTL err = %v, want ErrUnresolvedExpired", err)
	}
	if op, _ := b.Executor.Journal.Get(id); op.Status != StatusNotApplied {
		t.Fatalf("past TTL status = %s, want NotApplied", op.Status)
	}
	if len(resolved) != 1 || resolved[0] != id {
		t.Fatalf("resolved = %v, want [%s]", resolved, id)
	}

	ran := false
	if _, err := b.Execute(context.Background(), claim, func(context.Context) (effects.Result, error) {
		ran = true
		return effects.Result{Provenance: "ok-to-test@abc123"}, nil
	}); err != nil || !ran {
		t.Fatalf("retry err=%v ran=%v, want the label to apply", err, ran)
	}
	if stuck != 0 {
		t.Fatalf("stuck = %d, want no report", stuck)
	}
}

// hivecommons/hive#27122: a review_submit left Unknown by an ambiguous
// response was refused and reported stuck at 30 minutes even though both
// review callers run ExecuteReconciling with the same one-hour TTL, so the
// fleet issue fired for a condition the boundary clears on its own. The kind
// now shares the issue-create TTL: not reported inside it, expired past it,
// and the caller's next attempt observes external state before re-submitting.
func TestBoundaryExpiresRefusedUnknownReviewSubmitPastTTL(t *testing.T) {
	b := testBoundary(t, "enforce")
	now := time.Unix(100, 0)
	b.Executor.Now = func() time.Time { return now }
	stuck := 0
	var resolved []string
	b.OnStuck = func(Operation, time.Duration) { stuck++ }
	b.OnResolved = func(id string) { resolved = append(resolved, id) }
	claim := effects.Claim{Repo: "acme/widget", Kind: effects.KindReviewSubmit, Target: "585", Actor: "review-relay",
		Inputs: map[string]string{"event": "APPROVE", "body": effects.StableDigest("Approved by @operator."), "request": "585-approve.json"}}
	id := boundaryEffect(claim).LogicalID()
	mustNotRun := func(context.Context) (effects.Result, error) {
		t.Fatal("effect must not run on a refused attempt")
		return effects.Result{}, nil
	}

	ambiguous := errors.New("502 Bad Gateway")
	if _, err := b.Execute(context.Background(), claim, func(context.Context) (effects.Result, error) {
		return effects.Result{}, ambiguous
	}); !errors.Is(err, ambiguous) {
		t.Fatalf("first execute err = %v", err)
	}

	// Inside the TTL (DefaultStuckAfter < age < DefaultUnresolvedTTL): still
	// refused and Unknown, but not reported stuck.
	now = now.Add(40 * time.Minute)
	if _, err := b.Execute(context.Background(), claim, mustNotRun); !errors.Is(err, effects.ErrNeedsReconciliation) ||
		errors.Is(err, effects.ErrUnresolvedExpired) {
		t.Fatalf("inside TTL err = %v, want a plain refusal", err)
	}
	if op, _ := b.Executor.Journal.Get(id); op.Status != StatusUnknown || stuck != 0 {
		t.Fatalf("inside TTL: status=%s stuck=%d, want Unknown and 0", op.Status, stuck)
	}

	// Past the TTL: still refused this call, but expired and resolved.
	now = now.Add(effects.DefaultUnresolvedTTL)
	if _, err := b.Execute(context.Background(), claim, mustNotRun); !errors.Is(err, effects.ErrUnresolvedExpired) {
		t.Fatalf("past TTL err = %v, want ErrUnresolvedExpired", err)
	}
	if op, _ := b.Executor.Journal.Get(id); op.Status != StatusNotApplied {
		t.Fatalf("past TTL status = %s, want NotApplied", op.Status)
	}
	if len(resolved) != 1 || resolved[0] != id {
		t.Fatalf("resolved = %v, want [%s]", resolved, id)
	}

	// The next attempt is a fresh one and runs the effect.
	ran := false
	if _, err := b.Execute(context.Background(), claim, func(context.Context) (effects.Result, error) {
		ran = true
		return effects.Result{Provenance: "acme/widget#585"}, nil
	}); err != nil || !ran {
		t.Fatalf("retry err=%v ran=%v, want the review to submit", err, ran)
	}
	if stuck != 0 {
		t.Fatalf("stuck = %d, want no report", stuck)
	}
}

// hivecommons/hive#27521: branch_update callers reconcile from the live ref
// right after the refusal, so an hourly retry must not be reported stuck
// first: not inside the TTL, and past it the op expires instead.
func TestBoundaryExpiresRefusedUnknownBranchUpdatePastTTL(t *testing.T) {
	b := testBoundary(t, "enforce")
	now := time.Unix(100, 0)
	b.Executor.Now = func() time.Time { return now }
	stuck := 0
	b.OnStuck = func(Operation, time.Duration) { stuck++ }
	claim := effects.Claim{Repo: "acme/widget", Kind: effects.KindBranchUpdate, Target: "19"}
	id := boundaryEffect(claim).LogicalID()
	fail := func(context.Context) (effects.Result, error) {
		return effects.Result{}, errors.New("502 Bad Gateway")
	}
	_, _ = b.Execute(context.Background(), claim, fail)

	now = now.Add(effects.DefaultUnresolvedTTL - time.Second)
	if _, err := b.Execute(context.Background(), claim, fail); !errors.Is(err, effects.ErrNeedsReconciliation) ||
		errors.Is(err, effects.ErrUnresolvedExpired) {
		t.Fatalf("inside TTL err = %v, want a plain refusal", err)
	}
	now = now.Add(time.Second)
	if _, err := b.Execute(context.Background(), claim, fail); !errors.Is(err, effects.ErrUnresolvedExpired) {
		t.Fatalf("past TTL err = %v, want ErrUnresolvedExpired", err)
	}
	if op, _ := b.Executor.Journal.Get(id); op.Status != StatusNotApplied || stuck != 0 {
		t.Fatalf("past TTL: status=%s stuck=%d, want NotApplied and 0", op.Status, stuck)
	}
}

// hivecommons/hive#27674: an outage that left a branch update Unknown on each
// of 16 PRs filed a fleet issue when the boundary expired them together, the
// recovery working as designed. The WARN must stay in the local log without
// becoming fleet evidence, while a failing expiry must still be reported.
func TestBoundaryUnresolvedExpiryLogsWithoutFleetReport(t *testing.T) {
	const ops = 16
	b := testBoundary(t, "enforce")
	now := time.Unix(100, 0)
	clock := func() time.Time { return now }
	b.Executor.Now = clock
	tracker := fleetreport.NewRuntimeTracker(clock)
	var out bytes.Buffer
	b.Logger = slog.New(slogfeed.NewWithObserver(slog.NewJSONHandler(&out, nil), tracker.Observe))
	executeAll := func() {
		for i := 0; i < ops; i++ {
			claim := effects.Claim{Repo: "acme/widget", Kind: effects.KindBranchUpdate, Target: strconv.Itoa(52 + i)}
			_, _ = b.Execute(context.Background(), claim, func(context.Context) (effects.Result, error) {
				return effects.Result{}, errors.New("502 Bad Gateway")
			})
		}
	}
	executeAll()
	now = now.Add(effects.DefaultUnresolvedTTL)
	executeAll()

	if n := strings.Count(out.String(), `"msg":"external mutation unresolved past TTL`); n != ops {
		t.Fatalf("local log has %d expiry warnings, want %d: %s", n, ops, out.String())
	}
	if ev := tracker.Evidence(); len(ev) != 0 {
		t.Fatalf("recovered operations produced fleet evidence: %+v", ev)
	}

	const failure = "expiring unresolved external mutation failed"
	for i := 0; i < ops; i++ {
		b.Logger.Warn(failure)
	}
	if ev := tracker.Evidence(); len(ev) != 1 || ev[0].Message != failure {
		t.Fatalf("failed expiries should still produce fleet evidence: %+v", ev)
	}
}
