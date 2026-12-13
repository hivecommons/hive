package main

import (
	"testing"

	"github.com/hivecommons/hive/crux"

	"github.com/hivecommons/hive/pkg/github"
)

func TestApplyAgyOrchestratorPair(t *testing.T) {
	pairOf := func(p crux.AgyOrchestratorPair, ok bool) func() (crux.AgyOrchestratorPair, bool) {
		return func() (crux.AgyOrchestratorPair, bool) { return p, ok }
	}
	for _, tc := range []struct {
		name                    string
		backend, model          string
		read                    func() (crux.AgyOrchestratorPair, bool)
		planner, executor       string
		plannerEff, executorEff string
	}{
		{
			name: "known pair", backend: "agy", model: "gemini-pro-orchestrator-neon",
			read:    pairOf(crux.AgyOrchestratorPair{PlannerModel: "gemini-4-neon", PlannerEffort: "high", ExecutorModel: "gemini-4-hydrogen", ExecutorEffort: "low"}, true),
			planner: "gemini-4-neon", executor: "gemini-4-hydrogen", plannerEff: "high", executorEff: "low",
		},
		{
			name: "mixed pair", backend: "agy", model: "gemini-pro-orchestrator",
			read:    pairOf(crux.AgyOrchestratorPair{PlannerModel: "claude-opus-5-5", ExecutorModel: "gemini-4-hydrogen"}, true),
			planner: "claude-opus-5-5", executor: "gemini-4-hydrogen",
		},
		{
			name: "unreadable settings record unknown", backend: "agy", model: "gemini-pro-orchestrator-argon",
			read:    pairOf(crux.AgyOrchestratorPair{}, true),
			planner: "unknown", executor: "unknown",
		},
		{
			name: "half-read pair keeps the missing side unknown", backend: "agy", model: "gemini-pro-orchestrator-neon",
			read:    pairOf(crux.AgyOrchestratorPair{PlannerModel: "gemini-4-carbon"}, true),
			planner: "gemini-4-carbon", executor: "unknown",
		},
		{
			name: "no reader (sidecar or unknown agent) records unknown", backend: "agy", model: "gemini-pro-orchestrator-neon",
			planner: "unknown", executor: "unknown",
		},
		{
			name: "plain agy model records nothing", backend: "agy", model: "gemini-4-neon-high",
			read: pairOf(crux.AgyOrchestratorPair{PlannerModel: "x", ExecutorModel: "y"}, true),
		},
		{
			name: "other backend records nothing", backend: "claude", model: "gemini-pro-orchestrator-neon",
			read: pairOf(crux.AgyOrchestratorPair{PlannerModel: "x", ExecutorModel: "y"}, true),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			meta := github.InvocationMeta{Agent: "worker", Backend: tc.backend, Model: tc.model}
			applyAgyOrchestratorPair(&meta, tc.read)
			if meta.OrchestratorPlannerModel != tc.planner || meta.OrchestratorExecutorModel != tc.executor ||
				meta.OrchestratorPlannerEffort != tc.plannerEff || meta.OrchestratorExecutorEffort != tc.executorEff {
				t.Fatalf("got planner=%q/%q executor=%q/%q, want %q/%q %q/%q",
					meta.OrchestratorPlannerModel, meta.OrchestratorPlannerEffort,
					meta.OrchestratorExecutorModel, meta.OrchestratorExecutorEffort,
					tc.planner, tc.plannerEff, tc.executor, tc.executorEff)
			}
		})
	}
}

// TestAgyOrchestratorPairTrailer pins the end-to-end shape: an Orchestrator
// run whose pair cannot be read carries a literal unknown in its trailer,
// and that unknown survives parsing.
func TestAgyOrchestratorPairTrailer(t *testing.T) {
	meta := github.InvocationMeta{Agent: "worker", Backend: "agy", Model: "gemini-pro-orchestrator-neon"}
	applyAgyOrchestratorPair(&meta, nil)
	got, ok := github.ParseAttributionTrailer(meta.Trailer())
	if !ok || got.OrchestratorPlannerModel != "unknown" || got.OrchestratorExecutorModel != "unknown" {
		t.Fatalf("parsed %+v (ok=%v), want unknown planner and executor", got, ok)
	}
}
