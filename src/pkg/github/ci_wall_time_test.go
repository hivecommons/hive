package github

import (
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

func TestCIWallTimeSpansOneRunAndLeavesReRunsOut(t *testing.T) {
	at := time.Date(2026, 12, 30, 22, 0, 0, 0, time.UTC)
	run := func(name, conclusion string, from, to int) *gh.CheckRun {
		return &gh.CheckRun{Name: gh.Ptr(name), Status: gh.Ptr("completed"), Conclusion: gh.Ptr(conclusion),
			StartedAt: &gh.Timestamp{Time: at.Add(time.Duration(from) * time.Minute)}, CompletedAt: &gh.Timestamp{Time: at.Add(time.Duration(to) * time.Minute)}}
	}
	runs := []*gh.CheckRun{
		run("coverage", "success", 15, 22), run("lint", "success", 0, 2), run("test", "success", 3, 14),
		run("policy", "success", 60, 61), // a label an hour later
		run("docs", "skipped", 0, 50), run("tide", "success", 0, 55),
	}
	if got := ciWallTime(runs); got != 22*time.Minute {
		t.Fatalf("wall time = %s, want 22m", got)
	}
	if got := ciWallTime(nil); got != 0 {
		t.Fatalf("wall time of no runs = %s, want none", got)
	}
}
