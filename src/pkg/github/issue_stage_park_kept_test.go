package github

import (
	"context"
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The incident of hivecommons/hive#26577, through the issue stage pass.
// The list payload was read while a contributor held the issue (010 and 020
// on it, a live claim), so the pass wants 020. Before the write, the
// contributor's task ended with a question for a maintainer: the claim
// labels came off and stage/045-needs-decision went on. The pass re-reads
// the issue before writing; it must then leave the park alone, because the
// label is the only record of the park.
func TestSyncIssueStageLabels_KeepsDecisionParkPlacedAfterTheList(t *testing.T) {
	fake := newIssueStageServer(t)
	c := issueStageTestClient(t, fake.srv, true)
	store := stagelabels.NewStore("", stageNow)

	result := &ActionableResult{}
	appendRepoWorkIssueDetail(result, Issue{Repo: "acme/widgets", Number: 26029, Labels: []string{"bug", stagelabels.Actionable.Label(), stagelabels.Claimed.Label(), "hive/claimed-by-ann"}, ClaimKind: "contributor"}, workBucketClaimed, "live claim")
	fake.seed(result)
	// Since the list was read: the task ended and the issue was parked.
	fake.mu.Lock()
	fake.truth[26029] = []string{"bug", NeedsDecisionStageLabel}
	fake.mu.Unlock()

	res := SyncIssueStageLabels(context.Background(), c, result, store, stageNow(), testLogger())
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.removed[26029]) != 0 || len(fake.added[26029]) != 0 {
		t.Fatalf("removed %v added %v, want no label write: the issue was parked on a person after the list was read", fake.removed[26029], fake.added[26029])
	}
	if !issueHasLabel(fake.truth[26029], NeedsDecisionStageLabel) {
		t.Fatalf("issue carries %v, want %s kept", fake.truth[26029], NeedsDecisionStageLabel)
	}
	if fake.gets[26029] != 1 {
		t.Fatalf("fresh reads = %d, want exactly one", fake.gets[26029])
	}
	if res.Writes != 0 || res.Healed != 0 {
		t.Fatalf("result = %+v, want Writes=0 Healed=0", res)
	}
}
