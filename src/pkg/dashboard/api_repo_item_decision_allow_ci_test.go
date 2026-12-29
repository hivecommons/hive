package dashboard

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// "Allow CI to run" approves the runs held on the head the person saw, says
// so, and is audited; on another head it starts nothing and says why.
func TestRepoItemDecisionAllowCI(t *testing.T) {
	srv := newRepoItemDecisionServer(t, &repoItemDecisionMock{})
	var approved []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/collaborators/writer/permission"):
			_, _ = io.WriteString(w, `{"permission":"write"}`)
		case strings.HasSuffix(r.URL.Path, "/collaborators/reader/permission"):
			_, _ = io.WriteString(w, `{"permission":"read"}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/approve"):
			approved = append(approved, r.URL.Path)
			w.WriteHeader(http.StatusCreated)
		case strings.HasSuffix(r.URL.Path, "/pulls/8"):
			_, _ = io.WriteString(w, `{"number":8,"state":"open","head":{"sha":"abc"}}`)
		case strings.HasSuffix(r.URL.Path, "/actions/runs"):
			_, _ = io.WriteString(w, `{"workflow_runs":[{"id":5,"head_sha":"abc","status":"completed","conclusion":"action_required"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)
	srv.deps.GHClient = github.NewClient("token", "testorg", []string{"testrepo"}, slog.New(slog.NewTextHandler(io.Discard, nil)), api.URL)

	post := func(user, head string) (int, repoItemDecisionResponse) {
		w := postRepoItemDecisionAs(t, srv, 8, user, "read", `{"decision":"allow-ci","type":"pr","head":"`+head+`"}`)
		var resp repoItemDecisionResponse
		_ = json.Unmarshal(w.Body.Bytes(), &resp)
		return w.Code, resp
	}
	if code, _ := post("reader", "abc"); code != http.StatusForbidden || len(approved) != 0 {
		t.Fatalf("a reader: code %d, approved %v", code, approved)
	}
	if code, resp := post("writer", "old"); code != http.StatusOK || resp.Status != rowActionRefused || len(approved) != 0 || !strings.Contains(resp.Result.Outcome, "new commit") {
		t.Fatalf("another head: code %d, %+v, approved %v", code, resp, approved)
	}
	code, resp := post("writer", "abc")
	if code != http.StatusOK || resp.Status != rowActionCIAllowed || !slices.Equal(approved, []string{"/repos/testorg/testrepo/actions/runs/5/approve"}) {
		t.Fatalf("code %d, %+v, approved %v", code, resp, approved)
	}
	if actions := decisionAuditActions(srv); !slices.Contains(actions, auditRepoItemDecisionAllowCI) {
		t.Fatalf("audit = %v", actions)
	}
}
