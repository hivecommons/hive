package github

import (
	"context"
	"strings"
	"testing"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/writeback"
)

// hivecommons/hive#23073: projectbluefin/media-writer#441, #446 and #460
// waited only on an open PR named by `hive:blocked-on pr=`, which the
// blocked sweep clears itself, yet each got the "What to reply" maintainer
// menu and read as needing a person.

func blockedOnPRIssue(number, pr int, labels []string, comments ...unparkWireComment) unparkWireIssue {
	wire := make([]wireLabel, 0, len(labels))
	for _, l := range labels {
		wire = append(wire, wireLabel{Name: l})
	}
	body := "Review backlog finding."
	if pr > 0 {
		body = blockedOnReviewedPRNote("org/repo", pr) + body
	}
	return unparkWireIssue{
		Number:   number,
		Title:    "Review backlog: finding",
		Body:     body,
		User:     wireUser{Login: "hive[bot]"},
		Labels:   wire,
		Comments: comments,
	}
}

// sweepBlockedOnPR sweeps issue with pr served by pulls/{n} in state
// ("open", "closed"); pr 0 serves no PR. A gate, when given, is installed
// on the client.
func sweepBlockedOnPR(t *testing.T, issue unparkWireIssue, pr int, state string, gate ...*writeback.Gate) *unparkServer {
	t.Helper()
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "admin"})
	if pr > 0 {
		rec.register(unparkWireIssue{Number: pr, Title: "the fix", PullRequest: &unparkWirePRLink{URL: "x"}, State: state, User: wireUser{Login: "dev"}})
	}
	c := newTestClient(t, server, "org", []string{"repo"})
	c.SetHiveIdentity(HiveIdentity{AppLogin: "hive[bot]"})
	for _, g := range gate {
		c.SetWritebackGate(g)
	}
	if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	return rec
}

func TestSelfClearingPRWaitPostsNoReplyBox(t *testing.T) {
	rec := sweepBlockedOnPR(t, blockedOnPRIssue(441, 433, []string{"blocked", "agent/reviewer"}), 433, "open")
	if got := noticesPosted(rec, 441); len(got) != 0 {
		t.Fatalf("an issue waiting only on open PR #433 must get no \"What to reply\" notice, got %v", got)
	}
}

func TestSelfClearingPRWaitRewritesExistingNotice(t *testing.T) {
	old := hiveNotice(90, unparkNoticeBody(blockedOnPRIssue(460, 456, nil).Body))
	rec := sweepBlockedOnPR(t, blockedOnPRIssue(460, 456, []string{"blocked"}, old), 456, "open")
	if got := noticesPosted(rec, 460); len(got) != 0 {
		t.Fatalf("no fresh notice on a self-clearing wait, got %v", got)
	}
	if len(rec.deleted) != 0 {
		t.Fatalf("the existing notice is edited in place, not deleted: %v", rec.deleted)
	}
	body, ok := rec.edited[90]
	if !ok {
		t.Fatalf("the existing notice should be rewritten, edits = %v", rec.edited)
	}
	want := unparkNoticeMarker + "\n**No action needed.** This waits on #456. The hive clears the block when #456 merges or closes."
	if body != want {
		t.Fatalf("rewritten notice = %q, want %q", body, want)
	}
	if strings.Contains(body, "What to reply") || strings.Contains(body, "/hive decision") {
		t.Fatalf("the rewritten notice must not offer maintainer commands: %q", body)
	}
}

// The in-place rewrite is an unsolicited write: a gate that refuses it
// leaves the existing notice untouched.
func TestSelfClearingPRWaitRewriteConsultsGate(t *testing.T) {
	old := hiveNotice(90, unparkNoticeBody(blockedOnPRIssue(460, 456, nil).Body))
	off := writeback.New(writeback.Config{PerRepo: map[string]writeback.RepoOverride{"org/repo": {Mode: writeback.RepoModeOff}}}, writeback.Deps{}, "")
	rec := sweepBlockedOnPR(t, blockedOnPRIssue(460, 456, []string{"blocked"}, old), 456, "open", off)
	if body, ok := rec.edited[90]; ok {
		t.Fatalf("a refusing gate must leave the notice as it is, got edit %q", body)
	}
	if got := noticesPosted(rec, 460); len(got) != 0 || len(rec.deleted) != 0 {
		t.Fatalf("a refused rewrite writes nothing else: posted %v, deleted %v", got, rec.deleted)
	}
}

// The marker can sit in a comment (a contributor's blocked verdict, as on
// media-writer#446) rather than the body.
func TestSelfClearingPRWaitFromCommentMarker(t *testing.T) {
	marker := humanComment(91, "contributor", BlockedOnMarker("org/repo", 458)+"\nBlocked on the open PR.")
	rec := sweepBlockedOnPR(t, blockedOnPRIssue(446, 0, []string{"blocked"}, marker), 458, "open")
	if got := noticesPosted(rec, 446); len(got) != 0 {
		t.Fatalf("a comment marker on an open PR is a self-clearing wait too, got %v", got)
	}
}

func TestBlockedWithoutSelfClearingWaitKeepsReplyBox(t *testing.T) {
	for _, tc := range []struct {
		name   string
		issue  unparkWireIssue
		pr     int
		state  string
		reason string
	}{
		{name: "no marker", issue: blockedOnPRIssue(501, 0, []string{"blocked"}), reason: "a bare blocked label waits on a person"},
		{name: "closed PR", issue: blockedOnPRIssue(502, 433, []string{"blocked"}), pr: 433, state: "closed", reason: "a settled PR no longer clears the block"},
		{name: "PR not found", issue: blockedOnPRIssue(503, 433, []string{"blocked"}), reason: "an unreadable PR is not known to be open"},
		{name: "needs-decision beside blocked", issue: blockedOnPRIssue(504, 433, []string{"blocked", "needs-decision"}), pr: 433, state: "open", reason: "a decision label still asks a person"},
		{name: "issue marker", issue: blockedOnPRIssue(505, 0, []string{"blocked"}, humanComment(92, "contributor", blockedOnIssueMarker("org/repo", 7))), reason: "only an open-PR wait is self-clearing here"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := sweepBlockedOnPR(t, tc.issue, tc.pr, tc.state)
			got := noticesPosted(rec, tc.issue.Number)
			if len(got) != 1 || !strings.Contains(got[0], "**What to reply**") {
				t.Fatalf("%s: want today's \"What to reply\" notice, got %v", tc.reason, rec.posted[tc.issue.Number])
			}
		})
	}
}

func TestSelfClearingWaitMarker(t *testing.T) {
	for _, tc := range []struct {
		name     string
		body     string
		comments []string
		wantRepo string
		wantPR   int
		wantOK   bool
	}{
		{name: "body marker", body: BlockedOnMarker("o/r", 3), wantRepo: "o/r", wantPR: 3, wantOK: true},
		{name: "newest comment wins", body: BlockedOnMarker("o/r", 3), comments: []string{BlockedOnMarker("o/r", 4)}, wantRepo: "o/r", wantPR: 4, wantOK: true},
		{name: "two PRs", body: BlockedOnMarker("o/r", 3) + BlockedOnMarker("o/r", 4)},
		{name: "owner action newest", body: BlockedOnMarker("o/r", 3), comments: []string{BlockedOwnerMarker("grant a permission")}},
		{name: "no marker", body: "plain"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var comments []*gh.IssueComment
			for _, b := range tc.comments {
				comments = append(comments, &gh.IssueComment{Body: gh.Ptr(b)})
			}
			repo, pr, ok := selfClearingWaitMarker(tc.body, comments)
			if ok != tc.wantOK || repo != tc.wantRepo || pr != tc.wantPR {
				t.Fatalf("got %q %d %v, want %q %d %v", repo, pr, ok, tc.wantRepo, tc.wantPR, tc.wantOK)
			}
		})
	}
}

func TestSelfClearingWaitNoticeCrossRepo(t *testing.T) {
	got := selfClearingWaitNotice("org/repo", "other/lib", 9)
	if !strings.Contains(got, "This waits on other/lib#9. The hive clears the block when other/lib#9 merges or closes.") {
		t.Fatalf("cross-repo PR should be spelled owner/repo#N: %q", got)
	}
}
