package dashboard

import (
	"encoding/json"
	"net/http"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// hivecommons/hive#26501: "Give it back to agents" on a churn-withheld issue
// posts a note naming the maintainer, applies the churn-triaged label the
// ladder reads and answers a row result; the operator ledger records it under
// its own name.
func TestRepoItemGiveBackToAgentsOnIssue(t *testing.T) {
	m := &repoItemDecisionMock{}
	s := newRepoItemDecisionServer(t, m)
	seedTrackerRows(s, map[string]any{"repo": "testorg/testrepo", "kind": "issue", "number": 7, "withheld": map[string]any{"reason": contributorAdmissionReasonIssueChurn}})
	body := `{"decision":"give-back-to-agents","type":"issue","comment":"the guard is still missing"}`
	w := postRepoItemDecision(t, s, 7, "writer", body)
	if w.Code != http.StatusOK {
		t.Fatalf("give back: %d %s", w.Code, w.Body.String())
	}
	if len(m.comments) != 1 || !strings.Contains(m.comments[0], "writer gave this issue back to agents") || strings.Contains(m.comments[0], "@") || !strings.Contains(m.comments[0], "the guard is still missing") {
		t.Fatalf("note: %v", m.comments)
	}
	if !slices.Contains(m.added, churnTriagedMarker) {
		t.Fatalf("labels added: %v, want %q", m.added, churnTriagedMarker)
	}
	var resp repoItemDecisionResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Status != "given-back" || resp.Label != churnTriagedMarker || resp.Result == nil ||
		resp.Result.Action != rowActionGivenBackToAgents || resp.Result.Target.Kind != "issue" ||
		!strings.Contains(resp.Result.Next, "offers this issue to agents again") {
		t.Fatalf("result: %+v", resp.Result)
	}
	if !slices.Contains(decisionAuditActions(s), auditRepoItemDecisionGiveBack) {
		t.Fatalf("audit: %v", decisionAuditActions(s))
	}
	if a, ok := operatorActionFromBody("decision", []byte(body)); !ok || a.Action != operatorActionGiveBackToAgents {
		t.Fatalf("ledger action: %+v %v", a, ok)
	}
}

// The hand-back is refused, not faked: anonymous and read-only callers, a
// pull request, and a paused repository each answer without writing.
func TestRepoItemGiveBackToAgentsGuards(t *testing.T) {
	for _, tc := range []struct {
		name, user, body string
		paused           bool
		want             int
	}{
		{name: "anonymous", want: http.StatusUnauthorized},
		{name: "read-only", user: "reader", want: http.StatusForbidden},
		{name: "pull request", user: "writer", body: `{"decision":"give-back-to-agents","type":"pr"}`, want: http.StatusBadRequest},
		{name: "repo paused", user: "writer", paused: true, want: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &repoItemDecisionMock{}
			s := newRepoItemDecisionServer(t, m)
			if tc.paused {
				s.deps.Config.Project.PausedRepos = []config.RepoPause{{Repo: "testrepo", Reason: "read only"}}
			}
			body := tc.body
			if body == "" {
				body = `{"decision":"give-back-to-agents","type":"issue"}`
			}
			w := postRepoItemDecision(t, s, 7, tc.user, body)
			if w.Code != tc.want {
				t.Fatalf("got %d want %d: %s", w.Code, tc.want, w.Body.String())
			}
			if len(m.added) != 0 || len(m.comments) != 0 || strings.Contains(w.Body.String(), `"status":"given-back"`) {
				t.Fatalf("a refused hand-back must not write: added %v comments %v %s", m.added, m.comments, w.Body.String())
			}
			if tc.paused && !strings.Contains(w.Body.String(), `"action":"refused"`) {
				t.Fatalf("pause must explain the refusal: %s", w.Body.String())
			}
		})
	}
}

func TestGiveBackToAgentsNote(t *testing.T) {
	note := giveBackToAgentsNote("@alice", "please retry")
	if !strings.HasPrefix(note, "alice gave this issue back to agents from the Hive dashboard") || !strings.Contains(note, churnTriagedMarker) || !strings.Contains(note, "please retry") {
		t.Fatalf("note = %q", note)
	}
	if got := giveBackToAgentsNote("", ""); !strings.HasPrefix(got, "A maintainer gave") || strings.Contains(got, "@") {
		t.Fatalf("anonymous note = %q", got)
	}
}

// seedTrackerRows serves rows as the current board: the body the page is
// served and the rows the hive's own readers act on, kept as one build left
// them.
func seedTrackerRows(s *Server, rows ...map[string]any) {
	if s.status == nil {
		s.status = &StatusPayload{}
	}
	body, _ := json.Marshal(map[string]any{"items": rows})
	var seeded struct {
		Items []StageTrackerItem `json:"items"`
	}
	_ = json.Unmarshal(body, &seeded)
	s.stageTrackerCacheMu.Lock()
	s.stageTrackerCache.body, s.stageTrackerCache.items, s.stageTrackerCache.generatedAt = body, seeded.Items, time.Now()
	s.stageTrackerCacheMu.Unlock()
}

// "Hand it to an agent with access" on #27251's shape (review of
// hivecommons/hive#27826): the note says the owner handed the step over and
// mentions nobody, the churn label stays off, and every park that keeps the
// issue from workers comes off while a person's hold stays.
func TestHandOwnerStepToAgentLiftsTheParkThatHolds(t *testing.T) {
	for _, park := range []string{"blocked", "needs-human", "stage/045-needs-decision"} {
		t.Run(park, func(t *testing.T) {
			m := &repoItemDecisionMock{issueLabels: []string{"bug", park, "hold"}, issueTitle: "Quorum pod validation on a real cluster"}
			s := newRepoItemDecisionServer(t, m)
			seedTrackerRows(s, map[string]any{"repo": "testorg/testrepo", "kind": "issue", "number": 7})
			w := postRepoItemDecision(t, s, 7, "writer", `{"decision":"give-back-to-agents","type":"issue","chosen":"Hand it to an agent with access · owner step"}`)
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"given-back"`) {
				t.Fatalf("hand over: %d %s", w.Code, w.Body.String())
			}
			if len(m.comments) != 1 || !strings.Contains(m.comments[0], "the owner handed this step to an agent with access") || strings.Contains(m.comments[0], "@") || strings.Contains(m.comments[0], "churn") {
				t.Fatalf("note: %q", m.comments)
			}
			if slices.Contains(m.added, churnTriagedMarker) {
				t.Fatalf("labels added: %v, want no churn label on an issue not held for that", m.added)
			}
			if !slices.Contains(m.removed, path.Base(park)) || slices.Contains(m.removed, "hold") {
				t.Fatalf("labels removed: %v, want %q lifted and the hold left", m.removed, park)
			}
		})
	}
}

// With no label on it, a worker's report holds the issue: the hand-over is
// recorded as a direction, which is newer than the report.
func TestHandOwnerStepToAgentOnAnUnparkedIssue(t *testing.T) {
	m := &repoItemDecisionMock{issueLabels: []string{"bug"}}
	s := newRepoItemDecisionServer(t, m)
	w := postRepoItemDecision(t, s, 7, "writer", `{"decision":"give-back-to-agents","type":"issue"}`)
	if w.Code != http.StatusOK || len(m.comments) != 1 || !strings.Contains(m.comments[0], "Decision: the owner handed this step") || slices.Contains(m.added, churnTriagedMarker) {
		t.Fatalf("hand over: %d %s comments %q added %v", w.Code, w.Body.String(), m.comments, m.added)
	}
}
