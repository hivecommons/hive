package effectledger

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Attempt and time bounds. They are exported so a caller can reason about the
// policy it is adopting without re-deriving the defaults.
const (
	// DefaultMaxAttempts bounds how many times one logical operation may be
	// attempted. A caller that keeps retrying the same effect stops here.
	DefaultMaxAttempts = 5
	// DefaultUnknownTTL is how long an Unknown operation may sit before a
	// reconciliation pass picks it up.
	DefaultUnknownTTL = 15 * time.Minute
	// DefaultPendingTTL is how long a Pending operation may sit before it is
	// treated as a crashed attempt rather than one still in flight.
	DefaultPendingTTL = 2 * time.Minute
	// DefaultMaxReconcileAttempts bounds reconciliation of one operation. When
	// the truth cannot be learned after this many tries, the operation is
	// expired to NotApplied so it cannot fence the key forever.
	DefaultMaxReconcileAttempts = 3
)

// Sentinel errors for the gate.
var (
	// ErrNeedsReconciliation is returned while an operation is still Unknown.
	ErrNeedsReconciliation = errors.New("effectledger: unresolved effect needs reconciliation before retry")
	// ErrAttemptsExhausted is returned when the attempt or reconciliation
	// bound is reached.
	ErrAttemptsExhausted = errors.New("effectledger: attempt limit reached")
	// ErrAmbiguous is wrapped around the original error when an external call
	// failed in a way that does not prove whether it took place. The operation
	// is recorded Unknown.
	ErrAmbiguous = errors.New("effectledger: external call result is ambiguous; recorded Unknown")
	// ErrEffectNotApplied is wrapped by a caller around an error that
	// definitively proves the external write did not happen. The operation is
	// recorded NotApplied, which authorizes a later attempt.
	ErrEffectNotApplied = errors.New("effectledger: external call definitely did not apply the effect")
	// ErrMisconfigured is a gate without a ledger, a function or a reconciler
	// that the call requires.
	ErrMisconfigured = errors.New("effectledger: gate is misconfigured")
)

// Reconciler answers, from authoritative external state, whether an effect
// took place. It is supplied by the caller and must be safe for concurrent
// use. Reconcile returns Applied, NotApplied or Unknown.
type Reconciler interface {
	Reconcile(ctx context.Context, e Effect) (Outcome, error)
}

// Resolution is one operation's result from a reconciliation pass.
type Resolution struct {
	Op      Op      `json:"op"`
	Outcome Outcome `json:"outcome"`
	Error   string  `json:"error,omitempty"`
}

// Gate journals and bounds external writes. It classifies a call that returns
// without proof either way as Unknown, and refuses another attempt until a
// Reconciler resolves it or a reconciliation pass expires it.
type Gate struct {
	Ledger     *Ledger
	Reconciler Reconciler
	// MaxAttempts overrides DefaultMaxAttempts when positive.
	MaxAttempts int
	// UnknownTTL overrides DefaultUnknownTTL when positive.
	UnknownTTL time.Duration
	// PendingTTL overrides DefaultPendingTTL when positive.
	PendingTTL time.Duration
	// MaxReconcileAttempts overrides DefaultMaxReconcileAttempts when positive.
	MaxReconcileAttempts int
	// Now overrides the clock in tests when set.
	Now func() time.Time
	// OnOutcome, when set, observes every terminal or Unknown transition.
	OnOutcome func(Op)
}

// Execute runs fn under the ledger and returns what is known about the effect.
//
// It journals Pending before fn. Success records Applied. An error wrapped in
// ErrEffectNotApplied records NotApplied. Any other error records Unknown and
// returns ErrAmbiguous. If the key already has an unresolved operation,
// Execute reconciles it first: Applied returns success without running fn,
// NotApplied authorizes one more attempt, and Unknown returns
// ErrNeedsReconciliation.
func (g *Gate) Execute(ctx context.Context, e Effect, fn func(context.Context) error) (Outcome, error) {
	if g == nil || g.Ledger == nil || fn == nil {
		return Unknown, ErrMisconfigured
	}
	if existing, found, lerr := g.Ledger.Lookup(e.Key()); lerr == nil && found && existing.State == StateNotApplied && existing.Attempts >= g.maxAttempts() {
		g.notify(existing)
		return NotApplied, ErrAttemptsExhausted
	}
	op, err := g.Ledger.Begin(e)
	switch {
	case errors.Is(err, ErrAlreadyApplied):
		g.notify(op)
		return Applied, nil
	case errors.Is(err, ErrUnresolved):
		op, err = g.recover(ctx, e, op)
		if err != nil {
			if errors.Is(err, ErrAttemptsExhausted) && op.State == StateNotApplied {
				g.notify(op)
				return NotApplied, ErrAttemptsExhausted
			}
			return Unknown, err
		}
		if OutcomeOf(op.State) != NotApplied {
			g.notify(op)
			return OutcomeOf(op.State), nil
		}
		if op.Attempts >= g.maxAttempts() {
			g.notify(op)
			return NotApplied, ErrAttemptsExhausted
		}
		op, err = g.Ledger.Begin(e)
		if err != nil {
			if errors.Is(err, ErrAlreadyApplied) {
				g.notify(op)
				return Applied, nil
			}
			return Unknown, err
		}
	case err != nil:
		return Unknown, err
	}
	if op.Attempts > g.maxAttempts() {
		// A concurrent writer began this attempt between the lookup and Begin.
		// Record it NotApplied so the key is not left fencing itself, and
		// refuse to run fn.
		op, rerr := g.Ledger.Record(op.Key, NotApplied, "attempt limit reached")
		if rerr != nil {
			return Unknown, errors.Join(ErrAttemptsExhausted, rerr)
		}
		g.notify(op)
		return NotApplied, ErrAttemptsExhausted
	}
	if err := fn(ctx); err != nil {
		if errors.Is(err, ErrEffectNotApplied) {
			op, rerr := g.Ledger.Record(op.Key, NotApplied, err.Error())
			if rerr != nil {
				return NotApplied, errors.Join(err, rerr)
			}
			g.notify(op)
			return NotApplied, err
		}
		op, rerr := g.Ledger.Record(op.Key, Unknown, err.Error())
		if rerr != nil {
			return Unknown, errors.Join(ErrAmbiguous, err, rerr)
		}
		g.notify(op)
		return Unknown, fmt.Errorf("%w: %w", ErrAmbiguous, err)
	}
	op, rerr := g.Ledger.Record(op.Key, Applied, "")
	if rerr != nil {
		// The write happened but the acknowledgment did not. Unknown is the
		// only honest state; reconciliation will observe the truth.
		return Unknown, errors.Join(ErrAmbiguous, rerr)
	}
	g.notify(op)
	return Applied, nil
}

// recover reconciles an unresolved operation. It returns the operation in its
// resolved state, or ErrNeedsReconciliation when the truth is still unknown.
func (g *Gate) recover(ctx context.Context, e Effect, op Op) (Op, error) {
	if op.State == StatePending && g.now().Sub(op.UpdatedAt) < g.pendingTTL() {
		// Another attempt is still in flight, so nothing is safe to conclude.
		return op, ErrNeedsReconciliation
	}
	return g.reconcileOne(ctx, e, op)
}

func (g *Gate) reconcileOne(ctx context.Context, e Effect, op Op) (Op, error) {
	if g.Reconciler == nil {
		return op, ErrNeedsReconciliation
	}
	outcome, err := g.Reconciler.Reconcile(ctx, e)
	if err != nil {
		return g.countReconcile(op, err.Error())
	}
	switch outcome {
	case Applied:
		op, rerr := g.Ledger.Record(op.Key, Applied, "")
		if rerr != nil {
			return op, rerr
		}
		return op, nil
	case NotApplied:
		op, rerr := g.Ledger.Record(op.Key, NotApplied, "")
		if rerr != nil {
			return op, rerr
		}
		return op, nil
	default:
		return g.countReconcile(op, "reconciler returned an unknown outcome")
	}
}

// countReconcile records one failed attempt to learn the truth. Past the
// bound, the operation is expired to NotApplied so it cannot fence the key
// forever; the caller still owns any duplicate check before retrying.
func (g *Gate) countReconcile(op Op, reason string) (Op, error) {
	op, err := g.Ledger.NoteReconcile(op.Key, reason)
	if err != nil {
		return op, errors.Join(ErrNeedsReconciliation, err)
	}
	if op.Reconciles >= g.maxReconciliations() {
		expired, rerr := g.Ledger.Record(op.Key, NotApplied, "expired after reconciliation limit: "+reason)
		if rerr != nil {
			return op, errors.Join(ErrNeedsReconciliation, rerr)
		}
		return expired, ErrAttemptsExhausted
	}
	return op, ErrNeedsReconciliation
}

// ReconcilePass resolves operations whose Unknown (or crashed Pending) state
// is older than its TTL. The second return is non-nil only for a ledger error;
// per operation outcomes are in the slice.
func (g *Gate) ReconcilePass(ctx context.Context) ([]Resolution, error) {
	if g == nil || g.Ledger == nil {
		return nil, ErrMisconfigured
	}
	ops, err := g.Ledger.Unresolved(g.now(), g.pendingTTL(), g.unknownTTL())
	if err != nil {
		return nil, err
	}
	out := make([]Resolution, 0, len(ops))
	for _, op := range ops {
		e := Effect{Kind: op.Kind, Target: op.Target, Payload: op.Payload, IdempotencyKey: op.Key}
		resolved, rerr := g.reconcileOne(ctx, e, op)
		res := Resolution{Op: resolved, Outcome: OutcomeOf(resolved.State)}
		if rerr != nil {
			res.Error = rerr.Error()
		}
		g.notify(resolved)
		out = append(out, res)
	}
	return out, nil
}

func (g *Gate) notify(op Op) {
	if g.OnOutcome != nil {
		g.OnOutcome(op)
	}
}

func (g *Gate) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

func (g *Gate) maxAttempts() int {
	if g.MaxAttempts > 0 {
		return g.MaxAttempts
	}
	return DefaultMaxAttempts
}

func (g *Gate) unknownTTL() time.Duration {
	if g.UnknownTTL > 0 {
		return g.UnknownTTL
	}
	return DefaultUnknownTTL
}

func (g *Gate) pendingTTL() time.Duration {
	if g.PendingTTL > 0 {
		return g.PendingTTL
	}
	return DefaultPendingTTL
}

func (g *Gate) maxReconciliations() int {
	if g.MaxReconcileAttempts > 0 {
		return g.MaxReconcileAttempts
	}
	return DefaultMaxReconcileAttempts
}
