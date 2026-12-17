package github

import "testing"

// TestEndUserAuthorFailsClosed pins the resolver's contract: with nothing
// installed, and for an empty login, the answer is false.
func TestEndUserAuthorFailsClosed(t *testing.T) {
	t.Cleanup(func() { SetEndUserResolver(nil) })
	SetEndUserResolver(nil)
	if EndUserAuthor("ada") {
		t.Fatal("no resolver must answer false")
	}
	SetEndUserResolver(func(string) bool { return true })
	if EndUserAuthor("") {
		t.Fatal("an empty login must never be an end user")
	}
	if !EndUserAuthor("ada") {
		t.Fatal("an installed resolver must be consulted")
	}
}

// TestRankActionableIssuesEndUserFirst pins the ordering: an end-user
// customer's issue sorts ahead of ordinary work, including a human-filed
// issue of the same age, while age-first still decides among the rest.
func TestRankActionableIssuesEndUserFirst(t *testing.T) {
	issues := []Issue{
		{Repo: "repo", Number: 1, Author: "alice", AuthorIsHuman: true, AgeMinutes: 60},
		{Repo: "repo", Number: 2, Author: "ada", AuthorIsHuman: true, EndUser: true, AgeMinutes: 30},
		{Repo: "repo", Number: 3, Author: "bob", AuthorIsHuman: true, AgeMinutes: 30},
		{Repo: "repo", Number: 4, Author: "grace", AuthorIsHuman: true, EndUser: true, AgeMinutes: 10},
		{Repo: "repo", Number: 5, Author: "hive-app[bot]", AgeMinutes: 900},
	}

	RankActionableIssues(issues)

	got := make([]int, len(issues))
	for i, issue := range issues {
		got[i] = issue.Number
	}
	// End-user rows first, oldest first among them; then the ordinary order
	// the existing rank produces (human, human, hive-filed).
	want := []int{2, 4, 1, 3, 5}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ranked issue numbers = %v, want %v", got, want)
		}
	}
}

// TestRankActionableIssuesEndUserBeatsAgeForOrdinaryWork keeps the SLA
// guarantee: among non-end-user issues the oldest still comes first.
func TestRankActionableIssuesEndUserBeatsAgeForOrdinaryWork(t *testing.T) {
	issues := []Issue{
		{Repo: "repo", Number: 1, Author: "alice", AuthorIsHuman: true, AgeMinutes: 10},
		{Repo: "repo", Number: 2, Author: "bob", AuthorIsHuman: true, AgeMinutes: 600},
	}
	RankActionableIssues(issues)
	if issues[0].Number != 2 {
		t.Fatalf("oldest ordinary issue must lead, got #%d", issues[0].Number)
	}
}
