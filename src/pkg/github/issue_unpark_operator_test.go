package github

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

func TestRecordOperatorIssueDecisionApproveClearsParkAndReplies(t *testing.T) {
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{parkedIssue(7)}, map[string]string{"maintainer": "write"})
	c := newTestClient(t, server, "org", []string{"repo"})

	event, err := c.RecordOperatorIssueDecision(context.Background(), "org/repo", 7, "maintainer", "")
	if err != nil {
		t.Fatalf("decision: %v", err)
	}
	if event.Actor != "maintainer" || event.Number != 7 || event.Decision != "go with the recommendation" {
		t.Fatalf("event = %+v", event)
	}
	removed := strings.Join(rec.removed[7], ",")
	if !strings.Contains(removed, "needs-decision") {
		t.Fatalf("expected the decision park label removed, got %v", rec.removed[7])
	}
	// A maintainer's decision is the human input `needs-human` asked for
	// (#13568), so it comes off with the park label; `hold` is never touched.
	if !strings.Contains(removed, "needs-human") {
		t.Fatalf("needs-human is answered by the maintainer's decision and comes off, got %v", rec.removed[7])
	}
	if strings.Contains(removed, "hold") {
		t.Fatalf("hold must be left alone, got %v", rec.removed[7])
	}
	// The issue keeps its `hold`, so the reconcile writes the excluded stage.
	if len(rec.added[7]) != 2 || rec.added[7][0] != HumanAckLabel || rec.added[7][1] != stagelabels.Excluded.Label() {
		t.Fatalf("expected %s then %s added, got %v", HumanAckLabel, stagelabels.Excluded.Label(), rec.added[7])
	}
	joined := strings.Join(rec.posted[7], "\n")
	if !strings.Contains(joined, "Un-parked by @maintainer") || !strings.Contains(joined, "hive dashboard") {
		t.Fatalf("expected a dashboard-attributed acceptance reply, got %v", rec.posted[7])
	}
	if !strings.Contains(joined, unparkReplyMarkerPrefix+"0 -->") {
		t.Fatalf("reply must carry the shared unpark marker with a non-command id, got %v", rec.posted[7])
	}
}

func TestRecordOperatorIssueDecisionRecordsDecisionText(t *testing.T) {
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{parkedIssue(8)}, nil)
	c := newTestClient(t, server, "org", []string{"repo"})

	event, err := c.RecordOperatorIssueDecision(context.Background(), "org/repo", 8, "maintainer", "  keep 10 stable tags ")
	if err != nil {
		t.Fatalf("decision: %v", err)
	}
	if event.Decision != "keep 10 stable tags" {
		t.Fatalf("decision = %q", event.Decision)
	}
	if !strings.Contains(strings.Join(rec.posted[8], "\n"), "Decision: keep 10 stable tags") {
		t.Fatalf("expected the decision in the reply, got %v", rec.posted[8])
	}
}

// TestRecordOperatorIssueDecisionRetriesALingeringStagePark is
// hivecommons/hive#22827: the issue carries the stage park label itself, and
// one failed DeleteLabel used to leave it beside the stage the engine just
// derived. The add still landed, every later label-derived sweep read the park
// label and removed the new stage, and the issue stayed parked with the
// decision recorded. The un-park resubmits its idempotent fact, so one
// transient failure converges to exactly stage/010-actionable.
func TestRecordOperatorIssueDecisionRetriesALingeringStagePark(t *testing.T) {
	issue := unparkWireIssue{
		Number: 11,
		Title:  "decide me",
		Body:   "Recommendation: option A.\n\nOption A: tag it\nOption B: leave it\n",
		User:   wireUser{Login: "hive[bot]"},
		Labels: []wireLabel{{Name: NeedsDecisionStageLabel}, {Name: "release"}},
	}
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
	// The first stage-label DELETE fails; the stage ADD still lands.
	rec.removeFailures = 1
	c := newTestClient(t, server, "org", []string{"repo"})

	if _, err := c.RecordOperatorIssueDecision(context.Background(), "org/repo", 11, "maintainer", "go with option A"); err != nil {
		t.Fatalf("decision: %v", err)
	}
	got, _, err := c.client.Issues.Get(context.Background(), "org", "repo", 11)
	if err != nil {
		t.Fatalf("re-read: %v", err)
	}
	var stages []string
	for _, l := range got.Labels {
		if stagelabels.IsStageLabel(strings.ToLower(l.GetName())) {
			stages = append(stages, l.GetName())
		}
	}
	if len(stages) != 1 || !strings.EqualFold(stages[0], stagelabels.Actionable.Label()) {
		t.Fatalf("stages after the decision = %v, want exactly %s", stages, stagelabels.Actionable.Label())
	}
	if joined := strings.Join(rec.posted[11], "\n"); strings.Contains(joined, "is still on the issue") {
		t.Fatalf("the retry lifted the park, but the reply still reports it lingering: %v", rec.posted[11])
	}
}

func TestRecordOperatorIssueDecisionRefusesUnparkedAndPRs(t *testing.T) {
	plain := parkedIssue(9)
	plain.Labels = []wireLabel{{Name: "bug"}}
	pr := parkedIssue(10)
	pr.PullRequest = &unparkWirePRLink{URL: "https://api.example.test/pulls/10"}
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{plain, pr}, nil)
	c := newTestClient(t, server, "org", []string{"repo"})

	if _, err := c.RecordOperatorIssueDecision(context.Background(), "org/repo", 9, "maintainer", ""); !errors.Is(err, ErrIssueNotParked) {
		t.Fatalf("un-parked issue: err = %v, want ErrIssueNotParked", err)
	}
	if _, err := c.RecordOperatorIssueDecision(context.Background(), "org/repo", 10, "maintainer", ""); !errors.Is(err, ErrDecisionTargetIsPR) {
		t.Fatalf("pull request: err = %v, want ErrDecisionTargetIsPR", err)
	}
	if _, err := c.RecordOperatorIssueDecision(context.Background(), "org/repo", 9, "", ""); err == nil {
		t.Fatal("blank actor must be refused")
	}
	if len(rec.added[9])+len(rec.added[10])+len(rec.posted[9])+len(rec.posted[10]) != 0 {
		t.Fatalf("refused decisions must write nothing, got added=%v/%v posted=%v/%v", rec.added[9], rec.added[10], rec.posted[9], rec.posted[10])
	}
}

// A failed operator decision puts the park back. With the one rule enforced
// (hivecommons/hive#27691) the restore must still write `needs-human`: it
// re-spells a park that stood, and dropping it would leave the issue
// un-parked after a decision that did not complete.
func TestRollbackOperatorDecisionRestoresNeedsHumanUnderTheOneRule(t *testing.T) {
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{parkedIssue(7)}, map[string]string{"maintainer": "write"})
	c := newTestClient(t, server, "org", []string{"repo"})
	c.SetOneRule(OneRuleHooks{Mode: func() string { return config.OneRuleModeEnforce }, Settings: askpolicy.DefaultSettings})

	cause := errors.New("the reply could not be posted")
	err := c.rollbackOperatorDecision(context.Background(), "org/repo", 7, nil, []string{issueNeedsHumanLabel}, cause)
	if !errors.Is(err, cause) {
		t.Fatalf("rollback must return the cause, got %v", err)
	}
	if got := strings.Join(rec.added[7], ","); !strings.Contains(got, issueNeedsHumanLabel) {
		t.Fatalf("the rollback did not restore %s under the enforced rule, added %v", issueNeedsHumanLabel, rec.added[7])
	}
}
