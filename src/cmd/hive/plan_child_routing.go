package main

import (
	"log/slog"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/agentparse"
	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/planning"
)

// Plan-child governor sweep (hivecommons/hive#24362).
//
// planning.Decompose writes an approved plan's children only into the
// architect's bead store. Every agent has its own ledger and the only consumer
// of Store.Ready() is `bd ready`, which resolves the caller's own store, so no
// worker can ever claim an architect-owned child: /api/plan reported
// "executing 0/N" forever while docs/planning-intelligence.md promised the
// fleet could claim them.
//
// This sweep closes that gap once per eval cycle:
//
//  1. Draw candidates from Store.Ready("") in each source store. Ready("") is
//     the deliberate all-actor call: plan children are created with actor
//     "architect", so an actor-scoped Ready would hide them. Ready also applies
//     the plan gate and dependency resolution the sweep must respect, so a
//     child is only a candidate when its epic is approved IN THAT STORE and
//     every depends_on target is already done/closed.
//  2. Filter to agent_suitable, un-routed plan children.
//  3. Pick an eligible worker and copy the child into that worker's store via
//     planning.RoutePlanChild. The copy carries plan_route=approved so the
//     target's `bd ready` releases it without a local epic.
//  4. Revoke copies whose origin plan left "approved" (reject/re-decompose), so
//     the plan-review gate keeps holding after routing.
//
// The sweep is idempotent: the origin child is marked plan_routed_to and is
// never routed again. It routes at most one child per target per cycle and
// skips a target that already holds an open routed child, so one idle agent is
// not handed a whole plan in a single tick.
const (
	// planChildRoutingEnv is the kill switch's env override. Config
	// `planning.child_routing: false` is the durable form; this is the
	// emergency lever that needs no config write.
	planChildRoutingEnv = "HIVE_PLAN_CHILD_ROUTING"
	// maxOpenRoutedPerTarget is the "at capacity" threshold for a target: one
	// claimable routed child at a time. The agent can only run one turn
	// anyway; this also stops a single idle agent receiving an entire plan.
	maxOpenRoutedPerTarget = 1
)

// planRoutingTarget is one agent eligible to receive routed plan children.
type planRoutingTarget struct {
	Agent string
	Store *beads.Store
	// Load is the number of open/in-progress routed copies already in the
	// target's store.
	Load int
}

// runPlanChildRoutingSweep is the eval-cycle entry point.
func runPlanChildRoutingSweep(
	cfg *config.Config,
	stores map[string]*beads.Store,
	agentMgr crux.Runtime,
	dashSrv *dashboard.Server,
	logger *slog.Logger,
	now time.Time,
) {
	if cfg == nil || len(stores) == 0 || agentMgr == nil || logger == nil {
		return
	}
	if !cfg.Planning.ChildRoutingEnabled(inferACMMLevel(cfg)) {
		return
	}
	if planChildRoutingEnvDisabled(os.Getenv) {
		logger.Debug("plan child routing disabled by env", "env", planChildRoutingEnv)
		return
	}

	// 1. Re-gate copies whose origin plan is no longer approved. This runs even
	// when no target is available: a rejected plan must stop releasing work.
	revokeRoutedPlanChildren(stores, dashSrv, logger)

	statuses := agentMgr.AllStatuses()
	targets := planRoutingTargets(stores, statuses)
	if len(targets) == 0 {
		if deferred := countRoutableCandidates(stores); deferred > 0 {
			logger.Info("plan child routing: no eligible agent; children left open", "deferred", deferred)
		}
		return
	}

	routed, deferred := 0, 0
	for _, name := range sortedStoreNames(stores) {
		store := stores[name]
		if store == nil {
			continue
		}
		for _, bead := range store.Ready("") {
			if bead == nil {
				continue
			}
			epicID := bead.Meta(planning.MetaParentEpic)
			if epicID == "" {
				continue // ordinary bead, not a plan child
			}
			if bead.Meta(planning.MetaOriginBead) != "" {
				continue // already a routed copy
			}
			if bead.Meta(planning.MetaRoutedTo) != "" {
				continue // already routed; idempotence
			}
			if bead.Meta(planning.MetaExecution) != agentparse.ExecutionAgentSuitable {
				continue // human_required steps stay with a person
			}

			target := chooseRoutingTarget(targets, name)
			if target == nil {
				deferred++
				continue
			}
			copyBead, err := planning.RoutePlanChild(store, epicID, bead, target.Store, target.Agent, name, now)
			if err != nil {
				logger.Warn("plan child routing: route failed",
					"agent", name, "epic", epicID, "child", bead.ID, "target", target.Agent, "error", err)
				deferred++
				continue
			}
			target.Load++
			routed++
			if dashSrv != nil {
				dashSrv.AuditLog("planning", "plan_child_routed",
					"epic="+epicID+" child="+bead.ID+" copy="+copyBead.ID+" target="+target.Agent, target.Agent)
			}
			logger.Info("plan child routed",
				"epic", epicID, "child", bead.ID, "copy", copyBead.ID,
				"from", name, "target", target.Agent)
		}
	}
	if deferred > 0 {
		// One summary line per cycle, not one per child: a busy fleet with a
		// large plan should not flood the log.
		logger.Info("plan child routing: children left open for a later cycle", "deferred", deferred, "routed", routed)
	}
}

// planRoutingTargets builds the eligible target set from agent snapshots and
// the bead stores. Eligibility reuses the runtime's own availability seams:
// Paused / OperatorStopped / State, plus Process.TurnInFlight (the same busy
// signal the dashboard and reviewer autoscaler use). Only worker-role agents
// with their own ledger are targets; the architect (which owns the origin
// children) is never a target.
func planRoutingTargets(stores map[string]*beads.Store, statuses map[string]*crux.Process) []planRoutingTarget {
	var targets []planRoutingTarget
	for name, status := range statuses {
		if name == planning.ArchitectAgentName || status == nil {
			continue
		}
		store, ok := stores[name]
		if !ok || store == nil {
			continue // no ledger of its own: cannot claim
		}
		if status.Paused || status.OperatorStopped {
			continue
		}
		if status.State == crux.StateStopped || status.State == crux.StateFailed {
			continue
		}
		if status.Config.GetBeadRole() != "worker" {
			continue
		}
		if status.TurnInFlight() {
			continue // at capacity: mid-turn
		}
		targets = append(targets, planRoutingTarget{Agent: name, Store: store, Load: openRoutedChildren(store)})
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].Agent < targets[j].Agent })
	return targets
}

// chooseRoutingTarget picks the least-loaded eligible target, excluding the
// origin store (routing a child to the store that already holds it is a no-op)
// and any target already at maxOpenRoutedPerTarget. Ties break by name so the
// choice is deterministic.
func chooseRoutingTarget(targets []planRoutingTarget, originAgent string) *planRoutingTarget {
	var best *planRoutingTarget
	for i := range targets {
		t := &targets[i]
		if t.Agent == originAgent || t.Store == nil || t.Load >= maxOpenRoutedPerTarget {
			continue
		}
		if best == nil || t.Load < best.Load || (t.Load == best.Load && t.Agent < best.Agent) {
			best = t
		}
	}
	return best
}

// openRoutedChildren counts open/in-progress routed copies in a store.
func openRoutedChildren(store *beads.Store) int {
	if store == nil {
		return 0
	}
	n := 0
	store.ReadEach(beads.ListFilter{}, func(b *beads.Bead) {
		if b.Meta(planning.MetaOriginBead) == "" {
			return
		}
		if b.Status == beads.StatusOpen || b.Status == beads.StatusInProgress {
			n++
		}
	})
	return n
}

// countRoutableCandidates counts children the sweep would route if a target
// existed, for the observable "no eligible agent" line.
func countRoutableCandidates(stores map[string]*beads.Store) int {
	n := 0
	for _, name := range sortedStoreNames(stores) {
		store := stores[name]
		if store == nil {
			continue
		}
		for _, b := range store.Ready("") {
			if b == nil || b.Meta(planning.MetaParentEpic) == "" {
				continue
			}
			if b.Meta(planning.MetaOriginBead) != "" || b.Meta(planning.MetaRoutedTo) != "" {
				continue
			}
			if b.Meta(planning.MetaExecution) == agentparse.ExecutionAgentSuitable {
				n++
			}
		}
	}
	return n
}

// revokeRoutedPlanChildren re-gates copies whose origin plan left "approved".
// Revocation is idempotent (RevokeRoutedChild returns false once plan_route is
// gone), so the audit line fires once per copy, not once per cycle.
func revokeRoutedPlanChildren(stores map[string]*beads.Store, dashSrv *dashboard.Server, logger *slog.Logger) {
	type copyRef struct {
		id          string
		epicID      string
		originStore string
		originChild string
		status      beads.Status
	}
	for _, name := range sortedStoreNames(stores) {
		store := stores[name]
		if store == nil {
			continue
		}
		var refs []copyRef
		store.ReadEach(beads.ListFilter{}, func(b *beads.Bead) {
			if b.Meta(planning.MetaOriginBead) == "" || b.Meta(planning.MetaPlanRoute) == "" {
				return
			}
			refs = append(refs, copyRef{
				id:          b.ID,
				epicID:      b.Meta(planning.MetaParentEpic),
				originStore: b.Meta(planning.MetaOriginStore),
				originChild: b.Meta(planning.MetaOriginBead),
				status:      b.Status,
			})
		})
		for _, ref := range refs {
			if planOriginApproved(stores, ref.originStore, ref.epicID) {
				continue
			}
			revoked, err := planning.RevokeRoutedChild(store, ref.id)
			if err != nil {
				logger.Warn("plan child routing: revoke failed", "agent", name, "copy", ref.id, "error", err)
				continue
			}
			if !revoked {
				continue
			}
			// A still-open copy must not remain claimable after the plan was
			// rejected: close it. Once it can no longer be claimed, clear the
			// origin's routing markers so a later re-approval can route again.
			// An in-progress copy is left to finish (its origin markers stay
			// set, so the step is not routed a second time).
			if ref.status == beads.StatusOpen {
				if err := store.Close(ref.id); err != nil {
					logger.Warn("plan child routing: closing revoked copy failed", "copy", ref.id, "error", err)
				} else if originStore := originStoreFor(stores, ref.originStore, ref.epicID); originStore != nil {
					if err := planning.ClearOriginRouting(originStore, ref.originChild); err != nil {
						logger.Warn("plan child routing: clearing origin routing failed", "child", ref.originChild, "error", err)
					}
				}
			}
			if dashSrv != nil {
				dashSrv.AuditLog("planning", "plan_child_unrouted",
					"epic="+ref.epicID+" copy="+ref.id+" target="+name, name)
			}
			logger.Info("plan child routed copy re-gated", "epic", ref.epicID, "copy", ref.id, "agent", name)
		}
	}
}

// originStoreFor resolves the store named by a copy's origin_store marker,
// falling back to a cross-store epic lookup.
func originStoreFor(stores map[string]*beads.Store, originStore, epicID string) *beads.Store {
	if store := stores[originStore]; store != nil {
		return store
	}
	store, _ := planning.FindEpicStore(stores, epicID)
	return store
}

// planOriginApproved reports whether epicID is an epic with
// plan_status=approved in the named origin store (falling back to a cross-store
// lookup when the marker is missing).
func planOriginApproved(stores map[string]*beads.Store, originStore, epicID string) bool {
	if epicID == "" {
		return false
	}
	store := stores[originStore]
	if store == nil {
		store, _ = planning.FindEpicStore(stores, epicID)
	}
	if store == nil {
		return false
	}
	epic, err := store.Get(epicID)
	if err != nil || epic.Type != beads.TypeEpic {
		return false
	}
	return epic.Meta(planning.MetaPlanStatus) == planning.PlanStatusApproved
}

// planChildRoutingEnvDisabled is the emergency kill switch. Config
// `planning.child_routing: false` is the durable form.
func planChildRoutingEnvDisabled(getenv func(string) string) bool {
	switch strings.ToLower(strings.TrimSpace(getenv(planChildRoutingEnv))) {
	case "0", "false", "off", "no":
		return true
	}
	return false
}

// sortedStoreNames gives deterministic iteration order.
func sortedStoreNames(stores map[string]*beads.Store) []string {
	names := make([]string, 0, len(stores))
	for name := range stores {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
