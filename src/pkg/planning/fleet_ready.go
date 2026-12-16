package planning

import (
	"github.com/hivecommons/hive/crux/agentparse"
	"github.com/hivecommons/hive/pkg/beads"
)

// FleetReady returns the approved plan children in store that any agent may
// claim now: open, unblocked children of an approved epic (store.Ready already
// applies the plan gate and dependency edges) whose execution tag is
// agent_suitable. human_required children and ordinary beads are left out.
//
// Decomposition writes children into the architect's store, and each agent's
// `bd ready` reads only its own store, so without this view the children of an
// approved plan were visible to no one but the architect and never advanced
// (hivecommons/hive#24362). actor narrows the result the same way
// store.Ready(actor) does; "" means every lane.
func FleetReady(store *beads.Store, actor string) []*beads.Bead {
	if store == nil {
		return nil
	}
	var out []*beads.Bead
	for _, b := range store.Ready(actor) {
		if b.Meta(MetaParentEpic) == "" {
			continue
		}
		if b.Meta(MetaExecution) != agentparse.ExecutionAgentSuitable {
			continue
		}
		out = append(out, b)
	}
	return out
}
