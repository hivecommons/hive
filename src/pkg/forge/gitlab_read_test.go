package forge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

const glProjectAPI = "/api/v4/projects/acme%2Fwidgets"

// newGitLabReadServer serves canned GET bodies keyed by escaped path (the
// project path stays %2F-encoded) and checks the token on every call. An
// unknown path is a 404.
func newGitLabReadServer(t *testing.T, routes map[string]string) *gitLabForge {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
		if r.Header.Get(gitLabTokenHeader) != "test-token" {
			t.Errorf("%s: PRIVATE-TOKEN = %q", r.URL, r.Header.Get(gitLabTokenHeader))
		}
		body, ok := routes[r.URL.EscapedPath()]
		if !ok {
			http.Error(w, `{"message":"404 Not found"}`, http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return newTestGitLab(t, srv.URL, "acme")
}

func TestGitLabPullViewAndIssueView(t *testing.T) {
	f := newGitLabReadServer(t, map[string]string{
		glProjectAPI + "/merge_requests/7": `{"iid":7,"title":"Add x","description":"Closes #1","state":"opened","draft":true,
			"has_conflicts":false,"merge_status":"can_be_merged","author":{"username":"hive-bot"},"labels":["lgtm"],
			"source_branch":"feat","sha":"abc","target_branch":"main","web_url":"https://gl.example/acme/widgets/-/merge_requests/7",
			"updated_at":"2026-01-02T03:04:05Z"}`,
		glProjectAPI + "/merge_requests/8": `{"iid":8,"state":"merged","has_conflicts":false,"sha":"def"}`,
		glProjectAPI + "/merge_requests/9": `{"iid":9,"state":"opened","has_conflicts":true,"sha":"ghi"}`,
		glProjectAPI + "/issues/1": `{"iid":1,"title":"Bug","description":"broken","state":"opened","author":{"username":"reporter"},
			"labels":["bug"],"assignees":[{"username":"a1"}],"web_url":"https://gl.example/acme/widgets/-/issues/1"}`,
		glProjectAPI + "/issues/2": `{"iid":2,"state":"closed"}`,
	})
	var api ReadAPI = f
	ctx := context.Background()

	pr, err := api.PullView(ctx, "widgets", 7)
	if err != nil {
		t.Fatal(err)
	}
	want := PullView{Number: 7, Title: "Add x", Body: "Closes #1", State: "open", Draft: true, Mergeable: true, Author: "hive-bot",
		Labels: []string{"lgtm"}, HeadRef: "feat", HeadSHA: "abc", Base: "main", URL: "https://gl.example/acme/widgets/-/merge_requests/7",
		UpdatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	if !reflect.DeepEqual(pr, want) {
		t.Errorf("PullView = %+v, want %+v", pr, want)
	}
	if pr, err := api.PullView(ctx, "acme/widgets", 8); err != nil || pr.State != "closed" || !pr.Merged {
		t.Errorf("merged MR: PullView = %+v, %v; want state closed, merged", pr, err)
	}
	if pr, err := api.PullView(ctx, "widgets", 9); err != nil || pr.State != "open" || pr.Mergeable {
		t.Errorf("conflicting MR: PullView = %+v, %v; want open and not mergeable", pr, err)
	}
	if _, err := api.PullView(ctx, "widgets", 99); err == nil || !strings.Contains(err.Error(), "returned status 404") {
		t.Errorf("missing MR: err = %v, want a 404", err)
	}

	is, err := api.IssueView(ctx, "widgets", 1)
	if err != nil {
		t.Fatal(err)
	}
	if is.Number != 1 || is.Title != "Bug" || is.Body != "broken" || is.State != "open" || is.Author != "reporter" || is.IsPull ||
		!reflect.DeepEqual(is.Labels, []string{"bug"}) || !reflect.DeepEqual(is.Assignees, []string{"a1"}) {
		t.Errorf("IssueView = %+v", is)
	}
	if is, err := api.IssueView(ctx, "widgets", 2); err != nil || is.State != "closed" {
		t.Errorf("closed issue: IssueView = %+v, %v", is, err)
	}
}

func TestGitLabCommitStatuses(t *testing.T) {
	f := newGitLabReadServer(t, map[string]string{
		glProjectAPI + "/repository/commits/abc/statuses": `[
			{"name":"build","status":"success","target_url":"u1"},
			{"name":"lint","status":"failed","allow_failure":true},
			{"name":"test","status":"failed","description":"2 failed"}]`,
		glProjectAPI + "/repository/commits/run/statuses":   `[{"name":"build","status":"success"},{"name":"test","status":"running"}]`,
		glProjectAPI + "/repository/commits/green/statuses": `[{"name":"build","status":"success"},{"name":"docs","status":"skipped"},{"name":"deploy","status":"manual","allow_failure":true}]`,
		glProjectAPI + "/repository/commits/none/statuses":  `[]`,
	})
	ctx := context.Background()

	state, statuses, err := f.CommitStatuses(ctx, "widgets", "abc")
	if err != nil {
		t.Fatal(err)
	}
	want := []CommitStatus{
		{Context: "build", State: "success", TargetURL: "u1"},
		{Context: "lint", State: "warning"},
		{Context: "test", State: "failure", Description: "2 failed"},
	}
	if state != "failure" || !reflect.DeepEqual(statuses, want) {
		t.Errorf("CommitStatuses(abc) = %q %+v", state, statuses)
	}
	for sha, wantState := range map[string]string{"run": "pending", "green": "success", "none": "pending"} {
		if state, _, err := f.CommitStatuses(ctx, "widgets", sha); err != nil || state != wantState {
			t.Errorf("CommitStatuses(%s) = %q, %v; want %q", sha, state, err, wantState)
		}
	}
	if _, _, err := f.CommitStatuses(ctx, "widgets", " "); err == nil {
		t.Error("CommitStatuses with no sha: want an error")
	}
}

func TestGitLabReviewsAndComments(t *testing.T) {
	f := newGitLabReadServer(t, map[string]string{
		glProjectAPI + "/merge_requests/7/approvals": `{"approved_by":[{"user":{"id":11,"username":"alice"}}]}`,
		glProjectAPI + "/merge_requests/7/notes": `[
			{"id":101,"body":"nit","author":{"username":"bob"},"type":"DiffNote","created_at":"2026-01-02T03:04:05Z",
			 "position":{"head_sha":"abc","new_path":"main.go","new_line":12}},
			{"id":102,"body":"looks good","author":{"username":"carol"},"type":null},
			{"id":103,"body":"added 1 commit","author":{"username":"bot"},"system":true}]`,
		glProjectAPI + "/issues/7/notes": `[{"id":201,"body":"/claim","author":{"username":"dave"}},{"id":202,"body":"changed label","system":true}]`,
	})
	ctx := context.Background()

	reviews, err := f.PullReviews(ctx, "widgets", 7, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(reviews) != 2 {
		t.Fatalf("PullReviews = %+v, want the approval and the inline note", reviews)
	}
	if r := reviews[0]; r.Author != "alice" || r.State != "APPROVED" || !r.CommentsRead {
		t.Errorf("approval review = %+v", r)
	}
	r := reviews[1]
	if r.ID != 101 || r.Author != "bob" || r.State != "COMMENT" || r.CommitID != "abc" || r.CommentCount != 1 || !r.CommentsRead || len(r.Comments) != 1 {
		t.Fatalf("inline review = %+v", r)
	}
	if c := r.Comments[0]; c.Path != "main.go" || c.Line != 12 || c.Body != "nit" || !strings.HasSuffix(c.URL, "/acme/widgets/-/merge_requests/7#note_101") {
		t.Errorf("inline comment = %+v", c)
	}

	prComments, err := f.PullComments(ctx, "widgets", 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(prComments) != 1 || prComments[0].ID != 102 || prComments[0].Author != "carol" {
		t.Errorf("PullComments = %+v, want carol's general note only", prComments)
	}

	comments, err := f.IssueComments(ctx, "widgets", 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(comments) != 1 || comments[0].Body != "/claim" || comments[0].Author != "dave" ||
		!strings.HasSuffix(comments[0].URL, "/acme/widgets/-/issues/7#note_201") {
		t.Errorf("IssueComments = %+v, want the issue's own note only", comments)
	}
}

func TestGitLabRunJobsAndJobLog(t *testing.T) {
	long := strings.Repeat("x", 50) + "\nline two\nline three\n"
	f := newGitLabReadServer(t, map[string]string{
		glProjectAPI + "/pipelines/5/jobs": `[
			{"id":31,"name":"test","status":"failed","web_url":"j31","pipeline":{"id":5,"sha":"abc"}},
			{"id":32,"name":"build","status":"running","pipeline":{"id":5,"sha":"abc"}}]`,
		glProjectAPI + "/jobs/31/trace": long,
	})
	ctx := context.Background()

	jobs, err := f.RunJobs(ctx, "widgets", 5)
	if err != nil {
		t.Fatal(err)
	}
	want := []ActionJob{
		{ID: 31, RunID: 5, Name: "test", Status: "completed", Conclusion: "failure", HeadSHA: "abc", URL: "j31"},
		{ID: 32, RunID: 5, Name: "build", Status: "in_progress", HeadSHA: "abc"},
	}
	if !reflect.DeepEqual(jobs, want) {
		t.Errorf("RunJobs = %+v, want %+v", jobs, want)
	}

	log, truncated, err := f.JobLog(ctx, "widgets", 31, 1<<20)
	if err != nil || truncated || log != long {
		t.Errorf("JobLog(full) = %q %v %v", log, truncated, err)
	}
	log, truncated, err = f.JobLog(ctx, "widgets", 31, 20)
	if err != nil || !truncated || log != "line three\n" {
		t.Errorf("JobLog(tail) = %q %v %v, want the last whole line", log, truncated, err)
	}
	if _, _, err := f.JobLog(ctx, "widgets", 99, 20); err == nil || !strings.Contains(err.Error(), "returned status 404") {
		t.Errorf("JobLog of a missing job: err = %v, want a 404", err)
	}
	if _, _, err := f.JobLog(ctx, "widgets", 31, 0); err == nil {
		t.Error("JobLog with no limit: want an error")
	}
}
