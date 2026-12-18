package forge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// newGiteaReadServer builds a gitea-kind adapter against a fake Gitea API
// serving routes ("METHOD path" -> body), recording every call it saw. The
// read code is shared with the forgejo kind (gitea_read.go,
// gitea_read_discussion.go), so these tests pin it to the REST shapes Gitea
// itself serves (hivecommons/hive#22079); the Forgejo read tests keep their
// own copy against the forgejo kind.
func newGiteaReadServer(t *testing.T, routes map[string]string) (ReadAPI, *[]string) {
	t.Helper()
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "token gt-token" {
			t.Errorf("%s %s Authorization = %q", r.Method, r.URL.Path, got)
		}
		calls = append(calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		body, ok := routes[r.Method+" "+r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"not found"}`))
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	f, err := NewForge(KindGitea, "gt-token", Options{BaseURL: srv.URL, Org: "acme"})
	if err != nil {
		t.Fatal(err)
	}
	if f.Kind() != KindGitea {
		t.Fatalf("Kind() = %q, want %q", f.Kind(), KindGitea)
	}
	api, ok := f.(ReadAPI)
	if !ok {
		t.Fatalf("%T does not implement ReadAPI", f)
	}
	return api, &calls
}

func TestGiteaReadAPI(t *testing.T) {
	api, _ := newGiteaReadServer(t, map[string]string{
		"GET " + repoAPI + "/pulls/7": `{"number":7,"title":"Add x","body":"Fixes #1","state":"open","draft":true,"mergeable":true,
			"html_url":"https://gt.example/acme/widgets/pulls/7","user":{"login":"hive-bot"},"labels":[{"name":"lgtm"}],
			"head":{"ref":"feat","sha":"abc"},"base":{"ref":"main"}}`,
		"GET " + repoAPI + "/issues/1": `{"number":1,"title":"Bug","body":"broken","state":"open","html_url":"https://gt.example/acme/widgets/issues/1",
			"user":{"login":"reporter"},"labels":[{"name":"bug"}],"assignees":[{"login":"a1"}]}`,
		"GET " + repoAPI + "/commits/abc/status": `{"state":"failure","total_count":2,"statuses":[
			{"context":"ci/build","status":"success","target_url":"u1"},{"context":"ci/test","status":"failure","description":"2 failed"}]}`,
	})
	ctx := context.Background()

	pr, err := api.PullView(ctx, "widgets", 7)
	if err != nil {
		t.Fatal(err)
	}
	want := PullView{Number: 7, Title: "Add x", Body: "Fixes #1", State: "open", Draft: true, Mergeable: true, Author: "hive-bot",
		Labels: []string{"lgtm"}, HeadRef: "feat", HeadSHA: "abc", Base: "main", URL: "https://gt.example/acme/widgets/pulls/7"}
	if !reflect.DeepEqual(pr, want) {
		t.Errorf("PullView = %+v, want %+v", pr, want)
	}

	is, err := api.IssueView(ctx, "widgets", 1)
	if err != nil {
		t.Fatal(err)
	}
	if is.Title != "Bug" || is.Body != "broken" || is.Author != "reporter" || is.IsPull ||
		!reflect.DeepEqual(is.Labels, []string{"bug"}) || !reflect.DeepEqual(is.Assignees, []string{"a1"}) {
		t.Errorf("IssueView = %+v", is)
	}

	state, statuses, err := api.CommitStatuses(ctx, "widgets", "abc")
	if err != nil {
		t.Fatal(err)
	}
	wantStatuses := []CommitStatus{{Context: "ci/build", State: "success", TargetURL: "u1"}, {Context: "ci/test", State: "failure", Description: "2 failed"}}
	if state != "failure" || !reflect.DeepEqual(statuses, wantStatuses) {
		t.Errorf("CommitStatuses = %q %+v", state, statuses)
	}
	if _, _, err := api.CommitStatuses(ctx, "widgets", " "); err == nil {
		t.Error("CommitStatuses with no sha: want an error")
	}
	if _, err := api.PullView(ctx, "widgets", 99); err == nil {
		t.Error("PullView of a missing pull request: want an error")
	}
	// The error names the gitea kind, not the forgejo one the code is
	// shared with.
	if _, err := api.PullView(ctx, "widgets", 99); err == nil || !strings.Contains(err.Error(), "gitea: read pull request") {
		t.Errorf("PullView error = %v, want the gitea label", err)
	}
}

func TestGiteaReadAPIReviewsAndComments(t *testing.T) {
	api, calls := newGiteaReadServer(t, map[string]string{
		"GET " + repoAPI + "/pulls/7/reviews": `[
			{"id":11,"user":{"login":"alice"},"state":"APPROVED","body":"ok","commit_id":"abc","official":true,"html_url":"r11","comments_count":0},
			{"id":12,"user":{"login":"bob"},"state":"REQUEST_CHANGES","body":"fix","commit_id":"old","stale":true,"comments_count":1},
			{"id":13,"user":null,"state":"COMMENT","comments_count":2}]`,
		"GET " + repoAPI + "/pulls/7/reviews/12/comments": `[{"id":21,"user":{"login":"bob"},"path":"a.go","position":0,"original_position":4,
			"body":"nit","commit_id":"","original_commit_id":"old","html_url":"c21"}]`,
		"GET " + repoAPI + "/issues/7/comments": `[{"id":31,"user":{"login":"carol"},"body":"looks good","html_url":"c31"}]`,
	})
	ctx := context.Background()

	reviews, err := api.PullReviews(ctx, "widgets", 7, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(reviews) != 3 {
		t.Fatalf("reviews = %+v", reviews)
	}
	if r := reviews[0]; r.Author != "alice" || r.State != "APPROVED" || r.CommitID != "abc" || !r.Official || !r.CommentsRead || len(r.Comments) != 0 {
		t.Errorf("review 11 = %+v", r)
	}
	r := reviews[1]
	if r.Author != "bob" || r.State != "REQUEST_CHANGES" || !r.Stale || !r.CommentsRead || len(r.Comments) != 1 {
		t.Fatalf("review 12 = %+v", r)
	}
	if c := r.Comments[0]; c.Author != "bob" || c.Path != "a.go" || c.Line != 4 || c.CommitID != "old" || c.Body != "nit" {
		t.Errorf("review 12 comment = %+v", c)
	}
	// The comment-read budget (1) is spent on review 12, so review 13's
	// comments are left unread, and its endpoint is never called.
	if r := reviews[2]; r.Author != "" || r.CommentsRead || r.CommentCount != 2 {
		t.Errorf("review 13 = %+v", r)
	}
	for _, c := range *calls {
		if strings.Contains(c, "/reviews/13/") || strings.Contains(c, "/reviews/11/") {
			t.Errorf("read comments the budget or count rules out: %s", c)
		}
	}

	comments, err := api.IssueComments(ctx, "widgets", 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(comments) != 1 || comments[0].Author != "carol" || comments[0].Body != "looks good" || comments[0].ID != 31 {
		t.Errorf("comments = %+v", comments)
	}
	if _, err := api.PullReviews(ctx, "widgets", 99, 5); err == nil {
		t.Error("reviews of a missing pull request: want an error")
	}
}

func TestGiteaReadAPIRunJobsAndLogs(t *testing.T) {
	long := strings.Repeat("x", 10) + "\nline two\nline three\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "token gt-token" {
			t.Errorf("%s Authorization = %q", r.URL.Path, got)
		}
		switch r.URL.Path {
		case repoAPI + "/actions/runs/5/jobs":
			_, _ = w.Write([]byte(`{"total_count":2,"jobs":[{"id":101,"run_id":5,"name":"build","status":"completed","conclusion":"success"},
				{"id":102,"run_id":5,"name":"test","status":"completed","conclusion":"failure","html_url":"j102"}]}`))
		case repoAPI + "/actions/jobs/102/logs":
			_, _ = w.Write([]byte(long))
		case repoAPI + "/actions/jobs/103/logs":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"token does not have at least one of required scope(s)"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	f, err := NewForge(KindGitea, "gt-token", Options{BaseURL: srv.URL, Org: "acme"})
	if err != nil {
		t.Fatal(err)
	}
	api, ok := f.(ReadAPI)
	if !ok {
		t.Fatalf("%T does not implement ReadAPI", f)
	}
	ctx := context.Background()

	jobs, err := api.RunJobs(ctx, "widgets", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 2 || jobs[1].ID != 102 || jobs[1].Name != "test" || jobs[1].Conclusion != "failure" || jobs[1].URL != "j102" {
		t.Errorf("jobs = %+v", jobs)
	}

	log, truncated, err := api.JobLog(ctx, "widgets", 102, 1<<20)
	if err != nil || truncated || log != long {
		t.Errorf("JobLog whole = %q %v %v", log, truncated, err)
	}
	// A limit inside the first line keeps the tail from the next whole line.
	log, truncated, err = api.JobLog(ctx, "widgets", 102, len(long)-5)
	if err != nil || !truncated || log != "line two\nline three\n" {
		t.Errorf("JobLog tail = %q %v %v", log, truncated, err)
	}
	if _, _, err := api.JobLog(ctx, "widgets", 103, 100); err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("JobLog refused: err = %v, want the 403", err)
	}
	if _, _, err := api.JobLog(ctx, "widgets", 102, 0); err == nil {
		t.Error("JobLog with no limit: want an error")
	}
}
