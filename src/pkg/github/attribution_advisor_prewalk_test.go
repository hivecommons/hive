package github

import "testing"

func TestAttributionTrailerRoundTripsAdvisorAndPrewalk(t *testing.T) {
	in := InvocationMeta{
		Agent: "scanner", Backend: "omp", Model: "claude-sonnet-5-5", Effort: "high",
		AdvisorModel: "claude-opus-5", AdvisorEffort: "medium",
		PrewalkPlannerModel: "claude-opus-5", PrewalkPlannerEffort: "high",
		PrewalkExecutorModel: "claude-sonnet-5-5", PrewalkExecutorEffort: "low",
	}
	got, ok := ParseAttributionTrailer("body\n\n" + in.Trailer())
	if !ok {
		t.Fatal("expected trailer")
	}
	if got != in {
		t.Fatalf("round trip = %+v, want %+v", got, in)
	}
}

func TestAttributionTrailerWithoutAdvisorParsesAsUnknown(t *testing.T) {
	got, ok := ParseAttributionTrailer("-- hive: agent=scanner backend=claude model=claude-sonnet-5-5 effort=high")
	if !ok {
		t.Fatal("expected trailer")
	}
	if got.AdvisorModel != "" || got.PrewalkPlannerModel != "" || got.PrewalkExecutorModel != "" {
		t.Fatalf("legacy trailer must leave advisor/prewalk empty, got %+v", got)
	}
}

func TestAttributedPRRecordKeepsAdvisorAndPrewalk(t *testing.T) {
	pr := PullRequest{HiveAdvisor: "a", HiveAdvisorEffort: "e", HivePrewalkPlanner: "p",
		HivePrewalkPlannerEffort: "pe", HivePrewalkExecutor: "x", HivePrewalkExecutorEffort: "xe"}
	got := attributedPRRecordFrom(pr).pullRequest()
	if got.HiveAdvisor != "a" || got.HiveAdvisorEffort != "e" || got.HivePrewalkPlanner != "p" ||
		got.HivePrewalkPlannerEffort != "pe" || got.HivePrewalkExecutor != "x" || got.HivePrewalkExecutorEffort != "xe" {
		t.Fatalf("history round trip lost fields: %+v", got)
	}
}
