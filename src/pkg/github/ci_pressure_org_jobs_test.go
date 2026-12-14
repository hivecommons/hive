package github

import (
	"reflect"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

func TestOrgJobsScanOrder_ActiveFirstDedupedCapped(t *testing.T) {
	got, truncated := orgJobsScanOrder([]string{"org/hive", "docs"}, []string{"other", "hive", "Docs", "more"}, 3)
	if want := []string{"hive", "docs", "other"}; !reflect.DeepEqual(got, want) || !truncated {
		t.Fatalf("got %v truncated %v, want %v truncated", got, truncated, want)
	}
	got, truncated = orgJobsScanOrder([]string{"a"}, []string{"a", "b"}, 5)
	if want := []string{"a", "b"}; !reflect.DeepEqual(got, want) || truncated {
		t.Fatalf("got %v truncated %v, want %v untruncated", got, truncated, want)
	}
}

func TestCountRunJobs(t *testing.T) {
	jobs := []*gh.WorkflowJob{
		{Status: gh.Ptr("in_progress")},
		{Status: gh.Ptr("in_progress")},
		{Status: gh.Ptr("queued")},
		{Status: gh.Ptr("waiting")},
		{Status: gh.Ptr("completed")},
	}
	if r, q := countRunJobs(jobs); r != 2 || q != 2 {
		t.Fatalf("running %d queued %d, want 2 and 2", r, q)
	}
}
