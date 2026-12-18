package github

import (
	"testing"

	gh "github.com/google/go-github/v72/github"
)

func TestAttributionTrailerRoundTripsOrchestratorPair(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   InvocationMeta
	}{
		{"known pair", InvocationMeta{
			Agent: "worker", Backend: "agy", Model: "gemini-pro-orchestrator-neon",
			OrchestratorPlannerModel: "gemini-4-neon", OrchestratorPlannerEffort: "high",
			OrchestratorExecutorModel: "gemini-4-hydrogen", OrchestratorExecutorEffort: "low",
		}},
		{"mixed pair", InvocationMeta{
			Agent: "worker", Backend: "agy", Model: "gemini-pro-orchestrator",
			OrchestratorPlannerModel:  "claude-opus-5-5",
			OrchestratorExecutorModel: "gemini-4-hydrogen",
		}},
		{"unknown pair", InvocationMeta{
			Agent: "worker", Backend: "agy", Model: "gemini-pro-orchestrator-argon",
			OrchestratorPlannerModel: "unknown", OrchestratorExecutorModel: "unknown",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseAttributionTrailer("body\n\n" + tc.in.Trailer())
			if !ok {
				t.Fatal("expected trailer")
			}
			if got != tc.in {
				t.Fatalf("round trip = %+v, want %+v", got, tc.in)
			}
		})
	}
}

func TestAttributionTrailerWithoutOrchestratorKeysParsesEmpty(t *testing.T) {
	got, ok := ParseAttributionTrailer("-- hive: agent=worker backend=agy model=gemini-pro-orchestrator-neon")
	if !ok {
		t.Fatal("expected trailer")
	}
	if got.OrchestratorPlannerModel != "" || got.OrchestratorExecutorModel != "" {
		t.Fatalf("trailer without orchestrator keys must leave them empty, got %+v", got)
	}
}

func TestOrchestratorPairCarriedOnPullRequest(t *testing.T) {
	meta := InvocationMeta{
		Agent: "worker", Backend: "agy", Model: "gemini-pro-orchestrator-neon",
		OrchestratorPlannerModel: "claude-opus-5-5", OrchestratorPlannerEffort: "high",
		OrchestratorExecutorModel: "unknown",
	}
	pr := pullRequestAttributionRecord("o/r", &gh.PullRequest{Number: gh.Ptr(7)}, meta)
	if pr.HiveOrchestratorPlanner != "claude-opus-5-5" || pr.HiveOrchestratorPlannerEffort != "high" ||
		pr.HiveOrchestratorExecutor != "unknown" || pr.HiveOrchestratorExecutorEffort != "" {
		t.Fatalf("attribution record lost orchestrator pair: %+v", pr)
	}
	got := attributedPRRecordFrom(pr).pullRequest()
	if got.HiveOrchestratorPlanner != pr.HiveOrchestratorPlanner ||
		got.HiveOrchestratorPlannerEffort != pr.HiveOrchestratorPlannerEffort ||
		got.HiveOrchestratorExecutor != pr.HiveOrchestratorExecutor ||
		got.HiveOrchestratorExecutorEffort != pr.HiveOrchestratorExecutorEffort {
		t.Fatalf("history round trip lost orchestrator pair: %+v", got)
	}
}
