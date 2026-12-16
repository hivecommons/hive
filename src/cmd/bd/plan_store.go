package main

import (
	"os"
	"path/filepath"

	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/planning"
)

// planStoreDirEnv overrides where bd looks for the shared plan store (the
// architect's ledger that holds decomposed epic children).
const planStoreDirEnv = "BD_PLAN_DIR"

// beadsRootBase is the directory name every per-agent store lives under
// (/data/beads/<agent>); the plan store is the architect sibling there.
const beadsRootBase = "beads"

// planStoreDir returns the directory of the plan store for an agent whose own
// store is ownDir, or "" when there is none to consult: BD_PLAN_DIR when set,
// else the architect sibling of a /data/beads/<agent> store. It is "" for the
// architect itself (its own store already is the plan store) and when the
// sibling does not exist.
//
// Decomposed children are written into the architect's store and each agent's
// `bd ready` reads only its own, so before this the children of an approved
// plan were claimable by nobody else (hivecommons/hive#24362).
func planStoreDir(ownDir string) string {
	dir := os.Getenv(planStoreDirEnv)
	if dir == "" {
		if filepath.Base(filepath.Dir(ownDir)) != beadsRootBase {
			return ""
		}
		dir = filepath.Join(filepath.Dir(ownDir), planning.ArchitectAgentName)
	}
	if filepath.Clean(dir) == filepath.Clean(ownDir) {
		return ""
	}
	// #nosec G703 -- dir is the operator-set BD_PLAN_DIR or a fixed sibling of the
	// agent's own store; it is only stat'd for existence and never written.
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return ""
	}
	return dir
}

// openPlanStore opens the plan store for the caller, or returns nil when there
// is none or it cannot be read (the caller's own store still works).
func openPlanStore() *beads.Store {
	dir := planStoreDir(resolveDir())
	if dir == "" {
		return nil
	}
	store, err := beads.NewStore(dir)
	if err != nil {
		return nil
	}
	return store
}

// fleetReady returns the approved agent_suitable plan children from the plan
// store that are not already in own, so `bd ready` can offer them. Plan
// children carry the decomposing actor (architect), so the caller's --actor
// filter is deliberately not applied to them: any agent may claim them.
func fleetReady(own []*beads.Bead) []*beads.Bead {
	plan := openPlanStore()
	if plan == nil {
		return nil
	}
	seen := make(map[string]bool, len(own))
	for _, b := range own {
		seen[b.ID] = true
	}
	var out []*beads.Bead
	for _, b := range planning.FleetReady(plan, "") {
		if !seen[b.ID] {
			out = append(out, b)
		}
	}
	return out
}

// storeFor returns the store holding bead id for READS: the caller's own
// store, else the plan store when the id is a plan child there. It falls back
// to own so the caller reports the usual "not found" error.
func storeFor(own *beads.Store, id string) *beads.Store {
	if _, err := own.Get(id); err == nil {
		return own
	}
	if plan := openPlanStore(); plan != nil {
		if b, err := plan.Get(id); err == nil && b.Meta(planning.MetaParentEpic) != "" {
			return plan
		}
	}
	return own
}

// writeStoreFor is storeFor for update/close: it routes to the plan store only
// for children of an approved plan that are agent_suitable, so the fleet cannot
// alter human_required or unapproved plan children by id. Otherwise it returns
// own and the caller reports "not found".
func writeStoreFor(own *beads.Store, id string) *beads.Store {
	if _, err := own.Get(id); err == nil {
		return own
	}
	if plan := openPlanStore(); plan != nil && planning.FleetWritable(plan, id) {
		return plan
	}
	return own
}

// claimBead claims id in the store that holds it. A plan child is claimed only
// while FleetReady still offers it (so dependency-blocked children are
// refused) and atomically only if still open, so concurrent claimants cannot
// both win.
func claimBead(own *beads.Store, id string) error {
	if _, err := own.Get(id); err == nil {
		return own.Claim(id)
	}
	plan := openPlanStore()
	if plan == nil || !planning.FleetClaimable(plan, id) {
		return own.Claim(id) // reports the usual not-found error
	}
	return plan.ClaimOpen(id)
}
