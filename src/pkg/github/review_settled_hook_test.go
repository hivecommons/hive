package github

import (
	"context"
	"testing"

	"github.com/hivecommons/hive/pkg/review"
)

// hivecommons/hive#28109: the merge lanes are told once, when the last verdict
// a head owes lands, also when every verdict came from outside the hive.
func TestSettledHookFiresWithTheLastOwedVerdict(t *testing.T) {
	const head = "abc123"
	record := func(c *Client, dir, repo, perspective, sha string) {
		raw := validVerdictJSONWithHead(t, repo, 7, perspective, "approve", sha)
		if got := c.recordReviewVerdict(context.Background(), ReviewRequest{Repo: repo, Number: 7, Agent: "reviewer", Report: raw}, dir); len(got) != 1 {
			t.Fatalf("%s at %s was not recorded: %+v", perspective, sha, got)
		}
	}
	withVerdictDispatchState(t, review.DispatchState{})
	c := &Client{logger: testLogger(), org: "o"}
	var calls []verdictHookCall
	c.SetReviewSettledHook(func(repo string, number int) { calls = append(calls, verdictHookCall{repo, number}) })
	dir := t.TempDir()
	owed := c.perspectives.List()
	last := string(owed[len(owed)-1])

	for _, p := range owed[:len(owed)-1] {
		record(c, dir, "o/r", string(p), head)
	}
	record(c, dir, "o/r", last, "def456")
	if len(calls) != 0 {
		t.Fatalf("told before the head had every verdict: %+v", calls)
	}
	record(c, dir, "o/r", last, head)
	if len(calls) != 1 || calls[0] != (verdictHookCall{"o/r", 7}) {
		t.Fatalf("settled calls = %+v, want one for o/r#7", calls)
	}

	// Removed, or never installed: recording still works.
	c.SetReviewSettledHook(nil)
	record(c, dir, "o/r", last, head)
	if len(calls) != 1 {
		t.Fatalf("a removed hook was called: %+v", calls)
	}
}
