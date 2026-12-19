package dashboard

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

const releaseFiledForHelpBody = "Do the thing.\n\n<!-- hive:filed-for-help scanner -->"

// hivecommons/hive#24141: "Let scanner work on this" on the issue row posts a
// note naming the maintainer, drops the marker from the body and answers a
// row result; the operator ledger records it under its own name.
func TestRepoItemReleaseFiledForHelpOnIssue(t *testing.T) {
	m := &repoItemDecisionMock{issueBody: releaseFiledForHelpBody}
	s := newRepoItemDecisionServer(t, m)
	body := `{"decision":"release-filed-for-help","type":"issue","comment":"go ahead"}`
	w := postRepoItemDecision(t, s, 7, "writer", body)
	if w.Code != http.StatusOK {
		t.Fatalf("release: %d %s", w.Code, w.Body.String())
	}
	if len(m.comments) != 1 || !strings.Contains(m.comments[0], "@writer released this issue to `scanner`") || !strings.Contains(m.comments[0], "go ahead") {
		t.Fatalf("release note: %v", m.comments)
	}
	if len(m.edits) != 1 || m.editPaths[0] != "/repos/testorg/testrepo/issues/7" || m.edits[0]["body"] != "Do the thing." {
		t.Fatalf("marker strip: paths=%v edits=%v", m.editPaths, m.edits)
	}
	var resp repoItemDecisionResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Status != "released" || resp.Result == nil || resp.Result.Action != rowActionReleasedToFiler || resp.Result.Target.Kind != "issue" || !strings.Contains(resp.Result.Next, "`scanner` may claim it") {
		t.Fatalf("result: %+v", resp.Result)
	}
	if !slices.Contains(decisionAuditActions(s), auditRepoItemDecisionReleaseFiled) {
		t.Fatalf("audit: %v", decisionAuditActions(s))
	}
	if !s.filedForHelpReleasedSince("testorg/testrepo", 7, time.Time{}, time.Now()) {
		t.Fatal("the tracker must drop the marker before the next poll")
	}
	if a, ok := operatorActionFromBody("decision", []byte(body)); !ok || a.Action != operatorActionReleaseFiledForHelp {
		t.Fatalf("ledger action: %+v %v", a, ok)
	}
}

// On a PR row the release acts on the issue the park names, and the result
// says the merge gate lets the PR through next.
func TestRepoItemReleaseFiledForHelpOnPR(t *testing.T) {
	m := &repoItemDecisionMock{issueBody: releaseFiledForHelpBody}
	s := newRepoItemDecisionServer(t, m)
	body := `{"decision":"release-filed-for-help","type":"pr","issue":7}`
	w := postRepoItemDecision(t, s, 8, "writer", body)
	if w.Code != http.StatusOK {
		t.Fatalf("release: %d %s", w.Code, w.Body.String())
	}
	if len(m.edits) != 1 || m.editPaths[0] != "/repos/testorg/testrepo/issues/7" || len(m.comments) != 1 {
		t.Fatalf("must release issue #7 only: paths=%v comments=%v", m.editPaths, m.comments)
	}
	var resp repoItemDecisionResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Result == nil || resp.Result.Target.Kind != "pr" || resp.Result.Target.Number != 8 || !strings.Contains(resp.Result.Next, "merge gate") {
		t.Fatalf("result: %+v", resp.Result)
	}
	if a, ok := operatorActionFromBody("decision", []byte(body)); !ok || a.Target != "#7" {
		t.Fatalf("ledger target: %+v %v", a, ok)
	}
}

func TestRepoItemReleaseFiledForHelpGuards(t *testing.T) {
	for _, tc := range []struct {
		name, user, body, issueBody, state string

		number, commentError, want int

		paused bool
	}{
		{name: "anonymous", number: 7, want: http.StatusUnauthorized},
		{name: "read-only", user: "reader", number: 7, want: http.StatusForbidden},
		{name: "no marker", user: "writer", number: 7, issueBody: "Plain issue.", want: http.StatusConflict},
		{name: "closed", user: "writer", number: 7, state: "closed", want: http.StatusConflict},
		{name: "PR without its issue", user: "writer", number: 8, body: `{"decision":"release-filed-for-help","type":"pr"}`, want: http.StatusBadRequest},
		{name: "PR naming itself", user: "writer", number: 8, body: `{"decision":"release-filed-for-help","type":"pr","issue":8}`, want: http.StatusBadRequest},
		{name: "PR naming a PR", user: "writer", number: 8, body: `{"decision":"release-filed-for-help","type":"pr","issue":9}`, want: http.StatusBadRequest},
		{name: "note refused", user: "writer", number: 7, commentError: http.StatusForbidden, want: http.StatusBadGateway},
		{name: "repo paused", user: "writer", number: 7, paused: true, want: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issueBody := tc.issueBody
			if issueBody == "" {
				issueBody = releaseFiledForHelpBody
			}
			m := &repoItemDecisionMock{issueBody: issueBody, issueState: tc.state, commentError: tc.commentError}
			s := newRepoItemDecisionServer(t, m)
			if tc.paused {
				s.deps.Config.Project.PausedRepos = []config.RepoPause{{Repo: "testrepo", Reason: "read only"}}
			}
			body := tc.body
			if body == "" {
				body = `{"decision":"release-filed-for-help","type":"issue"}`
			}
			w := postRepoItemDecision(t, s, tc.number, tc.user, body)
			if w.Code != tc.want {
				t.Fatalf("got %d want %d: %s", w.Code, tc.want, w.Body.String())
			}
			if len(m.edits) != 0 || strings.Contains(w.Body.String(), `"status":"released"`) {
				t.Fatalf("a refused release must not edit the issue: %v %s", m.edits, w.Body.String())
			}
			if tc.commentError == 0 && len(m.comments) != 0 {
				t.Fatalf("a refused release posted a note: %v", m.comments)
			}
			if tc.paused && !strings.Contains(w.Body.String(), `"action":"refused"`) {
				t.Fatalf("pause must explain the refusal: %s", w.Body.String())
			}
		})
	}
}

func TestFiledForHelpOperatorReleaseNote(t *testing.T) {
	note := github.FiledForHelpOperatorReleaseNote("@alice", "quality", "")
	if !strings.HasPrefix(note, "@alice released this issue to `quality` from the Hive dashboard.") || strings.Contains(note, "@@") {
		t.Fatalf("note = %q", note)
	}
	if got := github.FiledForHelpOperatorReleaseNote("", "quality", ""); !strings.HasPrefix(got, "A maintainer released") {
		t.Fatalf("anonymous note = %q", got)
	}
}

// hivecommons/hive#24893: the filer's ready branch is named in the release
// note so it opens the pull request instead of redoing the work.
func TestRepoItemReleaseFiledForHelpNamesReadyBranch(t *testing.T) {
	m := &repoItemDecisionMock{issueBody: releaseFiledForHelpBody, priorComments: []string{
		"Tests are ready on branch `quality/cover-scripts` ... I could not open the pull request.\n\n-- hive: agent=scanner backend=claude model=claude-sonnet-5-5",
		"Another agent pushed branch `hive/other`.\n\n-- hive: agent=other backend=claude model=x",
		"please rebase branch `main`", "unrelated"}}
	s := newRepoItemDecisionServer(t, m)
	w := postRepoItemDecision(t, s, 7, "writer", `{"decision":"release-filed-for-help","type":"issue"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("release: %d %s", w.Code, w.Body.String())
	}
	if len(m.comments) != 1 || !strings.Contains(m.comments[0], "already pushed its fix to branch `quality/cover-scripts`") {
		t.Fatalf("release note: %v", m.comments)
	}
}

func TestRepoItemReleaseFiledForHelpOmitsUnverifiedBranch(t *testing.T) {
	m := &repoItemDecisionMock{issueBody: releaseFiledForHelpBody, priorComments: []string{
		"A comment with an authenticated author, but no branch.",
		"Tests are ready on branch `quality/cover-scripts`.\n\n-- hive: agent=scanner backend=claude model=claude-sonnet-5-5",
	}}
	s := newRepoItemDecisionServer(t, m)
	w := postRepoItemDecision(t, s, 7, "writer", `{"decision":"release-filed-for-help","type":"issue"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("release: %d %s", w.Code, w.Body.String())
	}
	if len(m.comments) != 1 || strings.Contains(m.comments[0], "quality/cover-scripts") {
		t.Fatalf("release note should omit a branch with no verified author: %v", m.comments)
	}
}

// A refused body edit and an edit that leaves the marker are both reported,
// never answered as a release.
func TestRepoItemReleaseFiledForHelpReportsRefusedEdit(t *testing.T) {
	for name, m := range map[string]*repoItemDecisionMock{
		"edit refused": {issueBody: releaseFiledForHelpBody, editError: http.StatusForbidden},
		"marker kept":  {issueBody: releaseFiledForHelpBody, editEcho: releaseFiledForHelpBody},
	} {
		t.Run(name, func(t *testing.T) {
			s := newRepoItemDecisionServer(t, m)
			w := postRepoItemDecision(t, s, 7, "writer", `{"decision":"release-filed-for-help","type":"issue"}`)
			if (w.Code != http.StatusBadGateway && w.Code != http.StatusInternalServerError) || !strings.Contains(w.Body.String(), "release note is posted") || strings.Contains(w.Body.String(), `"status":"released"`) {
				t.Fatalf("got %d: %s", w.Code, w.Body.String())
			}
			if len(m.comments) != 2 || !strings.Contains(m.comments[1], "Correction:") {
				t.Fatalf("a failed release must post a correction after the note: %v", m.comments)
			}
			if s.filedForHelpReleasedSince("testorg/testrepo", 7, time.Time{}, time.Now()) {
				t.Fatal("a failed release must not hide the marker from the tracker")
			}
		})
	}
}
