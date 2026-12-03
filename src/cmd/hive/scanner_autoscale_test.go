package main

import (
	"reflect"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

func TestScannerDemandKeysExcludesUnworkableIssues(t *testing.T) {
	actionable := &github.ActionableResult{Issues: github.IssueResult{Items: []github.Issue{
		{Repo: "o/r", Number: 1},
		{Repo: "o/r", Number: 2, ClaimedBy: "scanner-2"},
		{Repo: "o/r", Number: 3, IsTracker: true},
		{Repo: "o/r", Number: 4, Labels: []string{"hold"}},
		{Repo: "o/r", Number: 5, Labels: []string{"needs-human"}},
		{Repo: "o/r", Number: 6, Lane: "reviewer"},
		{Repo: "o/r", Number: 7, Lane: "scanner"},
		{Repo: "linear", ExternalID: "LIN-9", SourceType: "linear"},
	}}}
	got := scannerDemandKeys(actionable)
	want := []string{"o/r#1", "o/r#7", "linear:LIN-9"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("demand keys = %v, want %v", got, want)
	}
}

func TestScannerDemandKeysNil(t *testing.T) {
	if got := scannerDemandKeys(nil); got != nil {
		t.Fatalf("nil actionable = %v, want nil", got)
	}
}
