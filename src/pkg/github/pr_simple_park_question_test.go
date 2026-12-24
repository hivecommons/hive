package github

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review"
)

// hivecommons/hive#26692 on 2026-12-24: the simple workflow's loop guard added
// needs-human and asked for a decision. The pull request had no stage label,
// so the hive refused the maintainer's `/hive decision approve` with "the hive
// is not asking a decision on this PR's current head".

// The comment as the hive posted it there.
const simpleParkQuestion = "Needs decision: workers could not move this. A worker could not update this: it cannot push to the author's branch. Ask the author to push the fix, or adopt it.\n\nNo worker is offered this until you decide. Sending it back puts it on offer again."

func simpleParkedPR(labels []string, comments ...unparkWireComment) unparkWireIssue {
	pr := parkedPR(41, "contributor", labels, comments...)
	pr.CommentCount = len(comments)
	pr.UpdatedAt = unparkNow()
	return pr
}

func TestDecisionIsReadOnAPullRequestTheSimpleWorkflowParked(t *testing.T) {
	parkedAt := time.Now().Add(-time.Hour)
	pr := simpleParkedPR([]string{"needs-human"},
		commentAt(60, "hive[bot]", simpleParkQuestion, parkedAt.Add(time.Second)),
		humanComment(70, "danathar", "/hive decision approve"))
	c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, map[string]string{"danathar": "admin"})
	rec.timelines = map[int][]unparkWireTimelineEvent{41: {labeledAt(1, "hive[bot]", "needs-human", parkedAt)}}
	store := review.NewHumanChangeRequests("")

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
		HumanChangeRequests: store,
		TrustedMerger:       trustedMergerSet("danathar"),
		PRDecisionAsked:     newAskedVerdicts(map[int]string{}).fn,
	})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	reply := strings.Join(rec.posted[41], "\n")
	if len(result.PRDecisions) != 1 {
		t.Fatalf("recorded %d decisions on a pull request the hive asked about, want 1 (refused as not asking: %v)",
			len(result.PRDecisions), strings.Contains(reply, "the hive is not asking a decision"))
	}
	req, ok := review.DecisionAnswerFor(store, "org/repo", 41, liveDecisionHead)
	if !ok || !req.IsApproval() || req.Actor != "danathar" || req.SourceID != 70 {
		t.Fatalf("recorded = %+v, %v; want danathar's approval from comment 70", req, ok)
	}
	if !slices.Equal(rec.removed[41], []string{"needs-human"}) {
		t.Fatalf("removed labels = %v, want needs-human", rec.removed[41])
	}
	if len(rec.posted[41]) != 1 || !strings.Contains(reply, "Approval recorded by @danathar") {
		t.Fatalf("posted = %v, want the approval acknowledgement alone", rec.posted[41])
	}
}

// Only the loop guard's own open question is answered: every other
// needs-human stays on and nothing is recorded.
func TestDecisionIsNotReadOnANeedsHumanTheSimpleWorkflowDidNotAskAbout(t *testing.T) {
	now := time.Now()
	parkedAt := now.Add(-time.Hour)
	question := commentAt(60, "hive[bot]", simpleParkQuestion, parkedAt.Add(time.Second))
	command := humanComment(70, "danathar", "/hive decision approve")
	byHive := labeledAt(1, "hive[bot]", "needs-human", parkedAt)
	cases := []struct {
		name     string
		labels   []string
		comments []unparkWireComment
		events   []unparkWireTimelineEvent
	}{
		{
			name:     "a person put needs-human back on after the hive's park ended",
			labels:   []string{"needs-human"},
			comments: []unparkWireComment{question, command},
			events: []unparkWireTimelineEvent{byHive,
				unlabeledAt(2, "owner", "needs-human", parkedAt.Add(10*time.Minute)),
				labeledAt(3, "owner", "needs-human", parkedAt.Add(20*time.Minute))},
		},
		{
			name:     "the hive added needs-human later for another reason",
			labels:   []string{"needs-human"},
			comments: []unparkWireComment{question, command},
			events: []unparkWireTimelineEvent{byHive,
				unlabeledAt(2, "owner", "needs-human", parkedAt.Add(10*time.Minute)),
				labeledAt(3, "hive[bot]", "needs-human", parkedAt.Add(20*time.Minute))},
		},
		{
			name:     "the hive added needs-human and asked nothing",
			labels:   []string{"needs-human"},
			comments: []unparkWireComment{command},
			events:   []unparkWireTimelineEvent{byHive},
		},
		{
			name:     "a person pasted the question",
			labels:   []string{"needs-human"},
			comments: []unparkWireComment{commentAt(60, "contributor", simpleParkQuestion, parkedAt.Add(time.Second)), command},
			events:   []unparkWireTimelineEvent{byHive},
		},
		{
			name:     "needs-human is off again",
			comments: []unparkWireComment{question, command},
			events:   []unparkWireTimelineEvent{byHive, unlabeledAt(2, "owner", "needs-human", parkedAt.Add(10*time.Minute))},
		},
		{
			name:     "the decision is older than the question",
			labels:   []string{"needs-human"},
			comments: []unparkWireComment{commentAt(50, "danathar", "/hive decision approve", parkedAt.Add(-10*time.Minute)), question},
			events:   []unparkWireTimelineEvent{byHive},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, rec := newUnparkPRClient(t, []unparkWireIssue{simpleParkedPR(tc.labels, tc.comments...)}, map[string]string{"danathar": "admin"})
			rec.timelines = map[int][]unparkWireTimelineEvent{41: tc.events}
			store := review.NewHumanChangeRequests("")
			result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
				HumanChangeRequests: store,
				TrustedMerger:       trustedMergerSet("danathar"),
				PRDecisionAsked:     newAskedVerdicts(map[int]string{}).fn,
			})
			if err != nil {
				t.Fatalf("sweep: %v", err)
			}
			if len(result.PRDecisions) != 0 || store.Len() != 0 || len(rec.removed[41]) != 0 {
				t.Fatalf("result = %+v store = %d removed = %v, want nothing recorded and no label removed", result, store.Len(), rec.removed[41])
			}
		})
	}
}
