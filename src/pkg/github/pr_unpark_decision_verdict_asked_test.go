package github

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The hive can ask a person to decide on a PR whose stage label says
// something else: the review verdict for the head asks the question and the
// Decide card shows it, while the label is 072 (on a conflict, for example)
// or was never written. The sweep read `/hive decision` only at 085 or 070,
// so the answer the hive asked for was never recorded.

// askedVerdicts is a PRDecisionAsked stub: the asking head per PR number,
// asked an hour ago unless at says otherwise, with every PR it was
// consulted for.
type askedVerdicts struct {
	heads map[int]string
	at    map[int]time.Time
	asked map[int]int
}

func newAskedVerdicts(heads map[int]string) *askedVerdicts {
	return &askedVerdicts{heads: heads, at: map[int]time.Time{}, asked: map[int]int{}}
}

func (a *askedVerdicts) fn(repo string, number int) (string, time.Time, bool) {
	a.asked[number]++
	if repo != "org/repo" {
		return "", time.Time{}, false
	}
	head, ok := a.heads[number]
	at, set := a.at[number]
	if !set {
		at = time.Now().UTC().Add(-time.Hour)
	}
	return head, at, ok
}

// commentAt is humanComment posted at at.
func commentAt(id int64, login, body string, at time.Time) unparkWireComment {
	ts := at.UTC().Format(time.RFC3339)
	return unparkWireComment{ID: id, Body: body, User: wireUser{Login: login}, CreatedAt: ts, UpdatedAt: ts, HTMLURL: fmt.Sprintf("https://example.test/c/%d", id)}
}

const olderDecisionHead = "0123456789abcdef0123456789abcdef01234567"

func TestSweepIssueUnparkCommandsDecisionApproveWithoutDecisionLabelIsRecorded(t *testing.T) {
	cases := []struct {
		name         string
		labels       []string
		mergeable    string
		wantConflict bool
	}{
		{name: "PR at 072 with a conflict", labels: []string{stagelabels.ReturnedToContributor.Label()}, mergeable: "dirty", wantConflict: true},
		{name: "PR with no stage label", mergeable: "clean"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pr := parkedPR(41, "danathar", tc.labels, humanComment(70, "danathar", "/hive decision approve"))
			pr.MergeableState = tc.mergeable
			c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, map[string]string{"danathar": "admin"})
			store := review.NewHumanChangeRequests("")
			asked := newAskedVerdicts(map[int]string{41: liveDecisionHead})

			result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
				HumanChangeRequests: store,
				TrustedMerger:       trustedMergerSet("danathar"),
				PRDecisionAsked:     asked.fn,
			})
			if err != nil {
				t.Fatalf("sweep: %v", err)
			}
			if result.Seen != 1 || len(result.PRDecisions) != 1 || result.PRDecisions[0].Mode != string(prDecisionApprove) {
				t.Fatalf("result = %+v, want one recorded approval", result)
			}
			req, ok := review.DecisionAnswerFor(store, "org/repo", 41, liveDecisionHead)
			if !ok || !req.IsApproval() || req.Actor != "danathar" || req.SourceID != 70 {
				t.Fatalf("recorded = %+v, %v; want danathar's approval from comment 70", req, ok)
			}
			if len(rec.posted[41]) != 1 {
				t.Fatalf("posted = %v, want one reply", rec.posted[41])
			}
			reply := rec.posted[41][0]
			if !strings.Contains(reply, "Approval recorded by @danathar") {
				t.Fatalf("reply = %q, want the approval acknowledgement", reply)
			}
			if got := strings.Contains(reply, "conflicts with its base branch"); got != tc.wantConflict {
				t.Fatalf("reply names the conflict = %v, want %v:\n%s", got, tc.wantConflict, reply)
			}
			if facts := prDecisionFacts(t, c); len(facts) != 1 || facts[0].Instruction || facts[0].Head != liveDecisionHead {
				t.Fatalf("stage facts = %+v, want one approval for the live head", facts)
			}
			if len(rec.added[41]) != 0 || len(rec.removed[41]) != 0 {
				t.Fatalf("labels touched on a PR: added %v removed %v", rec.added[41], rec.removed[41])
			}

			// The question is answered now: the next pass leaves the PR alone.
			issues := []unparkWireIssue{pr}
			issues[0].Comments = append(issues[0].Comments, unparkWireComment{ID: 9001, Body: reply, User: wireUser{Login: "hive[bot]"}, CreatedAt: unparkNow(), UpdatedAt: unparkNow()})
			c2, rec2 := newUnparkPRClient(t, issues, map[string]string{"danathar": "admin"})
			result2, err := c2.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trustedMergerSet("danathar"), PRDecisionAsked: asked.fn})
			if err != nil {
				t.Fatalf("second sweep: %v", err)
			}
			if result2.Seen != 0 || len(result2.PRDecisions) != 0 || len(rec2.posted[41]) != 0 || store.Len() != 1 {
				t.Fatalf("second sweep repeated: %+v posted=%v store=%d", result2, rec2.posted[41], store.Len())
			}
		})
	}
}

// Outside 085 and 070 the verdict is the only way in, so a PR it does not
// ask about, or whose question is already answered on the head, records
// nothing. The list here carries no comment count, so the sweep does not
// read the thread and posts nothing either; a trusted maintainer's command
// on a recently commented PR gets one "not asking" reply
// (pr_unpark_decision_not_asked_test.go).
func TestSweepIssueUnparkCommandsDecisionWithoutDecisionLabelNeedsAnOpenQuestionOnTheHead(t *testing.T) {
	cases := []struct {
		name     string
		heads    map[int]string
		answered bool
	}{
		{name: "no open decision on the PR", heads: map[int]string{}},
		{name: "question already answered on the head", heads: map[int]string{41: liveDecisionHead}, answered: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pr := parkedPR(41, "danathar", []string{stagelabels.ReturnedToContributor.Label()}, humanComment(70, "danathar", "/hive decision approve"))
			c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, map[string]string{"danathar": "admin"})
			store := review.NewHumanChangeRequests("")
			if tc.answered {
				if err := store.Record(review.HumanChangeRequest{Repo: "org/repo", Number: 41, HeadSHA: liveDecisionHead, Source: review.HumanChangeRequestSourceReview, SourceID: 5, Actor: "maintainer", Body: "rename the flag", Kind: review.HumanChangeRequestKindChanges}); err != nil {
					t.Fatal(err)
				}
			}
			before := store.Len()
			asked := newAskedVerdicts(tc.heads)

			result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
				HumanChangeRequests: store,
				TrustedMerger:       trustedMergerSet("danathar"),
				PRDecisionAsked:     asked.fn,
			})
			if err != nil {
				t.Fatalf("sweep: %v", err)
			}
			if asked.asked[41] == 0 {
				t.Fatal("the verdict was not consulted for a PR outside 085 and 070")
			}
			if len(result.PRDecisions) != 0 || result.Replies != 0 || store.Len() != before {
				t.Fatalf("result = %+v store=%d, want nothing recorded", result, store.Len())
			}
			if len(rec.posted[41]) != 0 {
				t.Fatalf("posted = %v, want silence", rec.posted[41])
			}
		})
	}
}

// A PR at 085 keeps the label path: the verdict is not consulted, so a
// verdict read for an older head does not stop the decision there.
func TestSweepIssueUnparkCommandsDecisionAt085KeepsTheLabelPath(t *testing.T) {
	pr := parkedPR(254, "danathar", []string{PRNeedsDecisionStageLabel}, humanComment(60, "danathar", "/hive decision approve"))
	c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, map[string]string{"danathar": "admin"})
	store := review.NewHumanChangeRequests("")
	asked := newAskedVerdicts(map[int]string{254: olderDecisionHead})

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
		HumanChangeRequests: store,
		TrustedMerger:       trustedMergerSet("danathar"),
		PRDecisionAsked:     asked.fn,
	})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if asked.asked[254] != 0 {
		t.Fatalf("verdict consulted %d times for a PR at 085, want the label path alone", asked.asked[254])
	}
	if len(result.PRDecisions) != 1 || result.PRDecisions[0].HeadSHA != liveDecisionHead {
		t.Fatalf("result = %+v, want the approval recorded for the live head", result)
	}
	if _, ok := review.DecisionAnswerFor(store, "org/repo", 254, liveDecisionHead); !ok {
		t.Fatal("approval at 085 not recorded")
	}
	if reply := strings.Join(rec.posted[254], "\n"); !strings.Contains(reply, "Approval recorded by @danathar") || strings.Contains(reply, "conflicts with its base branch") {
		t.Fatalf("reply = %q, want the unchanged approval acknowledgement", reply)
	}
}

// A question asked on head A, an answer given after the contributor pushed
// B, then a different question on B: the answer to A must not become B's.
// The answer to A gets one reply saying nothing was recorded; B's question
// takes only comments posted after it was asked.
func TestSweepIssueUnparkCommandsDecisionWithoutDecisionLabelAnswersOnlyTheQuestionAsked(t *testing.T) {
	now := time.Now().UTC()
	pr := parkedPR(41, "danathar", []string{stagelabels.ReturnedToContributor.Label()}, commentAt(70, "danathar", "/hive decision approve", now.Add(-30*time.Minute)))
	store := review.NewHumanChangeRequests("")
	trusted := trustedMergerSet("danathar")
	perms := map[string]string{"danathar": "admin"}

	// Pass 1: the newest verdict asks on A (an hour ago); the head is now B.
	asked := newAskedVerdicts(map[int]string{41: olderDecisionHead})
	c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, perms)
	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trusted, PRDecisionAsked: asked.fn})
	if err != nil {
		t.Fatalf("pass 1: %v", err)
	}
	if len(result.PRDecisions) != 0 || store.Len() != 0 {
		t.Fatalf("pass 1 recorded an answer to an older head's question: %+v store=%d", result, store.Len())
	}
	if len(rec.posted[41]) != 1 || !strings.Contains(rec.posted[41][0], "Nothing was recorded") || !strings.Contains(rec.posted[41][0], "head `0123456`") || !strings.Contains(rec.posted[41][0], "head `e653b6d`") {
		t.Fatalf("pass 1 posted %v, want one reply naming both heads", rec.posted[41])
	}
	pr.Comments = append(pr.Comments, unparkWireComment{ID: 9001, Body: rec.posted[41][0], User: wireUser{Login: "hive[bot]"}, CreatedAt: unparkNow(), UpdatedAt: unparkNow()})

	// Pass 2: B's review asks something else, ten minutes ago. The earlier
	// comment predates it and was answered: nothing is recorded or posted.
	asked = newAskedVerdicts(map[int]string{41: liveDecisionHead})
	asked.at[41] = now.Add(-10 * time.Minute)
	c2, rec2 := newUnparkPRClient(t, []unparkWireIssue{pr}, perms)
	result, err = c2.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trusted, PRDecisionAsked: asked.fn})
	if err != nil {
		t.Fatalf("pass 2: %v", err)
	}
	if len(result.PRDecisions) != 0 || store.Len() != 0 || len(rec2.posted[41]) != 0 {
		t.Fatalf("pass 2 took the answer to A as B's: %+v store=%d posted=%v", result, store.Len(), rec2.posted[41])
	}

	// The same comment, never replied to, is still older than B's question.
	quiet := parkedPR(42, "danathar", []string{stagelabels.ReturnedToContributor.Label()}, commentAt(80, "danathar", "/hive decision approve", now.Add(-30*time.Minute)))
	asked.heads[42], asked.at[42] = liveDecisionHead, now.Add(-10*time.Minute)
	c3, rec3 := newUnparkPRClient(t, []unparkWireIssue{quiet}, perms)
	result, err = c3.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trusted, PRDecisionAsked: asked.fn})
	if err != nil {
		t.Fatalf("pass 3: %v", err)
	}
	if len(result.PRDecisions) != 0 || store.Len() != 0 || len(rec3.posted[42]) != 0 {
		t.Fatalf("a comment from before B's question answered it: %+v store=%d posted=%v", result, store.Len(), rec3.posted[42])
	}

	// Pass 4: an answer posted after B's question is recorded for B.
	pr.Comments = append(pr.Comments, commentAt(71, "danathar", "/hive decision approve", now))
	c4, rec4 := newUnparkPRClient(t, []unparkWireIssue{pr}, perms)
	result, err = c4.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trusted, PRDecisionAsked: asked.fn})
	if err != nil {
		t.Fatalf("pass 4: %v", err)
	}
	req, ok := review.DecisionAnswerFor(store, "org/repo", 41, liveDecisionHead)
	if len(result.PRDecisions) != 1 || !ok || req.SourceID != 71 || !req.IsApproval() {
		t.Fatalf("pass 4: %+v recorded=%+v %v, want comment 71's approval for B", result, req, ok)
	}
	if len(rec4.posted[41]) != 1 || !strings.Contains(rec4.posted[41][0], "Approval recorded by @danathar") {
		t.Fatalf("pass 4 posted %v, want the approval acknowledgement", rec4.posted[41])
	}
}
