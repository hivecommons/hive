package dashboard

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// hivecommons/hive#26501: "Give it back to agents" on a churn-withheld issue
// posts a note naming the maintainer, applies the churn-triaged label the
// ladder reads and answers a row result; the operator ledger records it under
// its own name.
func TestRepoItemGiveBackToAgentsOnIssue(t *testing.T) {
	m := &repoItemDecisionMock{}
	s := newRepoItemDecisionServer(t, m)
	body := `{"decision":"give-back-to-agents","type":"issue","comment":"the guard is still missing"}`
	w := postRepoItemDecision(t, s, 7, "writer", body)
	if w.Code != http.StatusOK {
		t.Fatalf("give back: %d %s", w.Code, w.Body.String())
	}
	if len(m.comments) != 1 || !strings.Contains(m.comments[0], "@writer gave this issue back to agents") || !strings.Contains(m.comments[0], "the guard is still missing") {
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
	if !strings.HasPrefix(note, "@alice gave this issue back to agents from the Hive dashboard") || !strings.Contains(note, churnTriagedMarker) || !strings.Contains(note, "please retry") {
		t.Fatalf("note = %q", note)
	}
	if got := giveBackToAgentsNote("", ""); !strings.HasPrefix(got, "A maintainer gave") || strings.Contains(got, "@@") {
		t.Fatalf("anonymous note = %q", got)
	}
}
