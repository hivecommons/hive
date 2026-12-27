package mutation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/effects"
)

const defaultBoundaryTTL = 10 * time.Minute

// DefaultStuckAfter is how long a journaled operation may sit unresolved
// (Planned/Unknown) before a refused retry is reported through OnStuck. It is
// three boundary TTLs: long enough for the owner's own reconciliation to run,
// short enough that an operator learns about a clogged queue the same hour.
const DefaultStuckAfter = 30 * time.Minute

// Boundary adapts Executor to the narrow pkg/effects seam used by GitHub and
// push call sites. It acquires a per-(repo, kind, target) claim for each
// external mutation, journals the operation, and releases the claim after the
// boundary returns.
type Boundary struct {
	Executor Executor
	Holder   string
	TTL      time.Duration
	Logger   *slog.Logger
	Stats    *effects.Recorder
	Mode     func() string
	// OnStuck, when set, is called each time Execute refuses an effect because
	// its journaled operation has been unresolved for at least StuckAfter
	// (DefaultStuckAfter when zero), or for at least its kind's UnresolvedTTL
	// when that is longer, since such an op expires on its own. The caller keeps retrying the same
	// logical ID forever otherwise (observed on a live hive: one Unknown op,
	// 175 refused retries over six hours), so this is the queue-health hook.
	OnStuck func(op Operation, age time.Duration)
	// OnResolved, when set, is called with the logical ID once an operation
	// leaves the unresolved state: applied, already applied, or reconciled.
	OnResolved func(logicalID string)
	StuckAfter time.Duration
	// UnresolvedTTL bounds, per effect kind, how long a journaled operation
	// may stay Planned/Unknown while Execute keeps refusing retries of it.
	// Past it the refused call expires the operation to NotApplied (see
	// ExpireUnresolved) and reports it resolved, so the stuck alert stops and
	// the caller's NEXT attempt — which runs its own duplicate check first —
	// may proceed. The refused call itself never runs the effect. Nil uses
	// DefaultUnresolvedTTLs; a missing or non-positive entry keeps refusing
	// until an explicit Reconcile.
	UnresolvedTTL map[string]time.Duration
}

// DefaultUnresolvedTTLs returns the per-kind unresolved TTLs a Boundary uses
// when UnresolvedTTL is nil. Issue creates are listed because every issue
// create caller searches for an existing twin before it reaches Execute, so
// an Unknown create that is still refused an hour later was never found and
// a fresh attempt cannot duplicate a visible issue. Without this an advisory
// issue create left Unknown by an ambiguous response stayed refused and
// reported stuck forever (hivecommons/hive#17693).
//
// Issue comments are listed for the same reason: Client.CreateIssueComment
// already expires its Unknown op after effects.DefaultUnresolvedTTL through
// ExecuteReconciling, but the automerge and forge-sweep comment paths call
// plain Execute, and each of them checks for its per-head marker comment
// before posting. An Unknown comment from one of those paths was refused,
// never posted and reported stuck forever (hivecommons/hive#22440). Listing
// the kind also holds the stuck report until that TTL, so a comment the
// caller's own reconciliation resolves on its next attempt is not reported.
//
// Label mutations are listed because they are idempotent: adding a label the
// item already carries, or removing one it does not, leaves the same end
// state, so the worst a retry after expiry can do is repeat a no-op. The
// Client label paths already expire through reconcileLabelMutation, but only
// after the boundary had refused the retry and reported it stuck at
// DefaultStuckAfter, and the automerge fork ok-to-test label calls plain
// Execute with no expiry of its own, so its Unknown op stayed refused and
// reported forever (hivecommons/hive#22958).
//
// Review submissions are listed because both review_submit callers (the
// auto-merge self-approval and the review relay) already run them through
// effects.ExecuteReconciling with effects.DefaultUnresolvedTTL and an
// observing reconciler (observeReviewSubmit), so an Unknown review the
// caller's next attempt would settle on its own was nevertheless reported
// stuck at DefaultStuckAfter — thirty minutes inside the caller's own TTL —
// and filed a fleet issue for a condition the boundary clears by itself
// (hivecommons/hive#27122). A retry after expiry re-observes external state
// first: a review that actually landed is reconciled Applied and replays as
// idempotent success, so the expiry cannot duplicate it.
//
// Branch updates are listed because every branch_update caller settles an
// Unknown op from the live ref on the same call that was refused, but the
// boundary reports before the caller gets to: a caller retrying hourly was
// reported stuck on each retry of an op it then resolved
// (hivecommons/hive#27521). A retry after expiry is safe: update-branch on a
// current branch is refused rather than merged twice, and an integration
// promotion is a compare-and-swap on the destination's expected SHA.
func DefaultUnresolvedTTLs() map[string]time.Duration {
	return map[string]time.Duration{
		effects.KindIssueCreate:   effects.DefaultUnresolvedTTL,
		effects.KindIssueComment:  effects.DefaultUnresolvedTTL,
		effects.KindLabelMutation: effects.DefaultUnresolvedTTL,
		effects.KindReviewSubmit:  effects.DefaultUnresolvedTTL,
		effects.KindBranchUpdate:  effects.DefaultUnresolvedTTL,
	}
}

func (b *Boundary) unresolvedTTL(kind string) time.Duration {
	ttls := b.UnresolvedTTL
	if ttls == nil {
		ttls = DefaultUnresolvedTTLs()
	}
	return ttls[kind]
}

// ExecuteJournaled preserves legacy Execute's off-mode passthrough while
// providing an explicit fail-closed contract for new journal-required effects.
func (b *Boundary) ExecuteJournaled(ctx context.Context, claim effects.Claim, effect func(context.Context) (effects.Result, error)) (effects.Result, error) {
	if b == nil {
		return effects.Result{}, fmt.Errorf("%w: mutation journal unavailable", effects.ErrDenied)
	}
	frozen := *b
	if b.Mode != nil {
		frozen.Executor.Mode = b.Mode()
	}
	frozen.Mode = nil
	if !JournalingEnabled(frozen.Executor.Mode) || frozen.Executor.Ledger == nil || frozen.Executor.Journal == nil ||
		frozen.Executor.Journal.path == "" {
		return effects.Result{}, fmt.Errorf("%w: active persistent mutation journal required", effects.ErrDenied)
	}
	invoked := false
	out, err := frozen.Execute(ctx, claim, func(ctx context.Context) (effects.Result, error) {
		invoked = true
		if err := frozen.Executor.Journal.syncPersistentContext(ctx); err != nil {
			return effects.Result{}, effects.NotApplied(fmt.Errorf("syncing mutation intent before effect: %w", err))
		}
		return effect(ctx)
	})
	if invoked || err == nil || out.Provenance != "" {
		if syncErr := frozen.Executor.Journal.syncPersistentContext(ctx); syncErr != nil {
			return out, fmt.Errorf("mutation journal acknowledgement not synced: %w (execution: %v)", syncErr, err)
		}
	}
	return out, err
}

func (b *Boundary) Execute(ctx context.Context, claim effects.Claim, effect func(context.Context) (effects.Result, error)) (effects.Result, error) {
	if b == nil {
		return effect(ctx)
	}
	executor := b.Executor
	if b.Mode != nil {
		executor.Mode = b.Mode()
	}
	if b.Stats != nil {
		b.Stats.SetMode(executor.Mode)
	}
	if !JournalingEnabled(executor.Mode) {
		return effect(ctx)
	}
	if err := claim.Validate(); err != nil {
		return effects.Result{}, fmt.Errorf("%w: invalid mutation claim: %v", effects.ErrDenied, err)
	}
	if executor.Ledger == nil || executor.Journal == nil {
		return effects.Result{}, fmt.Errorf("mutation boundary requires a ledger and journal when mode is enabled")
	}
	_ = RepoClaim(claim.Repo).Key()
	holder := strings.TrimSpace(claim.Actor)
	if holder == "" {
		holder = strings.TrimSpace(b.Holder)
	}
	if holder == "" {
		holder = "hive"
	}
	ttl := b.TTL
	if ttl <= 0 {
		ttl = defaultBoundaryTTL
	}
	now := executor.now()
	mclaim := TaskClaim(claim.Repo, claimSubject(claim))
	entry, acquireErr := executor.Ledger.Acquire(mclaim, holder, ttl, now)
	if acquireErr != nil {
		if FencingEnabled(executor.Mode) {
			if b.Stats != nil {
				b.Stats.IncDenied()
			}
			return effects.Result{}, fmt.Errorf("%w: %v", effects.ErrDenied, acquireErr)
		}
		if b.Logger != nil {
			b.Logger.Warn("shadow fence would have denied external mutation",
				"repo", claim.Repo, "kind", claim.Kind, "target", claim.Target, "error", acquireErr)
		}
		if b.Stats != nil {
			b.Stats.IncFenced()
		}
		entry = Entry{Claim: mclaim, Holder: holder, Epoch: 0}
	}
	mutEffect := boundaryEffect(claim)
	var out effects.Result
	run := func() (string, error) {
		res, err := effect(ctx)
		out = res
		return res.Provenance, err
	}
	// Hold the claim through observation and any replay, releasing on every
	// exit so a failed lookup cannot monopolize its writer slot (per target
	// under TargetWriterScope, so only that item would wait).
	defer b.release(executor, claim, mclaim, entry)
	op, execErr := executor.ExecuteContext(ctx, mutEffect, entry.Epoch, holder, run)
	if errors.Is(execErr, ErrAlreadyApplied) && claim.Kind == effects.KindLabelMutation && claim.ObserveApplied != nil {
		state, err := claim.ObserveApplied(ctx)
		if err != nil {
			return out, fmt.Errorf("observing already-applied label mutation: %w", err)
		}
		if b.Logger != nil {
			b.Logger.Info("observed already-applied label mutation", "repo", claim.Repo,
				"kind", claim.Kind, "target", claim.Target, "applied", state.Applied)
		}
		if !state.Applied {
			if err := executor.Ledger.ValidateEpoch(mclaim.Key(), entry.Epoch, executor.now()); err != nil {
				if FencingEnabled(executor.Mode) {
					if b.Stats != nil {
						b.Stats.IncDenied()
					}
					return out, fmt.Errorf("%w: %v", effects.ErrDenied, err)
				}
				if b.Logger != nil {
					b.Logger.Warn("shadow fence would have denied label replay",
						"repo", claim.Repo, "kind", claim.Kind, "target", claim.Target, "error", err)
				}
				if b.Stats != nil {
					b.Stats.IncFenced()
				}
			}
			if err := executor.Journal.reopenLabelContext(ctx, op, executor.now()); err != nil {
				return out, err
			}
			op, execErr = executor.ExecuteContext(ctx, mutEffect, entry.Epoch, holder, run)
		}
	}
	logicalID := mutEffect.LogicalID()
	if execErr != nil {
		if errors.Is(execErr, ErrAlreadyApplied) {
			b.noteResolved(logicalID)
			// The journal says this exact effect already happened. Label
			// writes with an observer have also verified the current state.
			// Return idempotent success with the recorded provenance (Execute returns the
			// journaled operation on a replay) rather than an error that a
			// retry loop would replay forever.
			out.Provenance = op.Result
			if b.Logger != nil {
				b.Logger.Info("external mutation already applied; treating as idempotent success",
					"repo", claim.Repo, "kind", claim.Kind, "target", claim.Target)
			}
			return out, nil
		}
		if errors.Is(execErr, ErrClaimHeld) || errors.Is(execErr, ErrStaleEpoch) {
			if b.Stats != nil {
				b.Stats.IncDenied()
			}
			return out, fmt.Errorf("%w: %v", effects.ErrDenied, execErr)
		}
		if errors.Is(execErr, ErrNeedsReconciliation) {
			if b.expireRefused(ctx, claim) {
				b.noteResolved(logicalID)
				return out, fmt.Errorf("%w: %w: %w", effects.ErrNeedsReconciliation, execErr, effects.ErrUnresolvedExpired)
			}
			b.noteStuck(executor, logicalID)
			return out, fmt.Errorf("%w: %w", effects.ErrNeedsReconciliation, execErr)
		}
		return out, execErr
	}
	if b.Stats != nil && op.LogicalID != "" {
		b.Stats.IncJournaled()
	}
	b.noteResolved(logicalID)
	return out, nil
}

// noteStuck reports the unresolved operation behind a refused retry through
// OnStuck once it has been unresolved for StuckAfter, or for its kind's
// unresolved TTL when that is longer.
func (b *Boundary) noteStuck(executor Executor, logicalID string) {
	if b.OnStuck == nil || executor.Journal == nil {
		return
	}
	op, ok := executor.Journal.Get(logicalID)
	if !ok || (op.Status != StatusUnknown && op.Status != StatusPlanned) {
		return
	}
	after := b.StuckAfter
	if after <= 0 {
		after = DefaultStuckAfter
	}
	// A kind with an unresolved TTL is not stuck while it is inside that TTL:
	// the first refused retry past it expires the op (expireRefused runs
	// before this), so only an op still refused after its TTL - the expiry
	// itself failed - needs an operator. Reporting it earlier filed a fleet
	// issue for every issue create whose caller retried between StuckAfter
	// and the TTL, a condition the boundary clears on its own.
	if ttl := b.unresolvedTTL(op.Effect.Kind); ttl > after {
		after = ttl
	}
	age := executor.now().Sub(op.UpdatedAt)
	if age < after {
		return
	}
	b.OnStuck(op, age)
}

// expireRefused expires claim's refused operation to NotApplied once it has
// been unresolved for longer than its kind's UnresolvedTTL. It never runs the
// effect: the retry is left to the caller's next attempt.
func (b *Boundary) expireRefused(ctx context.Context, claim effects.Claim) bool {
	ttl := b.unresolvedTTL(claim.Kind)
	if ttl <= 0 {
		return false
	}
	expired, err := b.ExpireUnresolved(ctx, claim, ttl)
	if err != nil {
		if b.Logger != nil {
			b.Logger.Warn("expiring unresolved external mutation failed",
				"repo", claim.Repo, "kind", claim.Kind, "target", claim.Target, "error", err)
		}
		return false
	}
	return expired
}

func (b *Boundary) noteResolved(logicalID string) {
	if b.OnResolved != nil && logicalID != "" {
		b.OnResolved(logicalID)
	}
}

// Reconcile resolves the journaled operation for claim from an authoritative
// observation of external state (effects.Reconciler): Applied records the
// found effect without repeating it, !Applied authorizes the same logical
// operation to retry. Off mode journals nothing, so there is nothing to do.
func (b *Boundary) Reconcile(ctx context.Context, claim effects.Claim, state effects.ExternalState) error {
	if b == nil {
		return nil
	}
	executor := b.Executor
	if b.Mode != nil {
		executor.Mode = b.Mode()
	}
	if !JournalingEnabled(executor.Mode) {
		return nil
	}
	if err := claim.Validate(); err != nil {
		return fmt.Errorf("invalid mutation claim: %v", err)
	}
	if executor.Journal == nil {
		return fmt.Errorf("mutation boundary requires a journal when mode is enabled")
	}
	ctx, cancel := journalResolutionContext(ctx)
	defer cancel()
	op, err := executor.Journal.ReconcileContext(ctx, boundaryEffect(claim).LogicalID(), ExternalState{
		Known:   true,
		Applied: state.Applied,
		Result:  state.Provenance,
	}, executor.now())
	if err == nil && op.Status != StatusUnknown && op.Status != StatusPlanned {
		b.noteResolved(op.LogicalID)
	}
	return err
}

// journalResolutionTimeout bounds the journal write that records a
// reconciliation or expiry: one wait for the in-process writer slot plus one
// bounded wait for the cross-process lock.
const journalResolutionTimeout = 2 * DefaultJournalLockTimeout

// journalResolutionContext detaches the journal write that resolves an
// unresolved operation from the caller's deadline and gives it its own bound.
// Callers reach Reconcile at the END of an attempt, after the external read
// that observed the item; that read (and any queueing ahead of it) can spend
// nearly all of the attempt's budget, so writing the observation under the
// inherited deadline failed with "context deadline exceeded", discarded the
// observation and left the operation Planned for the next attempt to repeat
// verbatim — every retry until the entry aged out (hivecommons/hive#16389).
func journalResolutionContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), journalResolutionTimeout)
}

// ExpireUnresolved implements effects.Expirer: when claim's journaled
// operation is still Planned or Unknown and its last transition is older
// than ttl, it is reconciled to NotApplied so the same logical operation may
// be attempted again. A Known external observation (Reconcile) is always
// preferred; this is for the case where none can be obtained and the entry
// would otherwise fence every retry forever. Off mode journals nothing.
func (b *Boundary) ExpireUnresolved(ctx context.Context, claim effects.Claim, ttl time.Duration) (bool, error) {
	if b == nil || ttl <= 0 {
		return false, nil
	}
	executor := b.Executor
	if b.Mode != nil {
		executor.Mode = b.Mode()
	}
	if !JournalingEnabled(executor.Mode) {
		return false, nil
	}
	if err := claim.Validate(); err != nil {
		return false, fmt.Errorf("invalid mutation claim: %v", err)
	}
	if executor.Journal == nil {
		return false, fmt.Errorf("mutation boundary requires a journal when mode is enabled")
	}
	id := boundaryEffect(claim).LogicalID()
	op, ok := executor.Journal.Get(id)
	if !ok || (op.Status != StatusPlanned && op.Status != StatusUnknown) {
		return false, nil
	}
	now := executor.now()
	if now.Sub(op.UpdatedAt) < ttl {
		return false, nil
	}
	ctx, cancel := journalResolutionContext(ctx)
	defer cancel()
	if _, err := executor.Journal.ReconcileContext(ctx, id, ExternalState{Known: true, Applied: false}, now); err != nil {
		return false, err
	}
	if b.Logger != nil {
		b.Logger.Warn("external mutation unresolved past TTL; expired to not-applied so a retry may proceed",
			"repo", claim.Repo, "kind", claim.Kind, "target", claim.Target,
			"status", op.Status, "age", now.Sub(op.UpdatedAt).String())
	}
	return true, nil
}

// LookupApplied implements effects.Lookup: it reports claim's journaled
// provenance when the SAME logical ID Execute would derive is already
// Applied. It reads only; it never acquires the ledger claim, journals an
// attempt or runs the effect. Off mode journals nothing, so nothing is found.
func (b *Boundary) LookupApplied(_ context.Context, claim effects.Claim) (effects.Result, bool) {
	if b == nil {
		return effects.Result{}, false
	}
	executor := b.Executor
	if b.Mode != nil {
		executor.Mode = b.Mode()
	}
	if !JournalingEnabled(executor.Mode) || executor.Journal == nil || claim.Validate() != nil {
		return effects.Result{}, false
	}
	op, ok := executor.Journal.Get(boundaryEffect(claim).LogicalID())
	if !ok || op.Status != StatusApplied {
		return effects.Result{}, false
	}
	return effects.Result{Provenance: op.Result}, true
}

// boundaryEffect is the journaled description of claim's external effect;
// Execute and Reconcile must derive the SAME logical ID from it.
func boundaryEffect(claim effects.Claim) Effect {
	mclaim := TaskClaim(claim.Repo, claimSubject(claim))
	inputs := map[string]string{
		"repo":   claim.Repo,
		"kind":   claim.Kind,
		"target": claim.Target,
	}
	for k, v := range claim.Inputs {
		inputs[k] = v
	}
	return Effect{
		OutcomeKey:        claim.Repo + "@mutation",
		DesiredGeneration: 1,
		Transition:        "external." + claim.Kind,
		Subject:           mclaim.Subject,
		ClaimKey:          mclaim.Key(),
		Kind:              claim.Kind,
		Inputs:            inputs,
	}
}

func (b *Boundary) release(executor Executor, claim effects.Claim, mclaim Claim, entry Entry) {
	if entry.Epoch == 0 {
		return
	}
	if _, err := executor.Ledger.Release(mclaim.Key(), entry.Epoch, executor.now()); err != nil && b.Logger != nil {
		b.Logger.Warn("mutation claim release failed", "repo", claim.Repo, "kind", claim.Kind, "target", claim.Target, "error", err)
	}
}

func claimSubject(claim effects.Claim) string {
	return claim.Repo + "#" + claim.Kind + "/" + claim.Target
}
