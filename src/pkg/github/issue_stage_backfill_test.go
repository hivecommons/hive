package github

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The stage backfill (operator directive, 2026-12-21: 18-19 open issues on
// the live hive had no stage at all — held, blocked, tracker and sidelined
// issues the deriver left stageless, invisible to every stage-reading
// surface). Every open issue the sweep walks must land on an explicit stage:
// an unstaged actionable issue on 010, an unstaged discussion issue on 018,
// and an issue the pipeline holds out on purpose on 005-excluded, never a
// blank stage. The pass is idempotent (the second sweep plans no write) and
// says what it corrected: one counter and one log line per backfilled issue.
func TestSyncIssueStageLabels_BackfillsStagelessIssues(t *testing.T) {
	fake := newIssueStageServer(t)
	c := issueStageTestClient(t, fake.srv, true)
	store := stagelabels.NewStore("", stageNow)
	var logbuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logbuf, nil))

	// Pass 1: an unstaged actionable issue, an unstaged proposal, an
	// already-staged issue, and a held issue the old deriver left stageless.
	result := &ActionableResult{}
	result.Issues = IssueResultFromItems([]Issue{
		{Repo: "acme/widgets", Number: 11, Labels: []string{"bug"}},
		{Repo: "acme/widgets", Number: 12, Labels: []string{"bug", "proposal"}},
		{Repo: "acme/widgets", Number: 13, Labels: []string{"bug", stagelabels.Actionable.Label()}},
	})
	result.Hold.Items = []HoldItem{{Repo: "acme/widgets", Number: 14, Type: "issue", Labels: []string{"hold"}}}

	fake.seed(result)
	ResetRateLimitPacingForTest()
	resetRESTAccountingForTest(t, stageNow())
	resetParentReopenCacheForTest(t)
	res := SyncIssueStageLabels(context.Background(), c, result, store, stageNow(), logger)
	fake.mu.Lock()
	added11 := strings.Join(fake.added[11], ",")
	added12 := strings.Join(fake.added[12], ",")
	writes13 := len(fake.added[13]) + len(fake.removed[13])
	added14 := strings.Join(fake.added[14], ",")
	fake.mu.Unlock()
	if added11 != stagelabels.Actionable.Label() {
		t.Fatalf("unstaged actionable issue: added %v, want %s", fake.added[11], stagelabels.Actionable.Label())
	}
	if added12 != stagelabels.OpenForDiscussion.Label() {
		t.Fatalf("unstaged proposal: added %v, want %s", fake.added[12], stagelabels.OpenForDiscussion.Label())
	}
	if writes13 != 0 {
		t.Fatalf("already-staged issue was rewritten: added=%v removed=%v", fake.added[13], fake.removed[13])
	}
	if added14 != stagelabels.Excluded.Label() {
		t.Fatalf("held issue: added %v, want the explicit %s", fake.added[14], stagelabels.Excluded.Label())
	}
	if res.StageBackfilled != 3 {
		t.Fatalf("StageBackfilled = %d, want 3 (issues 11, 12 and 14 were stageless): %+v", res.StageBackfilled, res)
	}
	logged := logbuf.String()
	for _, want := range []string{"issue=11", "issue=12", "issue=14", "stage=005-excluded"} {
		if !strings.Contains(logged, want) {
			t.Fatalf("backfill log line missing %q: %s", want, logged)
		}
	}

	// The excluded issue is not actionable: the derivation says excluded and
	// the claim gate still refuses it by its own hold label.
	inputs := IssueStageInputs(result)
	held := inputs[len(inputs)-1]
	if held.Number != 14 {
		t.Fatalf("last input = #%d, want the held issue 14", held.Number)
	}
	if stage, _, reason := IssueStageFor(held, nil); stage != stagelabels.Excluded || !strings.HasPrefix(reason, "held: ") {
		t.Fatalf("held issue derives %s/%q, want excluded with a held reason", stage, reason)
	}

	// Pass 2, the labels the first pass wrote now on the issues: idempotent,
	// nothing planned, nothing backfilled.
	result.Issues.Items[0].Labels = []string{"bug", stagelabels.Actionable.Label()}
	result.Issues.Items[1].Labels = []string{"bug", "proposal", stagelabels.OpenForDiscussion.Label()}
	result.Hold.Items[0].Labels = []string{"hold", stagelabels.Excluded.Label()}
	fake.seed(result)
	ResetRateLimitPacingForTest()
	resetRESTAccountingForTest(t, stageNow())
	resetParentReopenCacheForTest(t)
	res2 := SyncIssueStageLabels(context.Background(), c, result, store, stageNow(), logger)
	if res2.Writes != 0 || res2.StageBackfilled != 0 {
		t.Fatalf("second pass wrote %d (%d backfilled); the backfill must be idempotent: added=%v removed=%v",
			res2.Writes, res2.StageBackfilled, fake.added, fake.removed)
	}
}
