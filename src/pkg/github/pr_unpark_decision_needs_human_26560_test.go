package github

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/review"
)

// hivecommons/hive#26560: crux#299 and crux#314 were parked by the hive with
// needs-human, the owner's `/hive decision approve` was answered "Approval
// recorded", and the label stayed on, so no lane ever merged them.
const needsHumanDecisionComment = 8004577875

func needsHumanParkedPR(command string, extra ...unparkWireComment) unparkWireIssue {
	comments := append([]unparkWireComment{humanComment(needsHumanDecisionComment, "clubanderson", command)}, extra...)
	return parkedPR(liveDecisionPR, "hive[bot]", []string{PRNeedsDecisionStageLabel, "author/hive", issueNeedsHumanLabel}, comments...)
}

func sweepNeedsHumanDecision(t *testing.T, c *Client, store review.HumanChangeRequestStore) *IssueUnparkSweepResult {
	t.Helper()
	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trustedMergerSet("clubanderson")})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	return result
}

func TestDecisionLiftsNeedsHumanAndTheStageAndSurvivesRestart(t *testing.T) {
	for _, tc := range []struct {
		name, command, reply string
		approval             bool
	}{
		{"approve", "/hive decision approve every check passes", "Approval recorded by", true},
		{"send back", "/hive decision add the missing test", "Decision recorded by", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "decisions.json")
			c, rec := newUnparkPRClient(t, []unparkWireIssue{needsHumanParkedPR(tc.command)}, map[string]string{"clubanderson": "admin"})
			result := sweepNeedsHumanDecision(t, c, review.NewHumanChangeRequests(path))

			if len(result.PRDecisions) != 1 {
				t.Fatalf("result = %+v, want one decision", result)
			}
			for _, label := range []string{issueNeedsHumanLabel, PRNeedsDecisionStageLabel} {
				if !slices.Contains(rec.removed[liveDecisionPR], label) {
					t.Errorf("%s still on the PR; removed %v", label, rec.removed[liveDecisionPR])
				}
			}
			posted := rec.posted[liveDecisionPR]
			if len(posted) != 1 || !strings.Contains(posted[0], tc.reply) {
				t.Fatalf("posted = %v, want %q", posted, tc.reply)
			}
			if facts := prDecisionFacts(t, c); len(facts) != 1 || facts[0].Instruction == tc.approval {
				t.Fatalf("stage facts = %+v", facts)
			}

			// A restarted hive reads the decision back from disk and does
			// not answer the comment twice.
			reloaded := review.NewHumanChangeRequests(path)
			answered := needsHumanParkedPR(tc.command, unparkWireComment{ID: 9001, Body: posted[0], User: wireUser{Login: "hive[bot]"}, CreatedAt: unparkNow(), UpdatedAt: unparkNow()})
			c2, rec2 := newUnparkPRClient(t, []unparkWireIssue{answered}, map[string]string{"clubanderson": "admin"})
			sweepNeedsHumanDecision(t, c2, reloaded)
			req, ok := review.DecisionAnswerFor(reloaded, "org/repo", liveDecisionPR, liveDecisionHead)
			if !ok || req.IsApproval() != tc.approval || req.SourceID != needsHumanDecisionComment {
				t.Fatalf("after a restart the decision is %+v, %v", req, ok)
			}
			if len(rec2.posted[liveDecisionPR]) != 0 {
				t.Fatalf("answered again after a restart: %v", rec2.posted[liveDecisionPR])
			}
		})
	}
}

// A hive that stopped after recording the approval and before lifting the
// label left the command unanswered, so the next pass finishes the job.
func TestDecisionInterruptedBeforeTheLiftIsFinishedOnTheNextPass(t *testing.T) {
	store := review.NewHumanChangeRequests("")
	if err := store.Record(review.HumanChangeRequest{Repo: "org/repo", Number: liveDecisionPR, HeadSHA: liveDecisionHead, Source: review.HumanChangeRequestSourceDecision, SourceID: needsHumanDecisionComment, Actor: "clubanderson", Body: "approve", Kind: review.HumanChangeRequestKindApprove}); err != nil {
		t.Fatal(err)
	}
	c, rec := newUnparkPRClient(t, []unparkWireIssue{needsHumanParkedPR("/hive decision approve")}, map[string]string{"clubanderson": "admin"})
	sweepNeedsHumanDecision(t, c, store)
	if !slices.Contains(rec.removed[liveDecisionPR], issueNeedsHumanLabel) || len(rec.posted[liveDecisionPR]) != 1 || store.Len() != 1 {
		t.Fatalf("removed %v posted %v records %d, want the label off, one reply and one record", rec.removed[liveDecisionPR], rec.posted[liveDecisionPR], store.Len())
	}
}

func TestDecisionIsNotRecordedWhenNeedsHumanCannotBeRemoved(t *testing.T) {
	delay := approvalWriteRetryDelay
	approvalWriteRetryDelay = 0
	t.Cleanup(func() { approvalWriteRetryDelay = delay })

	for _, tc := range []struct {
		name      string
		status    int
		wantReply bool
	}{
		{"refused: the person is told", http.StatusForbidden, true},
		{"GitHub is failing: the next pass retries", http.StatusInternalServerError, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, rec := newUnparkPRClient(t, []unparkWireIssue{needsHumanParkedPR("/hive decision approve")}, map[string]string{"clubanderson": "admin"})
			var logs bytes.Buffer
			c.logger = slog.New(slog.NewTextHandler(&logs, nil))
			rec.removeStatus = tc.status
			store := review.NewHumanChangeRequests("")
			result := sweepNeedsHumanDecision(t, c, store)

			if store.Len() != 0 || len(result.PRDecisions) != 0 || len(prDecisionFacts(t, c)) != 0 {
				t.Fatalf("an approval that did not lift needs-human was recorded: store %d result %+v", store.Len(), result)
			}
			if !strings.Contains(logs.String(), "level=ERROR") || !strings.Contains(logs.String(), "needs-human could not be removed") {
				t.Fatalf("the failure is not logged at ERROR:\n%s", logs.String())
			}
			posted := strings.Join(rec.posted[liveDecisionPR], "\n")
			if !tc.wantReply {
				if posted != "" {
					t.Fatalf("answered a command the next pass retries:\n%s", posted)
				}
				return
			}
			for _, want := range []string{"Approval NOT applied", "GitHub answered HTTP 403", "Nothing was recorded"} {
				if !strings.Contains(posted, want) {
					t.Errorf("reply missing %q:\n%s", want, posted)
				}
			}
			if strings.Contains(posted, "Approval recorded by") || strings.Contains(posted, prDecisionHeadMarker) {
				t.Fatalf("reply claims the approval was recorded:\n%s", posted)
			}
		})
	}
}
