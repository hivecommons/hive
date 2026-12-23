package dashboard

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#25980: on 2026-12-21 the owner typed directions in the
// dashboard on three issues that were not parked. Each was answered 409
// "issue is not waiting on a decision" and the per-item action log booked
// the typed text as a no-op. A direction on an open issue that is not parked
// is now recorded; one the hive will not act on is refused with a reason the
// row shows; and neither is ever a no-op on the ledger.

func decodeDecisionResponse(t *testing.T, body []byte) repoItemDecisionResponse {
	t.Helper()
	var resp repoItemDecisionResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return resp
}

func TestRepoItemDecisionDirectionOnUnparkedIssueIsRecorded(t *testing.T) {
	mock := &repoItemDecisionMock{issueLabels: []string{"roadmap"}}
	srv := newRepoItemDecisionServer(t, mock)

	w := postRepoItemDecision(t, srv, 7, "writer", `{"decision":"direction","comment":"ship the follow-ups in one PR"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("direction on an unparked issue: code=%d body=%s", w.Code, w.Body.String())
	}
	resp := decodeDecisionResponse(t, w.Body.Bytes())
	if !resp.OK || resp.Status != repoItemDirectionStatusRecorded || resp.Label != github.HumanAckLabel {
		t.Fatalf("response = %s", w.Body.String())
	}
	if resp.Result == nil || resp.Result.Action != rowActionDirected ||
		!strings.Contains(resp.Result.Outcome, "ship the follow-ups in one PR") ||
		!strings.Contains(resp.Result.Outcome, "was not parked") ||
		!strings.Contains(resp.Result.Next, "offers the issue to an agent with your direction") {
		t.Fatalf("result = %+v", resp.Result)
	}
	mock.mu.Lock()
	added, removed, comments := strings.Join(mock.added, ","), append([]string(nil), mock.removed...), append([]string(nil), mock.comments...)
	mock.mu.Unlock()
	if added != github.HumanAckLabel {
		t.Fatalf("added = %q, want only %s", added, github.HumanAckLabel)
	}
	if len(removed) != 0 {
		t.Fatalf("nothing may come off an issue that was not parked, removed %v", removed)
	}
	if len(comments) != 1 || !strings.Contains(comments[0], "Decision: ship the follow-ups in one PR") || !strings.Contains(comments[0], "@writer") {
		t.Fatalf("want one reply recording the direction and who gave it, got %v", comments)
	}
	if got := decisionAuditActions(srv); len(got) != 1 || got[0] != auditRepoItemDecisionDirection {
		t.Fatalf("audit = %v, want one %s", got, auditRepoItemDecisionDirection)
	}
	// The per-item action log books it as applied, never a no-op.
	ledger := srv.operatorActions().List("testorg/testrepo", 7)
	if len(ledger) != 1 || ledger[0].Outcome != operatorActionOutcomeApplied || ledger[0].Detail != repoItemDirectionStatusRecorded || ledger[0].Note != "ship the follow-ups in one PR" {
		t.Fatalf("operator actions = %+v", ledger)
	}
}

func TestRepoItemDecisionDirectionRefusalsAreVisibleNotNoOps(t *testing.T) {
	cases := []struct {
		name     string
		mock     *repoItemDecisionMock
		wantWhy  string
		wantNext string
	}{
		{"held issue", &repoItemDecisionMock{issueLabels: []string{"roadmap", "hold"}}, "on hold (`hold`)", "Release the hold"},
		{"closed issue", &repoItemDecisionMock{issueLabels: []string{"roadmap"}, issueState: "closed"}, "the issue is closed", "Reopen the issue"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newRepoItemDecisionServer(t, tc.mock)
			w := postRepoItemDecision(t, srv, 7, "writer", `{"decision":"direction","comment":"do the migration"}`)
			if w.Code != http.StatusOK {
				t.Fatalf("code=%d body=%s, want 200 with a refused result the row shows", w.Code, w.Body.String())
			}
			resp := decodeDecisionResponse(t, w.Body.Bytes())
			if resp.Status != rowActionRefused || resp.Result == nil || resp.Result.Action != rowActionRefused {
				t.Fatalf("response = %s", w.Body.String())
			}
			if !strings.HasPrefix(resp.Result.Outcome, "Direction not recorded: ") || !strings.Contains(resp.Result.Outcome, tc.wantWhy) || !strings.Contains(resp.Result.Next, tc.wantNext) {
				t.Fatalf("result = %+v, want the reason %q and the way out %q", resp.Result, tc.wantWhy, tc.wantNext)
			}
			tc.mock.mu.Lock()
			writes := len(tc.mock.added) + len(tc.mock.removed) + len(tc.mock.comments)
			tc.mock.mu.Unlock()
			if writes != 0 {
				t.Fatalf("a refused direction must write nothing to the issue")
			}
			if got := decisionAuditActions(srv); len(got) != 0 {
				t.Fatalf("a refused direction is not audited as recorded: %v", got)
			}
			ledger := srv.operatorActions().List("testorg/testrepo", 7)
			if len(ledger) != 1 || ledger[0].Outcome != operatorActionOutcomeFailed || !strings.Contains(ledger[0].Detail, tc.wantWhy) {
				t.Fatalf("operator actions = %+v, want one failed row carrying the reason, never a no-op", ledger)
			}
		})
	}
}

// What did not change: who may give a direction, the text being required,
// an approve with nothing to approve, and a direction on a parked issue.
func TestRepoItemDecisionDirectionKeepsItsExistingRules(t *testing.T) {
	mock := &repoItemDecisionMock{issueLabels: []string{"roadmap"}}
	srv := newRepoItemDecisionServer(t, mock)
	if w := postRepoItemDecision(t, srv, 7, "reader", `{"decision":"direction","comment":"do it"}`); w.Code != http.StatusForbidden {
		t.Fatalf("reader: code=%d, want 403: the authorisation rule is unchanged", w.Code)
	}
	if w := postRepoItemDecision(t, srv, 7, "", `{"decision":"direction","comment":"do it"}`); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous: code=%d, want 401", w.Code)
	}
	if w := postRepoItemDecision(t, srv, 7, "writer", `{"decision":"direction"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("direction without text: code=%d, want 400", w.Code)
	}
	if w := postRepoItemDecision(t, srv, 7, "writer", `{"decision":"approve"}`); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "not waiting on a decision") {
		t.Fatalf("approve with nothing parked: code=%d body=%s, want the 409 it always was", w.Code, w.Body.String())
	}
	mock.mu.Lock()
	writes := len(mock.added) + len(mock.comments)
	mock.mu.Unlock()
	if writes != 0 {
		t.Fatalf("none of the refused requests may write")
	}

	parked := &repoItemDecisionMock{issueLabels: []string{"stage/045-needs-decision"}}
	parkedSrv := newRepoItemDecisionServer(t, parked)
	w := postRepoItemDecision(t, parkedSrv, 7, "writer", `{"decision":"direction","comment":"go with B"}`)
	if resp := decodeDecisionResponse(t, w.Body.Bytes()); w.Code != http.StatusOK || resp.Status != "unparked" {
		t.Fatalf("direction on a parked issue: code=%d body=%s, want the un-park it always was", w.Code, w.Body.String())
	}
}

// A direction whose reply GitHub refuses is not on record: the request fails
// loudly, the label the hive had just applied comes back off, and the ledger
// books a failure.
func TestRepoItemDecisionDirectionOnUnparkedIssueRollsBackWhenTheReplyFails(t *testing.T) {
	mock := &repoItemDecisionMock{issueLabels: []string{"roadmap"}, commentError: http.StatusInternalServerError}
	srv := newRepoItemDecisionServer(t, mock)

	w := postRepoItemDecision(t, srv, 7, "writer", `{"decision":"direction","comment":"do the migration"}`)
	if w.Code != http.StatusBadGateway {
		t.Fatalf("code=%d body=%s, want 502", w.Code, w.Body.String())
	}
	mock.mu.Lock()
	added, removed := strings.Join(mock.added, ","), strings.Join(mock.removed, ",")
	mock.mu.Unlock()
	if added != github.HumanAckLabel || removed != github.HumanAckLabel {
		t.Fatalf("added=%q removed=%q, want %s applied and rolled back", added, removed, github.HumanAckLabel)
	}
	if got := decisionAuditActions(srv); len(got) != 0 {
		t.Fatalf("a failed direction is not audited as recorded: %v", got)
	}
	ledger := srv.operatorActions().List("testorg/testrepo", 7)
	if len(ledger) != 1 || ledger[0].Outcome != operatorActionOutcomeFailed {
		t.Fatalf("operator actions = %+v, want one failed row", ledger)
	}
}
