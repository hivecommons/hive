package dashboard

import (
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The words of hivecommons/forager#137.
const (
	noProgressTestText   = "go with the recommendation; where options remain, take the one that keeps work moving and is reversible"
	noProgressTestReason = "the Flathub submission is maintainer-only work, and Flathub does not take one an AI wrote"
	noProgressTestRow    = "A worker says this issue is blocked: " + noProgressTestReason + ". Say what to do next, or close it?"
)

func noProgressComment(at time.Time, body string) *gh.IssueComment {
	return &gh.IssueComment{Body: gh.Ptr(body), CreatedAt: &gh.Timestamp{Time: at}, User: &gh.User{Login: gh.Ptr("hive[bot]")}}
}

// noProgressRound is one press: the decision, and the hive's reply that took
// the park off.
func noProgressRound(at time.Time, text string) []*gh.IssueComment {
	d := delegatedecision.Decision{Verdict: delegatedecision.VerdictApprove, Rule: "default-approve", Text: text, Rationale: "r"}
	return []*gh.IssueComment{
		noProgressComment(at, delegatedecision.CommentBodyWith(d, "h1", "writer", delegatedecision.CommentOptions{Kind: delegatedecision.KindIssue})),
		noProgressDirection(at.Add(6*time.Second), text),
	}
}

func noProgressDirection(at time.Time, text string) *gh.IssueComment {
	return noProgressComment(at, "<!-- hive:unpark-accepted -->\nUn-parked by @writer. Decision: "+text)
}

// noProgressListing is comments as GitHub lists them.
func noProgressListing(comments ...*gh.IssueComment) []map[string]any {
	var out []map[string]any
	for i, c := range comments {
		out = append(out, map[string]any{"id": i + 1, "body": c.GetBody(), "created_at": c.GetCreatedAt().UTC().Format(time.RFC3339), "user": map[string]any{"login": c.GetUser().GetLogin()}})
	}
	return out
}

func noProgressAccepted(c *gh.IssueComment) bool {
	return strings.Contains(c.GetBody(), "hive:unpark-accepted")
}

func TestDelegatedRounds(t *testing.T) {
	now := time.Now()
	ago := func(days int) time.Time { return now.Add(-time.Duration(days) * 24 * time.Hour) }
	first, second := noProgressRound(ago(5), noProgressTestText), noProgressRound(ago(2), noProgressTestText)
	kept := noProgressComment(ago(1), delegatedecision.CommentBody(delegatedecision.CannotDecide(noProgressKind, noProgressTestText), "h1", "writer"))
	for _, tc := range []struct {
		name     string
		comments []*gh.IssueComment
		text     string
		parked   bool
		want     int
	}{
		{"never decided", nil, noProgressTestText, true, 0},
		{"twice, each time parked again", slices.Concat(first, second), noProgressTestText, true, 2},
		{"a different decision is something new", slices.Concat(first, second), "take option (c), the Homebrew tap", true, 0},
		{"a person gave a direction of their own since", append(slices.Concat(first, second), noProgressDirection(ago(1), "use the Homebrew tap")), noProgressTestText, true, 0},
		{"a direction older than the last round does not excuse it", slices.Concat(first, []*gh.IssueComment{noProgressDirection(ago(3), "use the Homebrew tap")}, second), noProgressTestText, true, 1},
		{"the park never came off", first[:1], noProgressTestText, true, 0},
		{"not parked, and asking again", first[:1], noProgressTestText, false, 1},
		{"an answer that handed the choice back is no round", []*gh.IssueComment{kept}, noProgressTestText, false, 0},
		{"no text", first, "", true, 0},
	} {
		if got := delegatedRounds(tc.comments, tc.text, tc.parked, noProgressAccepted); len(got) != tc.want {
			t.Errorf("%s: %d rounds, want %d", tc.name, len(got), tc.want)
		}
	}
}

func TestNoProgressText(t *testing.T) {
	day := func(d int) time.Time { return time.Date(2026, 12, d, 9, 0, 0, 0, time.UTC) }
	got := noProgressText([]time.Time{day(23), day(24), day(24), day(27)}, noProgressTestReason+".")
	want := "sending it back to workers on 23 Dec, 24 Dec and 27 Dec did not move it. Why workers stopped: " + noProgressTestReason + ". " + noProgressOwnerStep
	if got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	if got := noProgressText([]time.Time{day(23)}, ""); strings.Contains(got, "Why workers stopped") || !strings.Contains(got, "on 23 Dec did not") {
		t.Fatalf("without a reason: %q", got)
	}
}

// Pressing "Let hive decide" on an issue that came back does not send it round
// again: nothing is un-parked, the press says that nothing changed and why, and
// the row waits for the owner with no pill and no button to press once more.
func TestLetHiveDecideDoesNotGoRound(t *testing.T) {
	prevPath := operatorActionsPath
	operatorActionsPath = filepath.Join(t.TempDir(), "actions.json")
	t.Cleanup(func() { operatorActionsPath = prevPath })
	now := time.Now()
	policy := delegatedecision.Run(delegatedecision.Input{Repo: "testorg/testrepo", Number: 7, Kind: delegatedecision.KindIssue, Title: "t", ContributorOnline: true})
	if policy.Text != noProgressTestText {
		t.Fatalf("the policy's standing answer changed to %q: update the fixture", policy.Text)
	}
	park := stagelabels.IssueNeedsDecision.Label()
	mock := &repoItemDecisionMock{issueLabels: []string{park}, issueComments: noProgressListing(noProgressRound(now.Add(-48*time.Hour), noProgressTestText)...)}
	srv := newDelegatedServer(t, mock)
	parkedAt := now.Add(-24 * time.Hour)
	it := StageTrackerItem{Repo: "testorg/testrepo", Number: 7, Kind: "issue", Stage: stagelabels.IssueNeedsDecision.Number(), Labels: []string{park}, StageSince: &parkedAt,
		DecisionNeeded: &StageTrackerDecision{Question: noProgressTestRow}}
	board := func(items ...StageTrackerItem) []StageTrackerItem {
		resp := StageTrackerResponse{Items: items}
		srv.applyOperatorActions(resp.Items, time.Now())
		srv.applyActionHistory(resp.Items)
		srv.stageTrackerApplyConsistency(&resp)
		srv.stageTrackerCacheMu.Lock()
		srv.stageTrackerCache.items, srv.stageTrackerCache.generatedAt = resp.Items, time.Now()
		srv.stageTrackerCacheMu.Unlock()
		return resp.Items
	}
	if row := board(it)[0].Simple; !row.NeedsDecision {
		t.Fatalf("before: %+v, want a row that asks", *row)
	}
	ledger := srv.operatorActions()
	press := func(at time.Time) delegatedDecisionJob {
		w := postDelegated(t, srv, 7, "writer", `{"type":"issue"}`, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
		}
		job := decodeDelegatedJob(t, w)
		// Tests run the job inline, so settle it the way the live job does.
		if err := ledger.Record("testorg/testrepo", 7, OperatorAction{Action: operatorActionLetHiveDecide, Actor: "writer", ActorKind: actorKindHuman, At: at, Outcome: operatorActionOutcomePending}); err != nil {
			t.Fatal(err)
		}
		srv.settleOperatorAction("testorg/testrepo", 7, &job)
		return job
	}
	job := press(now.Add(time.Second))
	if job.Decision == nil || job.Decision.Rule != delegatedecision.CannotDecideRule(noProgressKind) || job.Result == nil {
		t.Fatalf("decision = %+v result = %+v", job.Decision, job.Result)
	}
	if out := job.Result.Outcome; !strings.HasPrefix(out, "Nothing changed. ") || !strings.Contains(out, noProgressTestReason) || !strings.Contains(out, noProgressOwnerStep) {
		t.Fatalf("the press says %q", out)
	}
	if len(mock.removed) != 0 || len(mock.added) != 0 {
		t.Fatalf("labels moved: added %v removed %v", mock.added, mock.removed)
	}
	if len(mock.comments) != 1 || !strings.Contains(mock.comments[0], noProgressTestReason) || strings.HasPrefix(mock.comments[0], "/hive decision") {
		t.Fatalf("comments = %q, want the one answer", mock.comments)
	}

	for _, mode := range []string{config.OneRuleModeOff, config.OneRuleModeReport, config.OneRuleModeEnforce} {
		srv.deps.Config.Decisions.OneRule = &config.OneRuleConfig{Mode: mode}
		item := board(it)[0]
		row := item.Simple
		if row.NeedsDecision || row.Approve != "" || !row.NoDelegate || len(row.Actions) != 0 || !strings.Contains(row.Why, noProgressTestReason) {
			t.Fatalf("%s: row = %+v, want it to wait for the owner", mode, *row)
		}
		if mode != config.OneRuleModeOff && (row.Outcome == nil || row.Outcome.State != string(askpolicy.StateOwnerWait) || !strings.HasPrefix(row.Outcome.Line, askpolicy.OwnerWaitPrefix)) {
			t.Fatalf("%s: outcome = %+v", mode, row.Outcome)
		}
		if n := len(item.ActionHistory); n == 0 || !strings.HasPrefix(item.ActionHistory[n-1].Note, "no change") {
			t.Fatalf("%s: history = %+v", mode, item.ActionHistory)
		}
	}

	// A direction of the owner's own starts afresh.
	mock.issueComments = append(mock.issueComments, noProgressListing(noProgressDirection(now, "use the Homebrew tap as the install source"))...)
	if err := ledger.Record("testorg/testrepo", 7, OperatorAction{Action: operatorActionGiveDirection, Actor: "writer", ActorKind: actorKindHuman, At: now.Add(time.Minute), Outcome: operatorActionOutcomeApplied}); err != nil {
		t.Fatal(err)
	}
	if got := board(it)[0]; got.noProgress != "" {
		t.Fatalf("a newer action must end the wait: %q", got.noProgress)
	}
}

func TestActionHistoryWordsFitTheItem(t *testing.T) {
	at := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	approve := OperatorAction{Action: operatorActionLetHiveDecide, ActorKind: actorKindHuman, Actor: "ada", At: at, Outcome: operatorActionOutcomeApplied, Verdict: string(delegatedecision.VerdictApprove), Rule: "default-approve"}
	same := approve
	same.Verdict, same.Rule, same.At = string(delegatedecision.VerdictRecommendOnly), delegatedecision.CannotDecideRule(noProgressKind), at.Add(24*time.Hour)
	got, _ := stageTrackerActionHistory(7, delegatedecision.KindIssue, map[int][]OperatorAction{7: {approve, same}, 9: {approve}}, "hive")
	notes := map[int][]string{}
	for _, e := range got {
		notes[e.On] = append(notes[e.On], e.Note)
	}
	if want := []string{"sent back to workers", "no change: same decision as 28 Dec"}; !slices.Equal(notes[0], want) {
		t.Fatalf("the issue's lines = %q, want %q", notes[0], want)
	}
	if want := []string{"approved for merge"}; !slices.Equal(notes[9], want) {
		t.Fatalf("its pull request's lines = %q, want %q", notes[9], want)
	}
	if e := actionHistoryEntry(same, delegatedecision.KindIssue, time.Time{}); !strings.HasPrefix(e.Note, "no change") {
		t.Fatalf("without an earlier press: %q", e.Note)
	}
}

// A long report is cut between words.
func TestWorkerFindingTextCutsBetweenWords(t *testing.T) {
	got := workerFindingText(strings.Repeat("validation ", 40))
	if !strings.HasSuffix(got, "validation...") || len([]rune(got)) > workerFindingMaxLen+len("...") {
		t.Fatalf("got %q", got)
	}
}
