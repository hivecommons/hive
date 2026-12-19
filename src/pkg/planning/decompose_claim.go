package planning

// The decompose_pending materialization claim: one writer at a time turns a
// requested plan into children, and an abandoned claim is visible and
// reclaimable (hivecommons/hive#25156).

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/beads"
)

// decomposeClaimPrefix is the value decompose_pending holds while one writer
// is materializing the plan: "claimed:<RFC3339 time>". It is neither "true"
// (so a second writer finds nothing to claim) nor absent (so a crash leaves a
// visible, reclaimable trace instead of a silently un-pending epic).
const decomposeClaimPrefix = "claimed:"

// DecomposeClaimStaleAfter is how long a materialization claim is honoured. A
// plan is turned into children in milliseconds; a claim older than this came
// from a writer that died mid-way and may be taken over.
const DecomposeClaimStaleAfter = 5 * time.Minute

// ErrDecomposeNotPending is returned by ClaimDecompose when the epic is no
// longer decompose_pending: another writer (the daemon ingest or a `bd
// decompose` run) has materialized the plan, or is doing so right now.
var ErrDecomposeNotPending = errors.New("planning: epic is not decompose_pending: already decomposed or being decomposed")

// ErrAlreadyDecomposed is returned when an epic still marked pending already
// has plan children, so materializing a plan again would duplicate them.
var ErrAlreadyDecomposed = errors.New("planning: epic already has plan children")

// ClaimDecompose atomically takes the right to materialize epicID's plan. The
// check that the epic is still "true"-pending and the switch to the claim value
// run inside one locked, cross-process-refreshed store update, so of the daemon
// ingest and a concurrent `bd decompose` exactly one proceeds and the other
// gets ErrDecomposeNotPending (hivecommons/hive#25168). A claim older than
// DecomposeClaimStaleAfter is treated as abandoned and taken over; the
// children its dead writer created are rolled back before ClaimDecompose
// returns, so a caller never has to know a takeover happened. When that
// rollback fails the abandoned claim is put back and the error returned.
func ClaimDecompose(store *beads.Store, epicID string) error {
	claimed, takeover, err := claimDecomposeIfPending(store, epicID)
	if err != nil {
		return err
	}
	if !claimed {
		return ErrDecomposeNotPending
	}
	return rollbackAbandonedClaim(store, epicID, takeover)
}

// errDecomposeNotRequested aborts the claim update for an epic that carries no
// decompose_pending value at all; nothing is written.
var errDecomposeNotRequested = errors.New("planning: epic was not requested for decomposition")

// errAbandonedRollbackFailed wraps a failure to roll back a dead writer's
// fragment after taking over its claim. The abandoned claim is restored, so
// the epic stays stale (and visible as stuck) and the next reclaimer retries
// with the original claim time.
var errAbandonedRollbackFailed = errors.New("planning: rolling back an abandoned decompose claim's fragment failed")

// claimTakeover records what a claim replaced: abandoned is the stale claim
// value taken over ("" when the epic was plain "true"-pending), and held is
// the claim value this writer wrote. Follow-up writes compare the marker with
// held, so they never overwrite a claim another writer took after this one.
type claimTakeover struct {
	abandoned string
	held      string
}

// claimScope says which markers claimDecompose may take: a plain "true"
// marker or an abandoned claim (claimPendingOrStale), or an abandoned claim
// only (claimStaleOnly, the reclaim).
type claimScope bool

const (
	claimPendingOrStale claimScope = false
	claimStaleOnly      claimScope = true
)

// claimDecomposeIfPending takes the materialization claim for a caller that
// does not know whether the epic was requested: it decides from the refreshed
// on-disk marker under the store lock, never from the caller's snapshot. It
// returns claimed=true when the marker was "true" (or a stale claim) and is
// now this writer's claim; claimed=false with a nil error when the epic
// carries no marker, so there is nothing to claim; and ErrDecomposeNotPending
// when another writer holds a live claim. Unlike ClaimDecompose it does not
// roll back a dead writer's fragment: a caller that took over an abandoned
// claim (takeover.abandoned != "") must call rollbackAbandonedClaim before
// materializing, or the fragment would be adopted as the plan.
func claimDecomposeIfPending(store *beads.Store, epicID string) (claimed bool, takeover claimTakeover, err error) {
	return claimDecompose(store, epicID, claimPendingOrStale)
}

// claimDecompose is claimDecomposeIfPending; with claimStaleOnly a plain
// "true" marker is left alone (ErrDecomposeNotPending) and only an abandoned
// claim is taken over.
func claimDecompose(store *beads.Store, epicID string, scope claimScope) (claimed bool, takeover claimTakeover, err error) {
	now := decomposeNow()
	held := decomposeClaimPrefix + now.UTC().Format(time.RFC3339)
	var abandoned string
	err = store.UpdateIf(epicID, func(b *beads.Bead) error {
		v := metaString(b, MetaDecomposePending)
		switch {
		case v == "":
			return errDecomposeNotRequested
		case v == "true":
			if scope == claimStaleOnly {
				return ErrDecomposeNotPending
			}
		case strings.HasPrefix(v, decomposeClaimPrefix):
			// One staleness rule for the claim and the ingest's reclaim:
			// if they disagreed, one side would take over a claim the
			// other still honours.
			if !decomposeClaimStale(v, now) {
				return ErrDecomposeNotPending
			}
			abandoned = v
		default:
			return ErrDecomposeNotPending
		}
		if b.Metadata == nil {
			b.Metadata = map[string]interface{}{}
		}
		b.Metadata[MetaDecomposePending] = held
		return nil
	})
	if errors.Is(err, errDecomposeNotRequested) {
		return false, claimTakeover{}, nil
	}
	if err != nil {
		return false, claimTakeover{}, err
	}
	return true, claimTakeover{abandoned: abandoned, held: held}, nil
}

// setClaimMarkerIfHeld sets decompose_pending to value only while it is still
// held, the claim this writer wrote: if the writer's follow-up work outlived
// DecomposeClaimStaleAfter and another writer took the claim over meanwhile,
// that writer's claim is left alone. It is a variable so tests can stand in
// for a store write that fails after the claim itself succeeded.
var setClaimMarkerIfHeld = func(store *beads.Store, epicID, held, value string) error {
	return store.UpdateIf(epicID, func(b *beads.Bead) error {
		if metaString(b, MetaDecomposePending) != held {
			return nil
		}
		b.Metadata[MetaDecomposePending] = value
		return nil
	})
}

// rollbackAbandonedClaim is the one takeover step every reclaimer runs after
// claimDecompose handed it a takeover (a no-op when nothing was abandoned):
// the children the dead writer created at or after the abandoned claim are its
// fragment, not the plan, so they are detached and closed. If any of them
// cannot be persisted the fragment may still be attached on disk, so the
// takeover is undone: the abandoned claim value goes back on the epic (the
// claim stays stale and visible, and the next reclaimer retries from the same
// claim time) and the error is returned instead of letting the caller build on
// top of it. The restore only replaces this writer's own claim (takeover.held).
func rollbackAbandonedClaim(store *beads.Store, epicID string, takeover claimTakeover) error {
	if takeover.abandoned == "" {
		return nil
	}
	rerr := rollbackAbandonedClaimChildren(store, epicID, takeover.abandoned)
	if rerr == nil {
		return nil
	}
	if serr := setClaimMarkerIfHeld(store, epicID, takeover.held, takeover.abandoned); serr != nil {
		return fmt.Errorf("%w: %v (restoring the abandoned claim also failed: %v)", errAbandonedRollbackFailed, rerr, serr)
	}
	return fmt.Errorf("%w: %v", errAbandonedRollbackFailed, rerr)
}

// ReleaseDecomposeClaim hands a claimed epic back to the pending queue after a
// materialization failed, so the re-kick throttle and attempt cap see it
// again. It only touches an epic that still carries a claim value.
func ReleaseDecomposeClaim(store *beads.Store, epicID string) error {
	return store.UpdateIf(epicID, func(b *beads.Bead) error {
		if !strings.HasPrefix(metaString(b, MetaDecomposePending), decomposeClaimPrefix) {
			return nil
		}
		b.Metadata[MetaDecomposePending] = "true"
		return nil
	})
}

// decomposeClaimStale reports whether v is a claim value older than
// DecomposeClaimStaleAfter (or one whose time does not parse). It is the only
// statement of the rule: claimDecompose (behind ClaimDecompose,
// DecomposeFromOutput and ReclaimStaleDecomposeClaim), the ingest's scan for
// abandoned claims and DecomposeClaimAbandoned all call it.
func decomposeClaimStale(v string, now time.Time) bool {
	if !strings.HasPrefix(v, decomposeClaimPrefix) {
		return false
	}
	at, err := time.Parse(time.RFC3339, strings.TrimPrefix(v, decomposeClaimPrefix))
	return err != nil || now.Sub(at) >= DecomposeClaimStaleAfter
}

// ReclaimStaleDecomposeClaim hands an abandoned claim back to the pending
// queue: a writer that panicked in materializeTasks, or whose
// ReleaseDecomposeClaim failed, leaves decompose_pending at a claim value that
// is neither "true" nor absent. Nothing that keys off DecomposePending (the
// ingest, the label trigger, DecomposeStuck) would see that epic again, so it
// would stay stuck with no visible state. The reclaim takes the stale claim
// over under the store lock, rolls back the dead writer's fragment while it
// holds the claim (so no other writer can materialize in between), and only
// then sets the marker back to "true" (unless another writer has since taken
// the claim over, which keeps it). It reports whether the claim was reset; a fresh claim, or any other value, is left alone. A failed rollback
// leaves the abandoned claim in place and is returned.
func ReclaimStaleDecomposeClaim(store *beads.Store, epicID string) (bool, error) {
	claimed, takeover, err := claimDecompose(store, epicID, claimStaleOnly)
	if errors.Is(err, ErrDecomposeNotPending) || (err == nil && !claimed) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := rollbackAbandonedClaim(store, epicID, takeover); err != nil {
		return false, err
	}
	if err := setClaimMarkerIfHeld(store, epicID, takeover.held, "true"); err != nil {
		return false, err
	}
	return true, nil
}

// DecomposeClaimed reports whether a writer currently holds the
// materialization claim on epic (see ClaimDecompose).
func DecomposeClaimed(epic *beads.Bead) bool {
	return epic != nil && strings.HasPrefix(epic.Meta(MetaDecomposePending), decomposeClaimPrefix)
}

// DecomposeQueued reports whether epic's requested decomposition has not
// finished: it is pending, or a writer holds (or abandoned) the claim. The
// claim reuses the decompose_pending value, so DecomposePending is false for
// its duration; views and sweeps that must not lose sight of a claimed epic
// (the plan list, the PLANNING tile, the auto-approve sweep) use this instead.
func DecomposeQueued(epic *beads.Bead) bool {
	return DecomposePending(epic) || DecomposeClaimed(epic)
}

// DecomposeClaimAbandoned reports whether epic carries a claim older than
// DecomposeClaimStaleAfter: its writer died. It stays so until a reclaimer
// takes it over: IngestPendingPlans (which only runs while planning is
// allowed), or DecomposeFromOutput from `bd decompose` or a dashboard run-plan
// import (which runs whether or not planning is allowed).
func DecomposeClaimAbandoned(epic *beads.Bead) bool {
	return epic != nil && decomposeClaimStale(epic.Meta(MetaDecomposePending), decomposeNow())
}
