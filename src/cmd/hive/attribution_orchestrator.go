package main

import (
	"github.com/hivecommons/hive/crux"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/modelfamily"
)

// attributionUnknown is the value recorded for an Orchestrator run's planner
// or executor when the agent's agy settings do not say: never a guess.
const attributionUnknown = "unknown"

// agyOrchestratorPairReader is the in-process manager's read of an agent's
// saved agy planner and executor. It is not on crux.Runtime: a sidecar
// runtime does not offer it, and the pair is then recorded as unknown.
type agyOrchestratorPairReader interface {
	AgyOrchestratorPair(agentName string) (crux.AgyOrchestratorPair, bool)
}

// applyAgyOrchestratorPair records the planner and executor of an agy
// Orchestrator run on meta (hivecommons/hive#23583). The Orchestrator id in
// meta.Model does not name the two models the run used; agy keeps them in the
// agent's saved settings, so readPair reads them from the agent HOME. A
// planner or executor that cannot be read is recorded as "unknown", so stats
// and review-independence checks see an Orchestrator run with an unknown pair
// rather than a gemini-only run. Any other backend or model is left alone.
// readPair may be nil (the agent is unknown to the manager).
func applyAgyOrchestratorPair(meta *github.InvocationMeta, readPair func() (crux.AgyOrchestratorPair, bool)) {
	if meta == nil || meta.Backend != "agy" || !modelfamily.IsOrchestrator(meta.Model) {
		return
	}
	var pair crux.AgyOrchestratorPair
	if readPair != nil {
		pair, _ = readPair()
	}
	meta.OrchestratorPlannerModel = orUnknown(pair.PlannerModel)
	meta.OrchestratorExecutorModel = orUnknown(pair.ExecutorModel)
	meta.OrchestratorPlannerEffort = pair.PlannerEffort
	meta.OrchestratorExecutorEffort = pair.ExecutorEffort
}

func orUnknown(v string) string {
	if v == "" {
		return attributionUnknown
	}
	return v
}
