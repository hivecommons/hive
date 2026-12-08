package github

import (
	"context"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/gfi"
)

// hivecommons/hive#22381: a self-closing workflow issue the owner decided to
// leave for its workflow's next run, with no fix merged, waits on that run
// exactly like a merged fix does (#21670), until a maintainer comments again.

// markedWorkflowBody is the body a self-closing workflow writes.
const markedWorkflowBody = "Scheduled run failing: Nightly compliance.\n\n" + gfi.ClosesOnNextRunMarker + "\n"

func TestFilterClaimedIssuesClosesOnNextRunWaitDecided(t *testing.T) {
	decided := time.Now().Add(-time.Hour)
	marked := Issue{Repo: "r", Number: 414, Title: "Scheduled run failing", Author: "github-actions[bot]", ClosesOnNextRun: true, WaitForRunDecidedAt: decided}
	run := func(issue Issue, pending map[string]struct{}) (*ActionableResult, int) {
		result := &ActionableResult{}
		result.Issues.Items = []Issue{issue}
		result.Issues.Count = 1
		// An empty ledger: the decision needs no claim.
		return result, filterClaimedIssues(result, NewClaimLedger("", testLogger()), nil, pending, testLogger())
	}

	result, suppressed := run(marked, nil)
	if suppressed != 1 || len(result.Issues.Items) != 0 {
		t.Fatalf("suppressed = %d, items = %+v; want the issue off the agent queue with no merged claim", suppressed, result.Issues.Items)
	}
	rows := result.WorkDetailsByRepo["r"].Issues
	if len(rows) != 1 || rows[0].Bucket != ClosesOnNextRunBucket || rows[0].Reason != ClosesOnNextRunReason {
		t.Fatalf("work details = %+v, want one %s row", rows, ClosesOnNextRunBucket)
	}

	requeued := marked
	requeued.WaitForRunDecidedAt = time.Time{}
	if result, suppressed := run(requeued, nil); suppressed != 0 || len(result.Issues.Items) != 1 {
		t.Fatalf("no standing decision (none, or a maintainer commented since) must stay agent work: suppressed = %d", suppressed)
	}

	unmarked := marked
	unmarked.ClosesOnNextRun = false
	if result, suppressed := run(unmarked, nil); suppressed != 0 || len(result.Issues.Items) != 1 {
		t.Fatalf("an unmarked issue is never held by the decision: suppressed = %d", suppressed)
	}
}

// closesOnNextRunCommentsIssue is #655 opened by the workflow.
func closesOnNextRunCommentsIssue(count int) *gh.Issue {
	issue := personCommentIssue(count, personCommentUpdated)
	issue.User = &gh.User{Login: gh.Ptr("github-actions[bot]")}
	return issue
}

func TestClosesOnNextRunCommentsReadsTheWaitDecision(t *testing.T) {
	failing := personWire(1, "github-actions[bot]", "NONE", "Still failing.", 5)
	command := personWire(2, "owner", "OWNER", "/hive wait-for-run until the 2027-01-01 run", 6)
	reply := personWire(3, "hive-app[bot]", "NONE", "<!-- hive:unpark-reply:9879 id=2 -->\n"+ClosesOnNextRunWaitMarker+"\nRecorded: @owner decided this issue waits for its workflow.", 6)
	reply.CreatedAt = personDay(6).Add(time.Minute)
	forged := personWire(4, "drive-by", "NONE", ClosesOnNextRunWaitMarker, 8)

	cases := []struct {
		name        string
		comments    []personWireComment
		wantDecided time.Time
		wantAuthor  time.Time
	}{
		{"decision stands", []personWireComment{failing, command, reply}, reply.CreatedAt, personDay(5)},
		{"the workflow's later failure does not end it", []personWireComment{failing, command, reply,
			personWire(5, "github-actions[bot]", "NONE", "Failed again.", 9)}, reply.CreatedAt, personDay(9)},
		{"a non-maintainer comment does not end it", []personWireComment{failing, command, reply,
			personWire(5, "passer-by", "NONE", "Same here.", 9)}, reply.CreatedAt, personDay(5)},
		{"a maintainer comment ends it", []personWireComment{failing, command, reply,
			personWire(5, "owner", "OWNER", "Actually, please fix it now.", 9)}, time.Time{}, personDay(5)},
		{"a maintainer's later command ends it", []personWireComment{failing, command, reply,
			personWire(5, "maintainer", "member", "/hive approve", 9)}, time.Time{}, personDay(5)},
		{"no recorded decision", []personWireComment{failing, command}, time.Time{}, personDay(5)},
		{"a person's marker is not the hive's reply", []personWireComment{failing, forged}, time.Time{}, personDay(5)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, _, _ := personCommentServer(t, tc.comments)
			c := newTestClient(t, server, "acme", []string{"server"})
			c.appBotLogin = "hive-app[bot]"
			author, decided := c.closesOnNextRunComments(context.Background(), "acme", "server", closesOnNextRunCommentsIssue(len(tc.comments)), nil)
			if !decided.Equal(tc.wantDecided) {
				t.Errorf("waitDecidedAt = %v, want %v", decided, tc.wantDecided)
			}
			if !author.Equal(tc.wantAuthor) {
				t.Errorf("authorAt = %v, want %v", author, tc.wantAuthor)
			}
		})
	}
}

// markedParkedIssue is #414 as the scanner left it: the workflow's issue,
// parked for a person.
func markedParkedIssue(number int, comments ...unparkWireComment) unparkWireIssue {
	return unparkWireIssue{
		Number:   number,
		Title:    "Scheduled run failing",
		Body:     markedWorkflowBody,
		User:     wireUser{Login: "github-actions[bot]"},
		Labels:   []wireLabel{{Name: "needs-decision"}},
		Comments: comments,
	}
}

func TestSweepIssueUnparkWaitForRunOnParkedIssue(t *testing.T) {
	issue := markedParkedIssue(414, humanComment(4140, "maintainer", "/hive wait-for-run until the 2027-01-01 run passes"))
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
	c := newTestClient(t, server, "org", []string{"repo"})

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(result.Unparked) != 1 || result.Unparked[0].Number != 414 || !strings.Contains(result.Unparked[0].Decision, "next run") {
		t.Fatalf("expected #414 un-parked with the wait decision, got %+v", result.Unparked)
	}
	if !labelPresent(rec.removed[414], "needs-decision") {
		t.Fatalf("expected the park label removed, removed %v", rec.removed[414])
	}
	var reply string
	for _, body := range rec.posted[414] {
		if strings.Contains(body, ClosesOnNextRunWaitMarker) {
			reply = body
		}
	}
	if reply == "" || !strings.Contains(reply, "Waiting on another item") || !strings.Contains(reply, "until the 2027-01-01 run passes") {
		t.Fatalf("expected the wait reply carrying %s, posted %v", ClosesOnNextRunWaitMarker, rec.posted[414])
	}
}

// The notice on a parked self-closing workflow issue offers the command.
func TestUnparkNoticeOffersWaitForRunOnMarkedIssue(t *testing.T) {
	c := &Client{}
	marked := c.unparkMenuFor(markedWorkflowBody, &gh.User{Login: gh.Ptr("github-actions[bot]")}, nil)
	if !strings.Contains(renderUnparkNotice(marked), "/hive wait-for-run") {
		t.Fatalf("notice on a marked issue does not offer /hive wait-for-run:\n%s", renderUnparkNotice(marked))
	}
	person := c.unparkMenuFor(markedWorkflowBody, &gh.User{Login: gh.Ptr("someone")}, nil)
	if strings.Contains(renderUnparkNotice(person), "/hive wait-for-run") {
		t.Fatal("a person's issue carrying the marker must not offer /hive wait-for-run")
	}
}

func TestSweepIssueUnparkWaitForRunOnActionableIssue(t *testing.T) {
	issue := markedParkedIssue(415, humanComment(4150, "maintainer", "/hive wait-for-run"))
	issue.Labels = []wireLabel{{Name: "stage/010-actionable"}}
	issue.CommentCount = 1
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
	rec.postAuthor = "hive[bot]"
	c := newTestClient(t, server, "org", []string{"repo"})

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if result.Replies != 1 || len(result.Unparked) != 0 {
		t.Fatalf("expected one reply and no un-park, got replies=%d unparked=%+v", result.Replies, result.Unparked)
	}
	if len(rec.added[415]) != 0 || len(rec.removed[415]) != 0 {
		t.Fatalf("an actionable issue's labels must not change: added %v removed %v", rec.added[415], rec.removed[415])
	}
	if len(rec.posted[415]) != 1 || !strings.Contains(rec.posted[415][0], ClosesOnNextRunWaitMarker) {
		t.Fatalf("expected one reply carrying %s, posted %v", ClosesOnNextRunWaitMarker, rec.posted[415])
	}

	// Answered once: the next pass leaves it alone.
	result, err = c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	if result.Replies != 0 || len(rec.posted[415]) != 1 {
		t.Fatalf("the answered command was answered again: replies=%d posted %v", result.Replies, rec.posted[415])
	}
}

func TestSweepIssueUnparkWaitForRunOnUnmarkedIssue(t *testing.T) {
	issue := parkedIssue(416, humanComment(4160, "maintainer", "/hive wait-for-run"))
	issue.Labels = []wireLabel{{Name: "needs-decision"}}
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
	c := newTestClient(t, server, "org", []string{"repo"})

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(result.Unparked) != 0 || len(rec.removed[416]) != 0 || len(rec.added[416]) != 0 {
		t.Fatalf("an unmarked issue must stay parked: unparked %+v removed %v added %v", result.Unparked, rec.removed[416], rec.added[416])
	}
	joined := strings.Join(rec.posted[416], "\n")
	if !strings.Contains(joined, "nothing changed") || strings.Contains(joined, ClosesOnNextRunWaitMarker) {
		t.Fatalf("expected the unmarked refusal without the wait marker, posted %v", rec.posted[416])
	}
}

func TestUnparkCommandWaitsForRun(t *testing.T) {
	cases := map[string]bool{
		"/hive wait-for-run":                             true,
		"/hive Wait-For-Run until January":               true,
		"/hive decision wait-for-run: the window ages":   true,
		"/hive decision option A, wait-for-run later":    false,
		"/hive decision keep it, the workflow will wait": false,
		"/hive approve":                                  false,
	}
	for body, want := range cases {
		cmd, ok := parseUnparkCommand(body)
		if !ok {
			t.Fatalf("%q did not parse", body)
		}
		if got := cmd.WaitsForRun(); got != want {
			t.Fatalf("%q: WaitsForRun() = %v, want %v", body, got, want)
		}
	}
	cmd, _ := parseUnparkCommand("/hive wait-for-run until the 2027-01-01 run passes")
	if got := cmd.waitForRunDecision(); got != "leave it for the workflow's next run: until the 2027-01-01 run passes" {
		t.Fatalf("decision = %q", got)
	}
}
