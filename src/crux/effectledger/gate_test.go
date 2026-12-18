package effectledger

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

type fakeReconciler struct {
	outcome Outcome
	err     error
	calls   atomic.Int32
	last    Effect
}

func (f *fakeReconciler) Reconcile(_ context.Context, e Effect) (Outcome, error) {
	f.calls.Add(1)
	f.last = e
	return f.outcome, f.err
}

func newTestGate(t *testing.T) (*Gate, *Ledger) {
	t.Helper()
	l := newTestLedger(t)
	return &Gate{Ledger: l}, l
}

func TestExecuteApplied(t *testing.T) {
	g, _ := newTestGate(t)
	calls := 0
	out, err := g.Execute(context.Background(), Effect{Kind: "write", Target: "t"}, func(context.Context) error {
		calls++
		return nil
	})
	if err != nil || out != Applied || calls != 1 {
		t.Fatalf("out=%v err=%v calls=%d", out, err, calls)
	}
	out, err = g.Execute(context.Background(), Effect{Kind: "write", Target: "t"}, func(context.Context) error {
		calls++
		return nil
	})
	if err != nil || out != Applied || calls != 1 {
		t.Fatalf("replay out=%v err=%v calls=%d", out, err, calls)
	}
}

func TestExecuteDefiniteRefusalIsNotApplied(t *testing.T) {
	g, _ := newTestGate(t)
	calls := 0
	refuse := func(context.Context) error { calls++; return ErrEffectNotApplied }
	out, err := g.Execute(context.Background(), Effect{Kind: "write", Target: "t"}, refuse)
	if out != NotApplied || !errors.Is(err, ErrEffectNotApplied) {
		t.Fatalf("out=%v err=%v", out, err)
	}
	op, found, _ := g.Ledger.Lookup(Effect{Kind: "write", Target: "t"}.Key())
	if !found || op.State != StateNotApplied || op.Attempts != 1 {
		t.Fatalf("op=%+v found=%v", op, found)
	}
	out, err = g.Execute(context.Background(), Effect{Kind: "write", Target: "t"}, func(context.Context) error {
		calls++
		return nil
	})
	if out != Applied || err != nil || calls != 2 {
		t.Fatalf("retry out=%v err=%v calls=%d", out, err, calls)
	}
}

func TestAmbiguousFailureReconciledApplied(t *testing.T) {
	g, l := newTestGate(t)
	rec := &fakeReconciler{outcome: Applied}
	g.Reconciler = rec
	written := 0
	e := Effect{Kind: "write", Target: "thing/1", Payload: []byte("p")}
	// The write lands, then the response is lost: fn reports an error.
	ambiguous := func(context.Context) error { written++; return errors.New("connection reset after write") }
	out, err := g.Execute(context.Background(), e, ambiguous)
	if out != Unknown || !errors.Is(err, ErrAmbiguous) {
		t.Fatalf("first out=%v err=%v", out, err)
	}
	op, _, _ := l.Lookup(e.Key())
	if op.State != StateUnknown || op.Attempts != 1 {
		t.Fatalf("op=%+v", op)
	}
	// The next call reconciles instead of writing twice.
	out, err = g.Execute(context.Background(), e, func(context.Context) error {
		written++
		return nil
	})
	if out != Applied || err != nil {
		t.Fatalf("second out=%v err=%v", out, err)
	}
	if written != 1 {
		t.Fatalf("external write ran %d times, want 1", written)
	}
	if rec.calls.Load() != 1 {
		t.Fatalf("reconcile calls = %d", rec.calls.Load())
	}
	if op, _, _ := l.Lookup(e.Key()); op.State != StateApplied || op.Attempts != 1 {
		t.Fatalf("op after reconcile=%+v", op)
	}
}

func TestAmbiguousFailureReconciledNotAppliedRetries(t *testing.T) {
	g, l := newTestGate(t)
	rec := &fakeReconciler{outcome: NotApplied}
	g.Reconciler = rec
	calls := 0
	e := Effect{Kind: "write", Target: "thing/1"}
	fn := func(context.Context) error { calls++; return errors.New("no answer") }
	if out, err := g.Execute(context.Background(), e, fn); out != Unknown || !errors.Is(err, ErrAmbiguous) {
		t.Fatalf("first out=%v err=%v", out, err)
	}
	out, err := g.Execute(context.Background(), e, func(context.Context) error {
		calls++
		return nil
	})
	if out != Applied || err != nil || calls != 2 {
		t.Fatalf("retry out=%v err=%v calls=%d", out, err, calls)
	}
	op, _, _ := l.Lookup(e.Key())
	if op.State != StateApplied || op.Attempts != 2 {
		t.Fatalf("op=%+v", op)
	}
}

func TestReconcilerErrorBoundsAttempts(t *testing.T) {
	g, l := newTestGate(t)
	g.Reconciler = &fakeReconciler{err: errors.New("lookup unavailable")}
	g.MaxReconcileAttempts = 1
	e := Effect{Kind: "write", Target: "thing/1"}
	if out, err := g.Execute(context.Background(), e, func(context.Context) error { return errors.New("no answer") }); out != Unknown {
		t.Fatalf("first out=%v err=%v", out, err)
	}
	out, err := g.Execute(context.Background(), e, func(context.Context) error {
		t.Fatal("fn ran while unresolved")
		return nil
	})
	if out != NotApplied || !errors.Is(err, ErrAttemptsExhausted) {
		t.Fatalf("second out=%v err=%v", out, err)
	}
	op, _, _ := l.Lookup(e.Key())
	if op.State != StateNotApplied || op.Reconciles != 1 {
		t.Fatalf("op=%+v", op)
	}
	// The expired operation no longer fences the key.
	out, err = g.Execute(context.Background(), e, func(context.Context) error { return nil })
	if out != Applied || err != nil {
		t.Fatalf("after expiry out=%v err=%v", out, err)
	}
}

func TestReconcilerUnknownKeepsUnknown(t *testing.T) {
	g, l := newTestGate(t)
	g.Reconciler = &fakeReconciler{outcome: Unknown}
	e := Effect{Kind: "write", Target: "thing/1"}
	if out, _ := g.Execute(context.Background(), e, func(context.Context) error { return errors.New("no answer") }); out != Unknown {
		t.Fatalf("first out=%v", out)
	}
	out, err := g.Execute(context.Background(), e, func(context.Context) error { return nil })
	if out != Unknown || !errors.Is(err, ErrNeedsReconciliation) {
		t.Fatalf("second out=%v err=%v", out, err)
	}
	if op, _, _ := l.Lookup(e.Key()); op.State != StateUnknown || op.Reconciles != 1 {
		t.Fatalf("op=%+v", op)
	}
}

func TestNoReconcilerRefusesRetry(t *testing.T) {
	g, _ := newTestGate(t)
	e := Effect{Kind: "write", Target: "thing/1"}
	if out, _ := g.Execute(context.Background(), e, func(context.Context) error { return errors.New("no answer") }); out != Unknown {
		t.Fatalf("first out=%v", out)
	}
	out, err := g.Execute(context.Background(), e, func(context.Context) error {
		t.Fatal("fn ran without reconciliation")
		return nil
	})
	if out != Unknown || !errors.Is(err, ErrNeedsReconciliation) {
		t.Fatalf("second out=%v err=%v", out, err)
	}
}

func TestPendingInFlightIsRefusedUntilItsTTL(t *testing.T) {
	g, l := newTestGate(t)
	rec := &fakeReconciler{outcome: Applied}
	g.Reconciler = rec
	g.PendingTTL = time.Minute
	e := Effect{Kind: "write", Target: "thing/1"}
	if _, err := l.Begin(e); err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if out, err := g.Execute(context.Background(), e, func(context.Context) error { return nil }); out != Unknown || !errors.Is(err, ErrNeedsReconciliation) {
		t.Fatalf("in flight out=%v err=%v", out, err)
	}
	if rec.calls.Load() != 0 {
		t.Fatal("reconciled an attempt still in flight")
	}
	g.Now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	out, err := g.Execute(context.Background(), e, func(context.Context) error { return nil })
	if out != Applied || err != nil {
		t.Fatalf("after TTL out=%v err=%v", out, err)
	}
	if rec.calls.Load() != 1 {
		t.Fatalf("reconcile calls = %d", rec.calls.Load())
	}
}

func TestAttemptCapStopsRetries(t *testing.T) {
	g, _ := newTestGate(t)
	g.MaxAttempts = 1
	e := Effect{Kind: "write", Target: "thing/1"}
	if out, err := g.Execute(context.Background(), e, func(context.Context) error { return ErrEffectNotApplied }); out != NotApplied || err == nil {
		t.Fatalf("first out=%v err=%v", out, err)
	}
	out, err := g.Execute(context.Background(), e, func(context.Context) error {
		t.Fatal("fn ran past the attempt cap")
		return nil
	})
	if out != NotApplied || !errors.Is(err, ErrAttemptsExhausted) {
		t.Fatalf("second out=%v err=%v", out, err)
	}
	if op, _, _ := g.Ledger.Lookup(e.Key()); op.Attempts != 1 {
		t.Fatalf("attempts = %d, want 1", op.Attempts)
	}
}

func TestReconcilePass(t *testing.T) {
	g, l := newTestGate(t)
	rec := &fakeReconciler{outcome: Applied}
	g.Reconciler = rec
	g.UnknownTTL = time.Minute
	e := Effect{Kind: "write", Target: "thing/1", Payload: []byte("payload")}
	if _, err := g.Execute(context.Background(), e, func(context.Context) error { return errors.New("lost answer") }); err != nil && !errors.Is(err, ErrAmbiguous) {
		t.Fatalf("Execute: %v", err)
	}
	// Not old enough yet.
	if res, err := g.ReconcilePass(context.Background()); err != nil || len(res) != 0 {
		t.Fatalf("young pass = %+v, %v", res, err)
	}
	g.Now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	res, err := g.ReconcilePass(context.Background())
	if err != nil || len(res) != 1 {
		t.Fatalf("pass = %+v, %v", res, err)
	}
	if res[0].Outcome != Applied || res[0].Error != "" {
		t.Fatalf("resolution = %+v", res[0])
	}
	if string(rec.last.Payload) != "payload" || rec.last.Target != "thing/1" {
		t.Fatalf("reconciler effect = %+v", rec.last)
	}
	if op, _, _ := l.Lookup(e.Key()); op.State != StateApplied {
		t.Fatalf("op = %+v", op)
	}
}

func TestReconcilePassWithoutReconcilerAndExpiry(t *testing.T) {
	g, l := newTestGate(t)
	g.UnknownTTL = time.Minute
	g.MaxReconcileAttempts = 1
	e := Effect{Kind: "write", Target: "thing/1"}
	if _, err := g.Execute(context.Background(), e, func(context.Context) error { return errors.New("lost answer") }); !errors.Is(err, ErrAmbiguous) {
		t.Fatalf("Execute: %v", err)
	}
	g.Now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	res, err := g.ReconcilePass(context.Background())
	if err != nil || len(res) != 1 || res[0].Outcome != Unknown || res[0].Error == "" {
		t.Fatalf("no reconciler pass = %+v, %v", res, err)
	}

	g.Reconciler = &fakeReconciler{err: errors.New("still unavailable")}
	// One more failed reconciliation reaches the cap and expires the op.
	res, err = g.ReconcilePass(context.Background())
	if err != nil || len(res) != 1 || res[0].Outcome != NotApplied || res[0].Error == "" {
		t.Fatalf("expiry pass = %+v, %v", res, err)
	}
	if op, _, _ := l.Lookup(e.Key()); op.State != StateNotApplied {
		t.Fatalf("op = %+v", op)
	}
}

func TestReconcilePassLedgerError(t *testing.T) {
	l := newTestLedger(t)
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	g := &Gate{Ledger: l}
	if _, err := g.ReconcilePass(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatalf("pass on closed ledger = %v", err)
	}
}

func TestMisconfiguredGate(t *testing.T) {
	var nilGate *Gate
	if _, err := nilGate.Execute(context.Background(), Effect{}, func(context.Context) error { return nil }); !errors.Is(err, ErrMisconfigured) {
		t.Fatalf("nil gate = %v", err)
	}
	if _, err := (&Gate{}).Execute(context.Background(), Effect{}, func(context.Context) error { return nil }); !errors.Is(err, ErrMisconfigured) {
		t.Fatalf("nil ledger = %v", err)
	}
	g, _ := newTestGate(t)
	if _, err := g.Execute(context.Background(), Effect{Kind: "k", Target: "t"}, nil); !errors.Is(err, ErrMisconfigured) {
		t.Fatalf("nil fn = %v", err)
	}
	if _, err := nilGate.ReconcilePass(context.Background()); !errors.Is(err, ErrMisconfigured) {
		t.Fatalf("nil pass = %v", err)
	}
}

func TestOnOutcomeObservesTransitions(t *testing.T) {
	g, _ := newTestGate(t)
	var seen []State
	g.OnOutcome = func(op Op) { seen = append(seen, op.State) }
	e := Effect{Kind: "write", Target: "thing/1"}
	if _, err := g.Execute(context.Background(), e, func(context.Context) error { return nil }); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(seen) != 1 || seen[0] != StateApplied {
		t.Fatalf("seen = %+v", seen)
	}
}

func TestExecuteWithMissingLedgerRecord(t *testing.T) {
	// A concurrent record that cannot be written is surfaced, not swallowed.
	g, l := newTestGate(t)
	e := Effect{Kind: "write", Target: "thing/1"}
	out, err := g.Execute(context.Background(), e, func(context.Context) error {
		_ = l.Close()
		return nil
	})
	if out != Unknown || !errors.Is(err, ErrAmbiguous) {
		t.Fatalf("out=%v err=%v", out, err)
	}
}

func TestReconciledNotAppliedAtAttemptCap(t *testing.T) {
	g, _ := newTestGate(t)
	g.MaxAttempts = 1
	g.Reconciler = &fakeReconciler{outcome: NotApplied}
	e := Effect{Kind: "write", Target: "thing/1"}
	if out, _ := g.Execute(context.Background(), e, func(context.Context) error { return errors.New("lost answer") }); out != Unknown {
		t.Fatalf("first out=%v", out)
	}
	out, err := g.Execute(context.Background(), e, func(context.Context) error {
		t.Fatal("fn ran at the attempt cap")
		return nil
	})
	if out != NotApplied || !errors.Is(err, ErrAttemptsExhausted) {
		t.Fatalf("out=%v err=%v", out, err)
	}
}

func TestReconcileLedgerFailuresAreSurfaced(t *testing.T) {
	t.Run("note", func(t *testing.T) {
		g, l := newTestGate(t)
		g.MaxReconcileAttempts = 1
		e := Effect{Kind: "write", Target: "thing/1"}
		if out, _ := g.Execute(context.Background(), e, func(context.Context) error { return errors.New("lost answer") }); out != Unknown {
			t.Fatalf("first out=%v", out)
		}
		g.Reconciler = reconcilerFunc(func(context.Context, Effect) (Outcome, error) {
			_ = l.Close()
			return Unknown, errors.New("unavailable")
		})
		if out, err := g.Execute(context.Background(), e, func(context.Context) error { return nil }); out != Unknown || !errors.Is(err, ErrNeedsReconciliation) {
			t.Fatalf("out=%v err=%v", out, err)
		}
	})
	t.Run("record applied", func(t *testing.T) {
		g, l := newTestGate(t)
		e := Effect{Kind: "write", Target: "thing/1"}
		if out, _ := g.Execute(context.Background(), e, func(context.Context) error { return errors.New("lost answer") }); out != Unknown {
			t.Fatalf("first out=%v", out)
		}
		g.Reconciler = reconcilerFunc(func(context.Context, Effect) (Outcome, error) {
			_ = l.Close()
			return Applied, nil
		})
		if out, err := g.Execute(context.Background(), e, func(context.Context) error { return nil }); out != Unknown || err == nil {
			t.Fatalf("out=%v err=%v", out, err)
		}
	})
}

func TestExecuteRecordFailuresAreSurfaced(t *testing.T) {
	t.Run("not applied", func(t *testing.T) {
		g, l := newTestGate(t)
		out, err := g.Execute(context.Background(), Effect{Kind: "write", Target: "t"}, func(context.Context) error {
			_ = l.Close()
			return ErrEffectNotApplied
		})
		if out != NotApplied || !errors.Is(err, ErrEffectNotApplied) {
			t.Fatalf("out=%v err=%v", out, err)
		}
	})
	t.Run("ambiguous", func(t *testing.T) {
		g, l := newTestGate(t)
		out, err := g.Execute(context.Background(), Effect{Kind: "write", Target: "t"}, func(context.Context) error {
			_ = l.Close()
			return errors.New("lost answer")
		})
		if out != Unknown || !errors.Is(err, ErrAmbiguous) {
			t.Fatalf("out=%v err=%v", out, err)
		}
	})
}

type reconcilerFunc func(context.Context, Effect) (Outcome, error)

func (f reconcilerFunc) Reconcile(ctx context.Context, e Effect) (Outcome, error) { return f(ctx, e) }
