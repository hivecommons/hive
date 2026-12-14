package github

import (
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// runSpekRFCWorkDetailSweep is runSpekRFCSweep for an RFC the enumeration
// carried only as a WorkDetailsByRepo row (no actionable row, so no body),
// with both children closed as completed.
func runSpekRFCWorkDetailSweep(t *testing.T, body string, labels ...string) (closed bool, res IssueStageResult) {
	t.Helper()
	resetParentReopenCacheForTest(t)
	fake := newIssueStageServer(t)
	c := issueStageTestClient(t, fake.srv, true)
	store := stagelabels.NewStore("", stageNow)
	store.Observe(stagelabels.Key("acme/widgets", 7), stagelabels.Actionable, "actionable")
	fake.mu.Lock()
	fake.bodies[7] = body
	for _, n := range []int{3, 4} {
		fake.subIssues[7] = append(fake.subIssues[7], subIssueRef{Number: n, State: "closed"})
		fake.closed[n] = IssueStateReasonCompleted
	}
	fake.mu.Unlock()
	rfc := parentInput(&IssueChildren{Total: 2, Completed: 2}, append([]string{stagelabels.Actionable.Label()}, labels...)...)
	rfc.Title = "RFC: plan"
	rfc.Body = body
	result := &ActionableResult{WorkDetailsByRepo: map[string]RepoWorkDetails{
		"acme/widgets": {Issues: []RepoWorkIssue{repoWorkIssueFromIssue(rfc, "claimed", "work detail only")}},
	}}
	res = syncSeeded(t, fake, c, result, store, stageNow())
	fake.mu.Lock()
	defer fake.mu.Unlock()
	_, closed = fake.closed[7]
	return closed, res
}

// A work-detail row keeps the Spek umbrella fact its body gave, so a
// delivered Spek RFC labelled proposal closes from that row shape too, while
// the same proposal without the marker, or held, stays open
// (hivecommons/hive#23709).
func TestParentAutoClose_SpekRFCClosesFromAWorkDetailRow(t *testing.T) {
	if closed, res := runSpekRFCWorkDetailSweep(t, spekRFCBody, "proposal"); !closed || res.ParentsClosed != 1 {
		t.Fatalf("marked, delivered Spek RFC on a work-detail row: closed=%v res=%+v, want it closed", closed, res)
	}
	if closed, res := runSpekRFCWorkDetailSweep(t, "RFC body, no marker", "proposal"); closed || res.ParentsClosed != 0 {
		t.Fatalf("unmarked proposal on a work-detail row: closed=%v res=%+v, want it kept open", closed, res)
	}
	if closed, _ := runSpekRFCWorkDetailSweep(t, spekRFCBody, "proposal", "hold"); closed {
		t.Fatal("a held Spek RFC must stay open")
	}
}

// The row builders derive the fact from the body.
func TestRepoWorkIssueCarriesSpekUmbrella(t *testing.T) {
	if !repoWorkIssueFromIssue(Issue{Number: 7, Body: spekRFCBody}, "claimed", "").SpekUmbrella {
		t.Error("an umbrella body must set SpekUmbrella")
	}
	child := Issue{Number: 8, Body: "<!-- spek:publish name=n artifact_id=a target=github task=t1 -->"}
	if repoWorkIssueFromIssue(child, "claimed", "").SpekUmbrella {
		t.Error("a Spek child (task=) is not an umbrella")
	}
}
