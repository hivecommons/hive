package dashboard

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// The hub hands out an issue whose only cover is an ended task's draft with
// the instruction to finish that draft. The draft belongs to whoever opened
// it, so a worker that finished it was booked idle: "PR author does not match
// contributor". Seen on hivecommons/hive#27417, where the worker pushed the
// fix to draft #27420 and marked it ready.

const finishedDraftURL = "https://github.com/myorg/repo1/pull/202"

// finishedDraftGitHub serves pull request #202 of myorg/repo1, opened by
// first-worker before the task, as it is when the task completes. Everything
// else is a 404.
func finishedDraftGitHub(t *testing.T, draft bool, state string) *ghpkg.Client {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodGet || r.URL.Path != "/repos/myorg/repo1/pulls/202" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number": 202, "state": state, "draft": draft, "title": "Fix the widget", "body": "Fixes #101",
			"html_url":   finishedDraftURL,
			"created_at": time.Now().Add(-3 * time.Hour).UTC().Format(time.RFC3339),
			"user":       map[string]any{"login": "first-worker"},
			"head":       map[string]any{"ref": "fix-101-test-first"},
			"base":       map[string]any{"repo": map[string]any{"name": "repo1", "full_name": "myorg/repo1"}},
		})
	}))
	t.Cleanup(ts.Close)
	return ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestFinishedDraftIsCreditedToTheWorkerToldToFinishIt(t *testing.T) {
	for _, tc := range []struct {
		name        string
		personDraft bool   // the draft has no hive mark: the issue is handed out as fresh work
		draft       bool   // #202 is still a draft at completion
		state       string // #202 on GitHub at completion
		reported    string // pr_url on task_complete
		verdict     string // verdict on task_complete
		resume      string // "", "reconnect" or "restart" before the completion
		want        string
	}{
		{name: "finished, relay reported it", state: "open", reported: finishedDraftURL, want: completionVerdictShipped},
		{name: "finished, relay dropped it as older than the task", state: "open", want: completionVerdictShipped},
		{name: "finished after a reconnect", state: "open", resume: "reconnect", want: completionVerdictShipped},
		{name: "finished after a hub restart", state: "open", resume: "restart", want: completionVerdictShipped},
		{name: "still a draft", draft: true, state: "open", reported: finishedDraftURL, want: completionVerdictIdle},
		{name: "closed without a merge", state: "closed", reported: finishedDraftURL, want: completionVerdictIdle},
		{name: "worker said no work was needed", state: "open", reported: finishedDraftURL,
			verdict: completionVerdictNoWorkNeeded, want: completionVerdictNoWorkNeeded},
		{name: "not told to finish it", personDraft: true, state: "open", reported: finishedDraftURL, want: completionVerdictIdle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := unfinishedDraftTestFacts(time.Now().Add(-2 * time.Hour))
			if tc.personDraft {
				facts.Body = "Fixes #101. My own work in progress."
			}
			hub, _ := unfinishedDraftTestHub(t, facts)
			worker := unfinishedDraftTestRelay("myorg", "c-fd-worker")
			assign := hub.selectTask(worker)
			if got := unfinishedDraftTestType(assign); got != "task_assign" {
				t.Fatalf("setup: got %s, want task_assign", got)
			}

			if tc.resume != "" {
				if tc.resume == "restart" {
					hub = restartedHub(t)
				}
				worker = unfinishedDraftTestRelay("myorg", "c-fd-worker")
				(&wsSession{h: hub, contributor: worker}).handleTaskProgress(WSMessage{
					Type: "task_progress", TaskID: assign.TaskID, TaskGen: assign.TaskGen,
					Repo: "myorg/repo1", Number: 101, Kind: "issue", Status: "working",
				})
				worker.mu.Lock()
				held := worker.currentTask != nil && worker.currentTask.TaskID == assign.TaskID
				worker.mu.Unlock()
				if !held {
					t.Fatal("setup: the task was not resumed from its lease")
				}
			}

			hub.server.deps.GHClient = finishedDraftGitHub(t, tc.draft, tc.state)
			(&wsSession{h: hub, contributor: worker}).handleTaskComplete(WSMessage{
				Type: "task_complete", TaskID: assign.TaskID, TaskGen: assign.TaskGen, Result: "completed",
				PRURL: tc.reported, Verdict: tc.verdict,
			})

			_, run := runRecordFor(t, hub, assign.TaskID)
			if run.Verdict != tc.want {
				t.Fatalf("draft #202 at completion: verdict = %q, want %q", run.Verdict, tc.want)
			}
			wantURL := ""
			if tc.want == completionVerdictShipped {
				wantURL = finishedDraftURL
			}
			if run.PRURL != wantURL || run.PRVerified != (wantURL != "") {
				t.Fatalf("credited pull request = %q (verified %v), want %q", run.PRURL, run.PRVerified, wantURL)
			}
		})
	}
}
