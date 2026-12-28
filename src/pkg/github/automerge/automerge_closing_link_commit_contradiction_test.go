package automerge

// Tests for hivecommons/hive#26452: a commit message on a merge-ready head
// closes an issue the PR body says stays open. Seen on hivecommons/forager on
// 2026-12-23: pull request 265 said "Part of #195 ... #195 stays open after
// this PR merges" in its body, one of its commits said "Fixes #195", and the
// squash merge closed issue 195.

import (
	"context"
	"strings"
	"testing"
)

// commitContradictionBody is the "Related issues" part of that pull request's
// body: a reference that does not close the issue, and a sentence that says
// the issue stays open.
const commitContradictionBody = "## Related issues\n\nPart of #195\n\n" +
	"This is the first bullet of the issue's recommendation. The second bullet, recording and showing when the last successful check was, " +
	"is not done here, so #195 stays open after this PR merges, to track that bullet.\n"

// commitContradictionCommit is one of its commit messages, shortened. Its
// "Fixes #195" line closes the issue the way GitHub reads a commit message.
const commitContradictionCommit = "fix: say in the window when Forager cannot check for updates\n\n" +
	"A failed check for a newer release was only logged.\n\nFixes #195\n\n" +
	"Signed-off-by: Dev <dev@users.noreply.github.com>\n"

// newCommitContradictionLane builds the self-authored lane for PR 7 with body
// as the PR body and commitContradictionCommit as the one commit on its head.
// scan is Options.ScanCommitClosingKeywords. It returns the front, a tick
// that evaluates the PR once, and the merge counter.
func newCommitContradictionLane(t *testing.T, body string, scan bool) (*linkedIssueFront, func() (string, error), *int) {
	t.Helper()
	merges := 0
	api := newSelfSweepGuardAPI(t, selfSweepFixture{mergeApplied: true, mergeCalls: &merges})
	t.Cleanup(api.Close)
	front := &linkedIssueFront{
		body: body,
		issues: map[string]linkedIssue{
			"acme/widget#42":  {state: "open"},
			"acme/widget#195": {state: "open"},
			"acme/widget#196": {state: "open"},
		},
		commits: []string{commitContradictionCommit},
	}
	srv := newLinkedIssueFront(t, api.URL, front)
	t.Cleanup(srv.Close)
	c := newAutoMergeSweepClient(srv.URL)
	c.scanCommitClosingKeywords = scan
	tick := func() (string, error) {
		_, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 7, true)
		return reason, err
	}
	return front, tick, &merges
}

// The incident: the body says #195 stays open, a commit on the head says
// "Fixes #195". The merge is refused, and it goes ahead once the body no
// longer says the issue stays open.
func TestCommitClosingKeywordContradictsBodyThatLeavesIssueOpen(t *testing.T) {
	front, tick, merges := newCommitContradictionLane(t, commitContradictionBody, true)

	const want = "closing-contradiction-commit:#195"
	reason, err := tick()
	if err != nil || reason != want || *merges != 0 {
		t.Fatalf("reason = %q, err = %v, merges = %d; want %s and no merge: a commit message closes #195, which the PR body says stays open", reason, err, *merges, want)
	}

	// The author decides the PR does finish #195 and says so in the body.
	// Same head: the next pass merges.
	front.setBody("Closes #195\n")
	reason, err = tick()
	if err != nil || reason != "" || *merges != 1 {
		t.Fatalf("fixed-body tick: reason = %q, err = %v, merges = %d; want a merge", reason, err, *merges)
	}
}

// The body only refers to #195, a commit message closes it: the merge would
// close the issue, so a hold on it stops the merge (hivecommons/hive#27631).
// Without the commit scan the hold is not this PR's.
func TestCommitClosingKeywordCountsTheHoldOfAReferencedIssue(t *testing.T) {
	for _, tc := range []struct {
		label, want string
		scan        bool
	}{
		{label: "hold", scan: true, want: "linked-issue:hold:#195:hold"},
		{label: "blocked", scan: true, want: "linked-issue:hold:#195:blocked"},
		{label: "bug", scan: true},
		{label: "hold", scan: false},
	} {
		front, tick, merges := newCommitContradictionLane(t, "Refs #195\n", tc.scan)
		front.issues["acme/widget#195"] = linkedIssue{state: "open", labels: []string{tc.label}}
		wantMerges := 0
		if tc.want == "" {
			wantMerges = 1
		}
		if reason, err := tick(); err != nil || reason != tc.want || *merges != wantMerges {
			t.Errorf("%s, scan %v: reason = %q, err = %v, merges = %d; want %q and %d merges", tc.label, tc.scan, reason, err, *merges, tc.want, wantMerges)
		}
	}
}

// A closing keyword in a commit message is the author's own and is kept when
// the body does not say that issue stays open, and the commits are not
// compared at all when the commit scan is off.
func TestCommitClosingKeywordMergesWhenBodyDoesNotLeaveIssueOpen(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		scan bool
	}{
		{name: "body closes another issue and says nothing about #195", body: "Closes #42\n", scan: true},
		{name: "body says a different issue stays open", body: "Part of #196\n\n#196 stays open after this PR merges.\n", scan: true},
		{name: "commit scan off", body: commitContradictionBody, scan: false},
	} {
		_, tick, merges := newCommitContradictionLane(t, tc.body, tc.scan)
		if reason, err := tick(); err != nil || reason != "" || *merges != 1 {
			t.Fatalf("%s: reason = %q, err = %v, merges = %d; want a merge", tc.name, reason, err, *merges)
		}
	}
}

// The note to the author names the commit message, not a closing keyword in
// the body, and does not say that no new commit is needed.
func TestContributorNudgeCommitClosingContradictionReason(t *testing.T) {
	const reason = "closing-contradiction-commit:#195"
	checks, asks, human := nudgeDiagnosis(reason, stageDetail{})
	if len(checks) != 0 || human || len(asks) != 1 {
		t.Fatalf("nudgeDiagnosis(%q) = checks %v asks %v human %v, want one ask", reason, checks, asks, human)
	}
	for _, w := range []string{"A commit message on this PR's head closes #195", "the PR body says #195 stays open", "reword that commit message"} {
		if !strings.Contains(asks[0], w) {
			t.Fatalf("ask %q does not contain %q", asks[0], w)
		}
	}
	if strings.Contains(asks[0], "No new commit is needed") {
		t.Fatalf("ask %q must not say that no new commit is needed", asks[0])
	}
	const sentence = "The hive will not merge it until the commit message or the PR body is fixed."
	body := ContributorNudgeComment(ContributorNudge{Author: "alice", HeadSHA: "abc1234", Nudge: 1, Reason: reason, ReviewAsks: asks}, ContributorNudgeOutcome{})
	if !strings.Contains(body, sentence) || !strings.Contains(body, asks[0]) {
		t.Fatalf("nudge comment = %q, want %q and the ask", body, sentence)
	}
}
