package planning

import (
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/agentparse"
	"github.com/hivecommons/hive/pkg/beads"
)

// Plan-child routing primitives (hivecommons/hive#24362).
//
// Decompose materializes an epic's children in the ARCHITECT's bead store. Each
// agent has its own ledger and `bd ready` only reads the caller's own store, so
// an approved plan's children were never claimable by any worker: /api/plan
// showed "executing 0/N" forever. The governor's plan-child sweep (cmd/hive)
// picks eligible agent-suitable children and calls RoutePlanChild to copy one
// into the target agent's store, staking a stable plan link
// (MetaOriginBead) that ListPlans aggregates across stores.
//
// Why a copy with a routing marker instead of copying the parent epic: a bead
// carrying parent_epic is released only when THAT store holds the epic with
// plan_status=approved (beads.Store.planGated). Copying a minimal parent marker
// would either create a phantom epic that ListPlans/findEpicStore would treat
// as a second plan, or (if the marker were not an epic) still fail planGated.
// Teaching planGated to honor metaPlanRoute keeps the target store free of
// phantom plans and makes the link explicit. Draft plans are never routed:
// RoutePlanChild refuses unless the origin epic is approved in this store, and
// the sweep re-checks that every cycle and revokes copies whose origin plan
// left "approved".

// RoutePlanChild copies an approved plan child into targetAgent's store so the
// target's own `bd ready` can claim it. origin is the store that holds epicID
// and child; target is the claimant's store. It is idempotent: it returns the
// existing routed copy if the origin child is already marked MetaRoutedTo, and
// it refuses to route a child of an epic that is not approved in origin.
//
// Dependencies are NOT copied: the sweep only routes a child whose depends_on
// targets are already done/closed (it draws candidates from Store.Ready("")),
// and copying the IDs would make the target store's dependencyBlocked fail
// closed forever because those IDs do not live there. The origin dependencies
// are recorded as audit metadata instead.
func RoutePlanChild(origin *beads.Store, epicID string, child *beads.Bead, target *beads.Store, targetAgent, originAgent string, now time.Time) (*beads.Bead, error) {
	if origin == nil || target == nil {
		return nil, fmt.Errorf("planning: route needs non-nil origin and target stores")
	}
	if child == nil || child.ID == "" {
		return nil, fmt.Errorf("planning: route needs a child bead")
	}
	if epicID == "" {
		return nil, fmt.Errorf("planning: route needs an epic id")
	}
	epic, err := origin.Get(epicID)
	if err != nil {
		return nil, fmt.Errorf("planning: route epic %s not found: %w", epicID, err)
	}
	if epic.Type != beads.TypeEpic {
		return nil, fmt.Errorf("planning: route epic %s is type %q, not an epic", epicID, epic.Type)
	}
	if epic.Meta(MetaPlanStatus) != PlanStatusApproved {
		return nil, fmt.Errorf("planning: refusing to route child %s of epic %s: plan_status=%q is not approved",
			child.ID, epicID, epic.Meta(MetaPlanStatus))
	}

	// Re-read the origin child under the current state; the caller's snapshot
	// may be stale and another cycle may already have routed it.
	current, err := origin.Get(child.ID)
	if err != nil {
		return nil, fmt.Errorf("planning: route child %s: %w", child.ID, err)
	}
	if current.Meta(MetaParentEpic) != epicID {
		return nil, fmt.Errorf("planning: bead %s is not a child of epic %s", child.ID, epicID)
	}
	if routedTo := current.Meta(MetaRoutedTo); routedTo != "" {
		// Already routed — return the existing copy when we can find it, so a
		// retry is a no-op rather than a duplicate.
		if copyID := current.Meta(MetaRoutedBead); copyID != "" {
			if existing, err := target.Get(copyID); err == nil {
				return existing, nil
			}
		}
		return nil, fmt.Errorf("planning: child %s already routed to %q", child.ID, routedTo)
	}
	if current.Status != beads.StatusOpen {
		return nil, fmt.Errorf("planning: child %s is %s, not open", child.ID, current.Status)
	}
	if exec := current.Meta(MetaExecution); exec != agentparse.ExecutionAgentSuitable {
		return nil, fmt.Errorf("planning: refusing to route child %s: execution=%q is not %q",
			child.ID, exec, agentparse.ExecutionAgentSuitable)
	}

	copyBead, err := target.Create(current.Title, current.Type, current.Priority, targetAgent, "")
	if err != nil {
		return nil, fmt.Errorf("planning: creating routed copy of %s in %s: %w", child.ID, targetAgent, err)
	}

	copied := map[string]string{
		MetaParentEpic:   epicID,
		MetaPlanRoute:    PlanStatusApproved,
		MetaOriginBead:   current.ID,
		MetaOriginStore:  originAgent,
		MetaPlanRoutedAt: now.UTC().Format(time.RFC3339),
	}
	for _, key := range []string{MetaExecution, MetaPlanRef, MetaPlanRepo, MetaPlanRepoRole, MetaPlanWave, MetaVerify} {
		if v := current.Meta(key); v != "" {
			copied[key] = v
		}
	}
	if len(current.DependsOn) > 0 {
		copied["origin_depends_on"] = strings.Join(current.DependsOn, ",")
	}
	for key, value := range copied {
		if err := target.SetMetadata(copyBead.ID, key, value); err != nil {
			rollbackRoutedCopy(target, copyBead.ID)
			return nil, fmt.Errorf("planning: tagging routed copy %s: %w", copyBead.ID, err)
		}
	}

	// Mark the origin LAST: if this fails, the copy must not survive or the
	// next cycle would route the child again.
	if err := origin.SetMetadata(current.ID, MetaRoutedTo, targetAgent); err != nil {
		rollbackRoutedCopy(target, copyBead.ID)
		return nil, fmt.Errorf("planning: marking child %s routed: %w", current.ID, err)
	}
	if err := origin.SetMetadata(current.ID, MetaRoutedBead, copyBead.ID); err != nil {
		rollbackRoutedCopy(target, copyBead.ID)
		_ = origin.UnsetMetadata(current.ID, MetaRoutedTo)
		return nil, fmt.Errorf("planning: recording routed bead on %s: %w", current.ID, err)
	}
	// Non-fatal: the routing markers are already in place and idempotent. The
	// timestamp is audit sugar, not a correctness input.
	_ = origin.SetMetadata(current.ID, MetaRoutedAt, now.UTC().Format(time.RFC3339))
	return copyBead, nil
}

// rollbackRoutedCopy closes a partially-created routed copy so it can never be
// claimed. Best-effort: the error that triggered rollback is the one returned
// to the caller.
func rollbackRoutedCopy(target *beads.Store, copyID string) {
	if target == nil || copyID == "" {
		return
	}
	_ = target.Close(copyID)
}

// RevokeRoutedChild re-gates a routed copy whose origin plan is no longer
// approved. Clearing plan_route makes beads.Store.planGated fall back to the
// fail-closed parent lookup (the epic is not in this store), and the revoked
// marker records why. It is idempotent and returns true only when it changed
// something, so the caller audits once.
func RevokeRoutedChild(store *beads.Store, copyID string) (bool, error) {
	if store == nil || copyID == "" {
		return false, nil
	}
	copyBead, err := store.Get(copyID)
	if err != nil {
		return false, err
	}
	if copyBead.Meta(MetaPlanRoute) == "" {
		return false, nil
	}
	if err := store.UnsetMetadata(copyID, MetaPlanRoute); err != nil {
		return false, fmt.Errorf("planning: revoking routed copy %s: %w", copyID, err)
	}
	// The gate is already re-armed; the marker is observability.
	_ = store.SetMetadata(copyID, MetaPlanRouteRevoked, "true")
	return true, nil
}

// CompleteRoutedChild closes the origin child of the routed copy copyID that
// finished in its target store, so dependent plan steps unblock.
// Store.dependencyBlocked resolves depends_on against the caller's own store
// only, so the origin child is the sole signal its dependents have: leaving it
// open after the copy completed would hold every dependent at "blocked"
// forever and stall the plan after its first wave. The routing markers are
// kept — a closed child can never be routed again (RoutePlanChild refuses
// non-open children), and GetPlanTreeAcross reads them to show the routed
// step's outcome.
//
// copyID scopes the propagation: if the origin child has since been re-routed
// (its plan_routed_bead marker names a different copy), this copy's completion
// is stale and must not close the child out from under the newer routing.
//
// It is idempotent and returns true only when it closed the child, so the
// caller audits once. It returns false without error when there is nothing to
// propagate: the origin child is missing (the plan was re-decomposed and the
// copy is the surviving record of the step), already done/closed, no longer
// marked as routed (its markers were cleared after a revoke — the step must be
// re-done under a re-approved plan, not silently completed), or routed to a
// different copy.
func CompleteRoutedChild(origin *beads.Store, childID, copyID string) (bool, error) {
	if origin == nil || childID == "" {
		return false, nil
	}
	child, err := origin.Get(childID)
	if err != nil {
		return false, nil
	}
	if child.Status == beads.StatusDone || child.Status == beads.StatusClosed {
		return false, nil
	}
	if child.Meta(MetaRoutedTo) == "" {
		return false, nil
	}
	if routedBead := child.Meta(MetaRoutedBead); copyID != "" && routedBead != "" && routedBead != copyID {
		return false, nil // re-routed since: this copy's completion is stale
	}
	if err := origin.Close(childID); err != nil {
		return false, fmt.Errorf("planning: closing origin child %s after routed copy completed: %w", childID, err)
	}
	return true, nil
}

// ClearOriginRouting removes the routing markers that tie childID to copyID
// from the origin child, so a plan that was rejected and later re-approved can
// be routed again. It is the counterpart to revocation and must only be called
// once the previously routed copy can no longer be claimed (it was closed),
// otherwise the same step could be routed twice. copyID scopes the clear: a
// retry loop revisits old revoked copies every cycle, and after a re-route the
// origin's markers belong to the NEW copy — clearing them on the say-so of a
// stale copy would undo the new routing and re-route the step forever.
//
// It is idempotent and returns true only when at least one marker was actually
// removed, so the caller can tell "still to do" from "already cleared" and
// audit once.
func ClearOriginRouting(origin *beads.Store, childID, copyID string) (bool, error) {
	if origin == nil || childID == "" {
		return false, nil
	}
	child, err := origin.Get(childID)
	if err != nil {
		return false, nil // origin child gone: nothing to clear
	}
	if routedBead := child.Meta(MetaRoutedBead); copyID != "" && routedBead != "" && routedBead != copyID {
		return false, nil // re-routed since: the markers are a newer routing's
	}
	changed := false
	for _, key := range []string{MetaRoutedTo, MetaRoutedBead, MetaRoutedAt} {
		if child.Meta(key) == "" {
			continue
		}
		if err := origin.UnsetMetadata(childID, key); err != nil {
			return changed, fmt.Errorf("planning: clearing %s on %s: %w", key, childID, err)
		}
		changed = true
	}
	return changed, nil
}

// FindEpicStore returns the bead store in stores that holds epicID as an epic,
// or (nil, "") when none does. It is the cross-store lookup the routing sweep
// and plan aggregation share.
func FindEpicStore(stores map[string]*beads.Store, epicID string) (*beads.Store, string) {
	if epicID == "" {
		return nil, ""
	}
	names := make([]string, 0, len(stores))
	for name := range stores {
		names = append(names, name)
	}
	// Deterministic pick when an ID somehow exists twice.
	sortStrings(names)
	for _, name := range names {
		store := stores[name]
		if store == nil {
			continue
		}
		if b, err := store.Get(epicID); err == nil && b.Type == beads.TypeEpic {
			return store, name
		}
	}
	return nil, ""
}

// sortStrings is a tiny local insertion sort to keep this file dependency-free
// and deterministic without importing sort at every call site.
func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}
