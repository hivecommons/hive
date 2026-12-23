package github

import (
	"slices"
	"testing"
)

// priorityRankIssues is seven human-filed issues with no priority label of
// the older kind, so the existing rank orders them by the end-user mark and
// then by age: 9, 1, 2, 3, 7, 8, 10.
func priorityRankIssues() []Issue {
	return []Issue{
		{Repo: "acme/widgets", Number: 1, Author: "alice", AuthorIsHuman: true, AgeMinutes: 600},
		{Repo: "acme/widgets", Number: 2, Author: "bob", AuthorIsHuman: true, AgeMinutes: 500},
		{Repo: "acme/widgets", Number: 3, Author: "carol", AuthorIsHuman: true, AgeMinutes: 400},
		// Listed under the bare repository name; its star is stored under
		// the qualified one.
		{Repo: "widgets", Number: 7, Author: "dave", AuthorIsHuman: true, AgeMinutes: 300},
		{Repo: "acme/widgets", Number: 8, Author: "erin", AuthorIsHuman: true, Labels: []string{"hive-test-vip"}, AgeMinutes: 200},
		{Repo: "acme/widgets", Number: 9, Author: "frank", AuthorIsHuman: true, EndUser: true, AgeMinutes: 100},
		{Repo: "acme/widgets", Number: 10, Author: "gina", AuthorIsHuman: true, AgeMinutes: 50},
	}
}

func priorityRankNumbers(issues []Issue) []int {
	out := make([]int, 0, len(issues))
	for _, issue := range issues {
		out = append(out, issue.Number)
	}
	return out
}

// priorityRankSource installs a source whose classifier counts one star
// (acme/widgets#7), end-user issues and the label hive-test-vip, and removes
// it when the test ends.
func priorityRankSource(t *testing.T, enabled bool, ordinaryAfter int) {
	t.Helper()
	classifier := NewPriorityItemClassifier(PriorityItemPolicy{
		Enabled: enabled, Stars: true, EndUserIssues: true,
		Labels: []string{"hive-test-vip"}, OrdinaryAfter: ordinaryAfter,
	}, []string{"acme/widgets#7"})
	SetPriorityItemSource(func() (*PriorityItemClassifier, string) { return classifier, "acme" })
	t.Cleanup(func() { SetPriorityItemSource(nil) })
}

// The hive's own issue order reads the hive's priority items: a starred
// issue, an end-user issue and an issue with a high-priority label lead, each
// group keeps the order the rank gave it, and one ordinary issue follows
// every ordinary_after priority issues.
func TestRankActionableIssues_PriorityItemsLeadWithStarvationGuard(t *testing.T) {
	priorityRankSource(t, true, 2)
	issues := priorityRankIssues()
	RankActionableIssues(issues)
	if got, want := priorityRankNumbers(issues), []int{9, 7, 1, 8, 2, 3, 10}; !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v: priority items lead, and one ordinary issue follows every 2 of them", got, want)
	}

	// ordinary_after 0: every priority issue before every ordinary one.
	priorityRankSource(t, true, 0)
	issues = priorityRankIssues()
	RankActionableIssues(issues)
	if got, want := priorityRankNumbers(issues), []int{9, 7, 8, 1, 2, 3, 10}; !slices.Equal(got, want) {
		t.Fatalf("order with ordinary_after 0 = %v, want %v", got, want)
	}
	if len(issues) != 7 {
		t.Fatalf("the ranking must keep every issue, got %d of 7", len(issues))
	}
}

// With no source, with the rule off, and with a source that has no
// classifier yet, the order is exactly the existing rank.
func TestRankActionableIssues_PriorityItemsOffKeepsTheRank(t *testing.T) {
	want := []int{9, 1, 2, 3, 7, 8, 10}

	SetPriorityItemSource(nil)
	t.Cleanup(func() { SetPriorityItemSource(nil) })
	issues := priorityRankIssues()
	RankActionableIssues(issues)
	if got := priorityRankNumbers(issues); !slices.Equal(got, want) {
		t.Fatalf("order with no source = %v, want the existing rank %v", got, want)
	}

	priorityRankSource(t, false, 2)
	issues = priorityRankIssues()
	RankActionableIssues(issues)
	if got := priorityRankNumbers(issues); !slices.Equal(got, want) {
		t.Fatalf("order with the rule off = %v, want the existing rank %v", got, want)
	}

	SetPriorityItemSource(func() (*PriorityItemClassifier, string) { return nil, "acme" })
	issues = priorityRankIssues()
	RankActionableIssues(issues)
	if got := priorityRankNumbers(issues); !slices.Equal(got, want) {
		t.Fatalf("order with a nil classifier = %v, want the existing rank %v", got, want)
	}
}
