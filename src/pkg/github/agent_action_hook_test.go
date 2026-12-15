package github

import (
	"testing"
	"time"
)

func TestNotifyAgentActivityMarksWritesThatChangedNothing(t *testing.T) {
	c := &Client{}
	var got []AgentAction
	c.SetAgentActionHook(func(a AgentAction) { got = append(got, a) })
	req := IssueRequest{Agent: "a", Repo: "org/repo"}
	now := time.Now()
	for _, tc := range []struct {
		kind     string
		resp     IssueResponse
		wantKind string
		noOp     bool
	}{
		{"issue", IssueResponse{Number: 1}, AgentActionIssueCreate, false},
		{"issue", IssueResponse{Number: 1, AlreadyExisted: true}, AgentActionIssueCreate, true},
		{"issue", IssueResponse{Number: 1, AlreadyExisted: true, Consolidated: true}, AgentActionIssueCreate, true},
		{"comment", IssueResponse{Number: 1}, AgentActionComment, false},
		{"comment", IssueResponse{Number: 1, AlreadyExisted: true}, AgentActionComment, true},
		{"label", IssueResponse{Number: 1, LabelsAdded: []string{"bug"}}, AgentActionLabel, false},
		{"label", IssueResponse{Number: 1, LabelsRemoved: []string{"bug"}}, AgentActionLabel, false},
		{"label", IssueResponse{Number: 1}, AgentActionLabel, true},
		{"request_review", IssueResponse{Number: 1, ReviewersRequested: []string{"x"}}, AgentActionRequestReview, false},
		{"request_review", IssueResponse{Number: 1, TeamReviewersRequested: []string{"t"}}, AgentActionRequestReview, false},
		{"request_review", IssueResponse{Number: 1, ReviewersAlreadyPending: []string{"x"}}, AgentActionRequestReview, true},
		{"edit_pr", IssueResponse{Number: 1, Edited: []string{"title"}}, AgentActionEditPR, false},
		{"edit_pr", IssueResponse{Number: 1}, AgentActionEditPR, true},
		{"claim", IssueResponse{Number: 1}, AgentActionClaim, false},
		{"close", IssueResponse{Number: 1}, AgentActionClose, false},
	} {
		got = nil
		c.notifyAgentActivity(req, tc.kind, tc.resp, now)
		if len(got) != 1 {
			t.Fatalf("%s %+v: %d notifications", tc.kind, tc.resp, len(got))
		}
		a := got[0]
		if a.Kind != tc.wantKind || a.NoOp != tc.noOp || a.Repo != "org/repo" || a.Number != 1 || a.Agent != "a" {
			t.Errorf("%s %+v: %+v", tc.kind, tc.resp, a)
		}
	}
}
