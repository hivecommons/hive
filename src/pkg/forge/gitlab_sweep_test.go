package forge

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// gitLabSweepServer answers GET requests by escaped path (query ignored) from
// routes and records every write.
type gitLabSweepServer struct {
	routes map[string]string
	status map[string]int
	writes []string
	bodies []string
	query  map[string]string
}

func newGitLabSweepServer(t *testing.T, s *gitLabSweepServer) *gitLabForge {
	t.Helper()
	s.query = map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.EscapedPath(), gitLabAPIPath)
		if r.Method != http.MethodGet {
			b, _ := io.ReadAll(r.Body)
			s.writes = append(s.writes, r.Method+" "+path)
			s.bodies = append(s.bodies, string(b))
			_, _ = w.Write([]byte(`{}`))
			return
		}
		s.query[path] = r.URL.RawQuery
		if code, ok := s.status[path]; ok {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{"message":"404 Not found"}`))
			return
		}
		body, ok := s.routes[path]
		if !ok {
			t.Errorf("unexpected GET %s", path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	f, err := newGitLabForge("test-token", Options{BaseURL: srv.URL, Org: "acme"})
	if err != nil {
		t.Fatalf("newGitLabForge: %v", err)
	}
	return f
}

const glSweepProject = "/projects/acme%2Fwidgets"

func TestGitLabSweepAPIConstructor(t *testing.T) {
	api, err := NewGitLabSweepAPI("tok", Options{BaseURL: "https://gitlab.example.com", Org: "acme"})
	if err != nil || api.Kind() != KindGitLab {
		t.Fatalf("NewGitLabSweepAPI = %v, %v", api, err)
	}
}

func TestGitLabPullFacts(t *testing.T) {
	for _, tc := range []struct {
		name      string
		json      string
		state     string
		merged    bool
		mergeable bool
		draft     bool
	}{
		{"open mergeable", `{"iid":5,"state":"opened","detailed_merge_status":"mergeable","merge_status":"can_be_merged","sha":"abc","target_branch":"main","author":{"username":"alice"},"labels":["lgtm"]}`, "open", false, true, false},
		{"detailed status blocks", `{"iid":5,"state":"opened","detailed_merge_status":"ci_still_running","merge_status":"can_be_merged","sha":"abc"}`, "open", false, false, false},
		{"old instance merge_status", `{"iid":5,"state":"opened","merge_status":"can_be_merged","sha":"abc"}`, "open", false, true, false},
		{"old instance conflict", `{"iid":5,"state":"opened","merge_status":"cannot_be_merged","sha":"abc"}`, "open", false, false, false},
		{"merged", `{"iid":5,"state":"merged","sha":"abc"}`, "closed", true, false, false},
		{"closed", `{"iid":5,"state":"closed","sha":"abc"}`, "closed", false, false, false},
		{"draft", `{"iid":5,"state":"opened","draft":true,"sha":"abc"}`, "open", false, false, true},
		{"legacy wip", `{"iid":5,"state":"opened","work_in_progress":true,"sha":"abc"}`, "open", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGitLabSweepServer(t, &gitLabSweepServer{routes: map[string]string{glSweepProject + "/merge_requests/5": tc.json}})
			pr, err := f.PullFacts(context.Background(), "widgets", 5)
			if err != nil {
				t.Fatal(err)
			}
			if pr.State != tc.state || pr.Merged != tc.merged || pr.Mergeable != tc.mergeable || pr.Draft != tc.draft || pr.HeadSHA != "abc" || pr.Number != 5 {
				t.Errorf("PullFacts = %+v", pr)
			}
		})
	}
	f := newGitLabSweepServer(t, &gitLabSweepServer{routes: map[string]string{glSweepProject + "/merge_requests/5": `{"iid":5,"state":"opened","sha":"abc","target_branch":"main","author":{"username":"alice"},"labels":["lgtm"]}`}})
	pr, _ := f.PullFacts(context.Background(), "widgets", 5)
	if pr.Author != "alice" || pr.Base != "main" || len(pr.Labels) != 1 || pr.Labels[0] != "lgtm" {
		t.Errorf("PullFacts = %+v", pr)
	}
}

func TestGitLabCombinedStatus(t *testing.T) {
	for _, tc := range []struct {
		name     string
		statuses string
		state    string
		total    int
	}{
		{"none", `[]`, "", 0},
		{"all skipped", `[{"name":"a","status":"skipped"}]`, "", 0},
		{"success", `[{"name":"a","status":"success"},{"name":"b","status":"skipped"}]`, "success", 1},
		{"running", `[{"name":"a","status":"success"},{"name":"b","status":"running"}]`, "pending", 2},
		{"failed", `[{"name":"a","status":"failed"},{"name":"b","status":"running"}]`, "failure", 2},
		{"canceled", `[{"name":"a","status":"canceled"}]`, "failure", 1},
		{"allowed failure", `[{"name":"a","status":"success"},{"name":"b","status":"failed","allow_failure":true}]`, "success", 2},
		{"blocking manual", `[{"name":"a","status":"manual"}]`, "pending", 1},
		{"optional manual", `[{"name":"a","status":"success"},{"name":"deploy","status":"manual","allow_failure":true}]`, "success", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGitLabSweepServer(t, &gitLabSweepServer{routes: map[string]string{glSweepProject + "/repository/commits/abc/statuses": tc.statuses}})
			state, total, err := f.CombinedStatus(context.Background(), "widgets", "abc")
			if err != nil || state != tc.state || total != tc.total {
				t.Errorf("CombinedStatus = %q, %d, %v; want %q, %d", state, total, err, tc.state, tc.total)
			}
		})
	}
	f := newGitLabSweepServer(t, &gitLabSweepServer{})
	if _, _, err := f.CombinedStatus(context.Background(), "widgets", " "); err == nil {
		t.Error("empty sha: want an error")
	}
}

func TestGitLabLabelLastAdded(t *testing.T) {
	const events = glSweepProject + "/merge_requests/5/resource_label_events"
	const versions = glSweepProject + "/merge_requests/5/versions"
	for _, tc := range []struct {
		name        string
		events      string
		versions    string
		ok          bool
		login       string
		pushedAfter bool
	}{
		{
			name:     "added, no push since",
			events:   `[{"id":1,"user":{"username":"maint"},"created_at":"2026-01-01T10:00:00Z","action":"add","label":{"name":"LGTM"}}]`,
			versions: `[{"id":1,"head_commit_sha":"abc","created_at":"2026-01-01T09:00:00Z"}]`,
			ok:       true, login: "maint",
		},
		{
			name:     "push after the label",
			events:   `[{"id":1,"user":{"username":"maint"},"created_at":"2026-01-01T10:00:00Z","action":"add","label":{"name":"lgtm"}}]`,
			versions: `[{"id":2,"head_commit_sha":"def","created_at":"2026-01-01T11:00:00Z"},{"id":1,"head_commit_sha":"abc","created_at":"2026-01-01T09:00:00Z"}]`,
			ok:       true, login: "maint", pushedAfter: true,
		},
		{
			name:   "removed last",
			events: `[{"id":1,"user":{"username":"maint"},"created_at":"2026-01-01T10:00:00Z","action":"add","label":{"name":"lgtm"}},{"id":2,"user":{"username":"maint"},"created_at":"2026-01-01T11:00:00Z","action":"remove","label":{"name":"lgtm"}}]`,
		},
		{
			name:     "re-added by another user, out of order in the response",
			events:   `[{"id":3,"user":{"username":"second"},"created_at":"2026-01-01T12:00:00Z","action":"add","label":{"name":"lgtm"}},{"id":1,"user":{"username":"first"},"created_at":"2026-01-01T10:00:00Z","action":"add","label":{"name":"lgtm"}},{"id":2,"user":{"username":"first"},"created_at":"2026-01-01T11:00:00Z","action":"remove","label":{"name":"lgtm"}}]`,
			versions: `[{"id":1,"head_commit_sha":"abc","created_at":"2026-01-01T11:30:00Z"}]`,
			ok:       true, login: "second",
		},
		{
			name:   "other labels and deleted labels only",
			events: `[{"id":1,"user":{"username":"maint"},"created_at":"2026-01-01T10:00:00Z","action":"add","label":{"name":"bug"}},{"id":2,"user":{"username":"maint"},"created_at":"2026-01-01T10:00:00Z","action":"add","label":null}]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			routes := map[string]string{events: tc.events}
			if tc.versions != "" {
				routes[versions] = tc.versions
			}
			f := newGitLabSweepServer(t, &gitLabSweepServer{routes: routes})
			add, ok, err := f.LabelLastAdded(context.Background(), "widgets", 5, "lgtm")
			if err != nil || ok != tc.ok || add.Login != tc.login || add.PushedAfter != tc.pushedAfter {
				t.Errorf("LabelLastAdded = %+v, %v, %v", add, ok, err)
			}
		})
	}
}

func TestGitLabPermission(t *testing.T) {
	const users = "/users"
	const member = glSweepProject + "/members/all/9"
	for _, tc := range []struct {
		name   string
		users  string
		member string
		status int
		want   string
	}{
		{"developer", `[{"id":9,"username":"Dev"}]`, `{"access_level":30,"state":"active"}`, 0, "write"},
		{"maintainer", `[{"id":9,"username":"dev"}]`, `{"access_level":40,"state":"active"}`, 0, "admin"},
		{"owner", `[{"id":9,"username":"dev"}]`, `{"access_level":50}`, 0, "owner"},
		{"reporter", `[{"id":9,"username":"dev"}]`, `{"access_level":20,"state":"active"}`, 0, "read"},
		{"awaiting", `[{"id":9,"username":"dev"}]`, `{"access_level":40,"state":"awaiting"}`, 0, "none"},
		{"not a member", `[{"id":9,"username":"dev"}]`, "", http.StatusNotFound, "none"},
		{"no such user", `[]`, "", 0, "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &gitLabSweepServer{routes: map[string]string{users: tc.users, member: tc.member}, status: map[string]int{}}
			if tc.status != 0 {
				s.status[member] = tc.status
			}
			f := newGitLabSweepServer(t, s)
			got, err := f.Permission(context.Background(), "widgets", "dev")
			if err != nil || got != tc.want {
				t.Errorf("Permission = %q, %v; want %q", got, err, tc.want)
			}
			if q := s.query[users]; q != "username=dev" {
				t.Errorf("users query = %q", q)
			}
		})
	}
	s := &gitLabSweepServer{routes: map[string]string{users: `[{"id":9,"username":"dev"}]`}, status: map[string]int{member: http.StatusForbidden}}
	f := newGitLabSweepServer(t, s)
	if _, err := f.Permission(context.Background(), "widgets", "dev"); err == nil {
		t.Error("403 on the member read: want an error, not \"none\"")
	}
}

func TestGitLabRecentlyMergedPulls(t *testing.T) {
	s := &gitLabSweepServer{routes: map[string]string{glSweepProject + "/merge_requests": `[
		{"iid":3,"state":"merged","title":"Fix","description":"Closes #4","target_branch":"dev","author":{"username":"alice"},"merged_at":"2026-01-01T10:00:00Z"},
		{"iid":2,"state":"merged","title":"No time","author":{"username":"bob"}}
	]`}}
	f := newGitLabSweepServer(t, s)
	out, err := f.RecentlyMergedPulls(context.Background(), "widgets", 50)
	if err != nil {
		t.Fatal(err)
	}
	want := MergedPull{Number: 3, Author: "alice", Title: "Fix", Body: "Closes #4", Base: "dev", MergedAt: time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)}
	if len(out) != 1 || out[0].Number != want.Number || out[0].Body != want.Body || out[0].Base != want.Base || !out[0].MergedAt.Equal(want.MergedAt) || out[0].Author != want.Author {
		t.Errorf("RecentlyMergedPulls = %+v", out)
	}
	q := s.query[glSweepProject+"/merge_requests"]
	for _, part := range []string{"state=merged", "order_by=updated_at", "sort=desc", "per_page=50"} {
		if !strings.Contains(q, part) {
			t.Errorf("query %q lacks %q", q, part)
		}
	}
}

func TestGitLabIssueFactsAndNotes(t *testing.T) {
	s := &gitLabSweepServer{routes: map[string]string{
		glSweepProject + "/issues/4":                       `{"iid":4,"state":"opened","author":{"username":"carol"},"labels":["bug"],"created_at":"2026-01-01T09:00:00Z"}`,
		glSweepProject + "/issues/4/notes":                 `[{"body":"<!-- marker -->","system":false},{"body":"closed via merge request !3","system":true}]`,
		glSweepProject + "/issues/4/resource_state_events": `[{"state":"closed"},{"state":"reopened"}]`,
		glSweepProject + "/issues/6/resource_state_events": `[{"state":"closed"}]`,
	}}
	f := newGitLabSweepServer(t, s)
	ctx := context.Background()
	facts, err := f.IssueFacts(ctx, "widgets", 4)
	if err != nil || facts.State != "open" || facts.IsPull || facts.Author != "carol" || len(facts.Labels) != 1 {
		t.Errorf("IssueFacts = %+v, %v", facts, err)
	}
	bodies, err := f.IssueCommentBodies(ctx, "widgets", 4)
	if err != nil || len(bodies) != 1 || bodies[0] != "<!-- marker -->" {
		t.Errorf("IssueCommentBodies = %v, %v", bodies, err)
	}
	if r, err := f.IssueReopened(ctx, "widgets", 4); err != nil || !r {
		t.Errorf("IssueReopened(4) = %v, %v", r, err)
	}
	if r, err := f.IssueReopened(ctx, "widgets", 6); err != nil || r {
		t.Errorf("IssueReopened(6) = %v, %v", r, err)
	}
}

func TestGitLabCloseIssueAndSelf(t *testing.T) {
	s := &gitLabSweepServer{routes: map[string]string{"/user": `{"username":"hive-bot"}`}}
	f := newGitLabSweepServer(t, s)
	ctx := context.Background()
	if err := f.CloseIssue(ctx, "widgets", 4); err != nil {
		t.Fatal(err)
	}
	if len(s.writes) != 1 || s.writes[0] != "PUT "+glSweepProject+"/issues/4" {
		t.Errorf("writes = %v", s.writes)
	}
	var body map[string]string
	if err := json.Unmarshal([]byte(s.bodies[0]), &body); err != nil || body["state_event"] != "close" {
		t.Errorf("close body = %q", s.bodies[0])
	}
	if self, err := f.Self(ctx); err != nil || self != "hive-bot" {
		t.Errorf("Self = %q, %v", self, err)
	}
	empty := newGitLabSweepServer(t, &gitLabSweepServer{routes: map[string]string{"/user": `{}`}})
	if _, err := empty.Self(ctx); err == nil {
		t.Error("user without a username: want an error")
	}
}
