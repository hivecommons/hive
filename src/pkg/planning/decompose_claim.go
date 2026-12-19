package planning

// The decompose_pending materialization claim: one writer at a time turns a
// requested plan into children, and an abandoned claim is visible and
// reclaimable (hivecommons/hive#25156).

import (
	"errors"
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
// DecomposeClaimStaleAfter is treated as abandoned and taken over.
func ClaimDecompose(store *beads.Store, epicID string) error {
	claimed, _, err := claimDecomposeIfPending(store, epicID)
	if err == nil && !claimed {
		return ErrDecomposeNotPending
	}
	return err
}

// errDecomposeNotRequested aborts the claim update for an epic that carries no
// decompose_pending value at all; nothing is written.
var errDecomposeNotRequested = errors.New("planning: epic was not requested for decomposition")

// claimDecomposeIfPending is ClaimDecompose for a caller that does not know
// whether the epic was requested: it decides from the refreshed on-disk marker
// under the store lock, never from the caller's snapshot. It reports claimed
// when the marker was "true" (or a stale claim) and is now this writer's claim;
// (false, nil) when the epic carries no marker, so there is nothing to claim;
// and ErrDecomposeNotPending when another writer holds a live claim.
//
// abandoned is the stale claim value this writer took over, or "" when it
// claimed a plain-pending epic. A caller that took over an abandoned claim must
// roll back that dead writer's fragment before materializing, or the fragment
// would be adopted as the plan.
func claimDecomposeIfPending(store *beads.Store, epicID string) (claimed bool, abandoned string, err error) {
	now := decomposeNow()
	var prev string
	err = store.UpdateIf(epicID, func(b *beads.Bead) error {
		v := metaString(b, MetaDecomposePending)
		switch {
		case v == "":
			return errDecomposeNotRequested
		case v == "true":
		case strings.HasPrefix(v, decomposeClaimPrefix):
			// One staleness rule for the claim and the ingest's reclaim:
			// if they disagreed, one side would take over a claim the
			// other still honours.
			if !decomposeClaimStale(v, now) {
				return ErrDecomposeNotPending
			}
			prev = v
		default:
			return ErrDecomposeNotPending
		}
		if b.Metadata == nil {
			b.Metadata = map[string]interface{}{}
		}
		b.Metadata[MetaDecomposePending] = decomposeClaimPrefix + now.UTC().Format(time.RFC3339)
		return nil
	})
	if errors.Is(err, errDecomposeNotRequested) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	return true, prev, nil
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
// statement of the rule: ClaimDecompose and ReclaimStaleDecomposeClaim both
// call it.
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
// would stay stuck with no visible state. It reports whether the claim was
// reset; a fresh claim, or any other value, is left alone.
func ReclaimStaleDecomposeClaim(store *beads.Store, epicID string) (bool, error) {
	now := decomposeNow()
	errNotStale := errors.New("claim not stale")
	err := store.UpdateIf(epicID, func(b *beads.Bead) error {
		// Re-checked under the store lock: a writer may have finished or
		// re-claimed since the caller's snapshot. Aborting skips the write.
		if !decomposeClaimStale(metaString(b, MetaDecomposePending), now) {
			return errNotStale
		}
		b.Metadata[MetaDecomposePending] = "true"
		return nil
	})
	if errors.Is(err, errNotStale) {
		return false, nil
	}
	return err == nil, err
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
// DecomposeClaimStaleAfter: its writer died, and until IngestPendingPlans
// reclaims it (which only runs while planning is allowed) nothing else will.
func DecomposeClaimAbandoned(epic *beads.Bead) bool {
	return epic != nil && decomposeClaimStale(epic.Meta(MetaDecomposePending), decomposeNow())
}
