package github

import (
	"testing"

	gh "github.com/google/go-github/v72/github"
)

func TestRunHitTimeLimit(t *testing.T) {
	const said = "The job has exceeded the maximum execution time of 1h0m0s"
	job := func(id int64, conclusion string) *gh.WorkflowJob {
		return &gh.WorkflowJob{ID: gh.Ptr(id), Conclusion: gh.Ptr(conclusion)}
	}
	notes := func(msgs map[int64]string) func(int64) []string {
		return func(id int64) []string {
			if msg, ok := msgs[id]; ok {
				return []string{"another annotation", msg}
			}
			return nil
		}
	}
	cut := []*gh.WorkflowJob{job(1, "cancelled")}
	for _, tc := range []struct {
		name        string
		conclusion  string
		jobs        []*gh.WorkflowJob
		annotations func(int64) []string
		want        bool
	}{
		{"cut off", "cancelled", cut, notes(map[int64]string{1: said}), true},
		{"passed, skipped and neutral jobs beside it", "cancelled", []*gh.WorkflowJob{job(1, "cancelled"), job(2, "success"), job(3, "skipped"), job(4, "neutral")}, notes(map[int64]string{1: said}), true},
		{"the run did not end cancelled", "failure", cut, notes(map[int64]string{1: said}), false},
		{"no way to read annotations", "cancelled", cut, nil, false},
		{"no annotation", "cancelled", cut, notes(nil), false},
		{"a failed job beside it", "cancelled", []*gh.WorkflowJob{job(1, "cancelled"), job(2, "failure")}, notes(map[int64]string{1: said}), false},
		{"only neutral jobs", "cancelled", []*gh.WorkflowJob{job(1, "neutral")}, notes(nil), false},
		{"no jobs", "cancelled", nil, notes(nil), false},
	} {
		if got := runHitTimeLimit(tc.conclusion, tc.jobs, tc.annotations); got != tc.want {
			t.Fatalf("%s: runHitTimeLimit = %v, want %v", tc.name, got, tc.want)
		}
	}
}
