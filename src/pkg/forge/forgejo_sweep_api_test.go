package forge

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func newSweepAPIServer(t *testing.T, routes map[string]string) (SweepAPI, *[]string) {
	t.Helper()
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "token fj-token" {
			t.Errorf("%s %s Authorization = %q", r.Method, r.URL.Path, got)
		}
		key := r.Method + " " + r.URL.Path
		if r.Method == http.MethodPatch {
			b, _ := io.ReadAll(r.Body)
			key += " " + strings.TrimSpace(string(b))
		}
		calls = append(calls, key+"?"+r.URL.RawQuery)
		body, ok := routes[r.Method+" "+r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"not found"}`))
			return
		}
		if body == "500" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if body == "403" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Only admins can query all permissions, repo admins can query all repo permissions, collaborators can query only their own"}`))
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	api, err := NewForgejoSweepAPI("fj-token", Options{BaseURL: srv.URL, Org: "acme"})
	if err != nil {
		t.Fatal(err)
	}
	if api.Kind() != KindForgejo {
		t.Fatalf("Kind() = %q", api.Kind())
	}
	return api, &calls
}

const repoAPI = "/api/v1/repos/acme/widgets"

func TestForgejoSweepAPIReads(t *testing.T) {
	merged := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	mergedJSON, _ := json.Marshal(merged)
	api, calls := newSweepAPIServer(t, map[string]string{
		"GET " + repoAPI + "/pulls/7": `{"number":7,"state":"open","draft":false,"merged":false,"mergeable":true,
			"user":{"login":"hive-bot"},"labels":[{"name":"lgtm"},{"name":""}],"head":{"ref":"feat","sha":"abc"},"base":{"ref":"main"}}`,
		"GET " + repoAPI + "/commits/abc/status": `{"state":"success","total_count":2}`,
		"GET " + repoAPI + "/issues/7/timeline": `[
			{"type":"label","body":"1","user":{"login":"alice"},"label":{"name":"lgtm"}},
			{"type":"comment","body":"hi","user":{"login":"bob"}},
			{"type":"pull_push","body":"{\"is_force_push\":false,\"commit_ids\":[\"abc\"]}","user":{"login":"hive-bot"}},
			{"type":"label","body":"1","user":{"login":"carol"},"label":{"name":"other"}},
			{"type":"label","body":"","user":{"login":"dave"},"label":{"name":"LGTM"}},
			{"type":"label","body":"1","user":{"login":"erin"},"label":{"name":"lgtm"}},
			{"type":"reopen","user":{"login":"erin"}}]`,
		"GET " + repoAPI + "/issues/9/timeline": `[
			{"type":"label","body":"1","user":{"login":"erin"},"label":{"name":"lgtm"}},
			{"type":"comment","body":"thanks","user":{"login":"hive-bot"}},
			{"type":"pull_push","body":"{\"is_force_push\":true,\"commit_ids\":[\"abc\",\"def\"]}","user":{"login":"hive-bot"}}]`,
		"GET " + repoAPI + "/collaborators/erin/permission": `{"permission":"Write"}`,
		"GET " + repoAPI + "/pulls": `[
			{"number":3,"title":"t","body":"Fixes #1","merged":true,"merged_at":` + string(mergedJSON) + `,"user":{"login":"hive-bot"},"base":{"ref":"release"}},
			{"number":4,"merged":false},
			{"number":5,"merged":true}]`,
		"GET " + repoAPI + "/issues/1":          `{"number":1,"state":"open","user":{"login":"reporter"},"labels":[{"name":"bug"}],"created_at":"2026-11-01T00:00:00Z"}`,
		"GET " + repoAPI + "/issues/2":          `{"number":2,"state":"open","pull_request":{"merged":true}}`,
		"GET " + repoAPI + "/issues/1/comments": `[{"body":"a"},{"body":"b"}]`,
		"GET /api/v1/user":                      `{"login":"hive-bot"}`,
		"PATCH " + repoAPI + "/issues/1":        `{}`,
	})
	ctx := context.Background()

	pr, err := api.PullFacts(ctx, "widgets", 7)
	if err != nil {
		t.Fatal(err)
	}
	want := PullFacts{Number: 7, State: "open", Mergeable: true, Author: "hive-bot", Labels: []string{"lgtm"}, HeadSHA: "abc", Base: "main"}
	if !reflect.DeepEqual(pr, want) {
		t.Errorf("PullFacts = %+v, want %+v", pr, want)
	}
	state, total, err := api.CombinedStatus(ctx, "widgets", "abc")
	if err != nil || state != "success" || total != 2 {
		t.Errorf("CombinedStatus = %q %d %v", state, total, err)
	}
	if _, _, err := api.CombinedStatus(ctx, "widgets", " "); err == nil {
		t.Error("CombinedStatus with no sha: want an error")
	}
	add, ok, err := api.LabelLastAdded(ctx, "widgets", 7, "lgtm")
	if err != nil || !ok || add != (LabelAdd{Login: "erin"}) {
		t.Errorf("LabelLastAdded = %+v %v %v, want erin with no push after", add, ok, err)
	}
	add, ok, err = api.LabelLastAdded(ctx, "widgets", 9, "lgtm")
	if err != nil || !ok || add != (LabelAdd{Login: "erin", PushedAfter: true}) {
		t.Errorf("LabelLastAdded(pushed after) = %+v %v %v, want erin with a push after", add, ok, err)
	}
	if _, ok, err := api.LabelLastAdded(ctx, "widgets", 7, "missing"); ok || err != nil {
		t.Errorf("LabelLastAdded(missing) ok=%v err=%v", ok, err)
	}
	reopened, err := api.IssueReopened(ctx, "widgets", 7)
	if err != nil || !reopened {
		t.Errorf("IssueReopened = %v %v", reopened, err)
	}
	perm, err := api.Permission(ctx, "widgets", "erin")
	if err != nil || perm != "write" {
		t.Errorf("Permission = %q %v", perm, err)
	}
	pulls, err := api.RecentlyMergedPulls(ctx, "widgets", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(pulls) != 1 || pulls[0].Number != 3 || pulls[0].Author != "hive-bot" || pulls[0].Title != "t" ||
		pulls[0].Body != "Fixes #1" || pulls[0].Base != "release" || !pulls[0].MergedAt.Equal(merged) {
		t.Errorf("RecentlyMergedPulls = %+v", pulls)
	}
	is, err := api.IssueFacts(ctx, "widgets", 1)
	if err != nil || is.State != "open" || is.IsPull || is.Author != "reporter" || !reflect.DeepEqual(is.Labels, []string{"bug"}) || is.CreatedAt.IsZero() {
		t.Errorf("IssueFacts(1) = %+v %v", is, err)
	}
	if is, err := api.IssueFacts(ctx, "widgets", 2); err != nil || !is.IsPull {
		t.Errorf("IssueFacts(2) = %+v %v", is, err)
	}
	bodies, err := api.IssueCommentBodies(ctx, "widgets", 1)
	if err != nil || !reflect.DeepEqual(bodies, []string{"a", "b"}) {
		t.Errorf("IssueCommentBodies = %v %v", bodies, err)
	}
	if self, err := api.Self(ctx); err != nil || self != "hive-bot" {
		t.Errorf("Self = %q %v", self, err)
	}
	if err := api.CloseIssue(ctx, "widgets", 1); err != nil {
		t.Errorf("CloseIssue: %v", err)
	}
	var sawClose, sawLimit bool
	for _, c := range *calls {
		if strings.HasPrefix(c, "PATCH "+repoAPI+`/issues/1 {"state":"closed"}`) {
			sawClose = true
		}
		if strings.HasPrefix(c, "GET "+repoAPI+"/pulls?") && strings.Contains(c, "state=closed") && strings.Contains(c, "limit=50") {
			sawLimit = true
		}
	}
	if !sawClose || !sawLimit {
		t.Errorf("calls = %v; want the close PATCH and a closed-pulls list with limit 50", *calls)
	}
}

func TestForgejoSweepAPIErrors(t *testing.T) {
	api, _ := newSweepAPIServer(t, map[string]string{
		"GET " + repoAPI + "/issues/7/timeline": `{not json`,
		"GET " + repoAPI + "/issues/8/timeline": `500`,
		"GET " + repoAPI + "/issues/7/comments": `{not json`,
		"GET /api/v1/user":                      `{"login":""}`,
	})
	ctx := context.Background()
	if _, err := api.PullFacts(ctx, "widgets", 1); err == nil {
		t.Error("PullFacts: want an error")
	}
	if _, _, err := api.CombinedStatus(ctx, "widgets", "abc"); err == nil {
		t.Error("CombinedStatus: want an error")
	}
	if _, _, err := api.LabelLastAdded(ctx, "widgets", 7, "lgtm"); err == nil {
		t.Error("LabelLastAdded bad json: want an error")
	}
	if _, _, err := api.LabelLastAdded(ctx, "widgets", 8, "lgtm"); err == nil {
		t.Error("LabelLastAdded 500: want an error")
	}
	if _, err := api.IssueReopened(ctx, "widgets", 7); err == nil {
		t.Error("IssueReopened bad json: want an error")
	}
	if _, err := api.IssueReopened(ctx, "widgets", 8); err == nil {
		t.Error("IssueReopened 500: want an error")
	}
	if _, err := api.Permission(ctx, "widgets", "x"); err == nil {
		t.Error("Permission: want an error")
	}
	if _, err := api.RecentlyMergedPulls(ctx, "widgets", 10); err == nil {
		t.Error("RecentlyMergedPulls: want an error")
	}
	if _, err := api.IssueFacts(ctx, "widgets", 1); err == nil {
		t.Error("IssueFacts: want an error")
	}
	if _, err := api.IssueCommentBodies(ctx, "widgets", 7); err == nil {
		t.Error("IssueCommentBodies bad json: want an error")
	}
	if _, err := api.IssueCommentBodies(ctx, "widgets", 9); err == nil {
		t.Error("IssueCommentBodies 404: want an error")
	}
	if err := api.CloseIssue(ctx, "widgets", 1); err == nil {
		t.Error("CloseIssue: want an error")
	}
	if _, err := api.Self(ctx); err == nil {
		t.Error("Self with no login: want an error")
	}
	if _, err := NewForgejoSweepAPI("t", Options{}); err == nil {
		t.Error("NewForgejoSweepAPI without BaseURL: want an error")
	}
}

func TestForgejoSweepAPISelfError(t *testing.T) {
	api, _ := newSweepAPIServer(t, map[string]string{})
	if _, err := api.Self(context.Background()); err == nil {
		t.Error("Self 404: want an error")
	}
}

// TestForgejoSweepAPISelfForbiddenNamesLogin: with no forgejo.login, a 403
// from GET /user (a repo-limited token or a REST integration JWT without
// read:user, #19920) is an error that names forgejo.login.
func TestForgejoSweepAPISelfForbiddenNamesLogin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"token does not have at least one of required scope(s): [read:user]"}`))
	}))
	defer srv.Close()
	api, err := NewForgejoSweepAPI("fj-token", Options{BaseURL: srv.URL, Org: "acme"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.Self(context.Background()); err == nil || !strings.Contains(err.Error(), "forgejo.login") {
		t.Fatalf("Self = %v, want an error naming forgejo.login", err)
	}
}

// TestForgejoSweepAPISelfConfiguredLogin is #19994: a token limited to
// specific repositories gets 403 from GET /user, and then the configured
// forgejo.login names the hive's own user. Any other answer does not fall
// back to the login: a token that can read its user must be that user.
func TestForgejoSweepAPISelfConfiguredLogin(t *testing.T) {
	for _, c := range []struct {
		name    string
		status  int
		body    string
		want    string
		wantErr bool
	}{
		{"repo-limited token gets 403", http.StatusForbidden, `{"message":"token does not have at least one of required scope(s): [read:user]"}`, "Hive-Bot", false},
		{"token reads the same user", http.StatusOK, `{"login":"hive-bot"}`, "hive-bot", false},
		{"token reads another user", http.StatusOK, `{"login":"someone-else"}`, "", true},
		{"server error is not covered by the login", http.StatusInternalServerError, `{}`, "", true},
		{"404 is not covered by the login", http.StatusNotFound, `{}`, "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var calls []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls = append(calls, r.Method+" "+r.URL.Path)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(c.body))
			}))
			defer srv.Close()
			api, err := NewForgejoSweepAPI("fj-token", Options{BaseURL: srv.URL, Org: "acme", Login: "  Hive-Bot  "})
			if err != nil {
				t.Fatal(err)
			}
			self, err := api.Self(context.Background())
			if c.wantErr {
				if err == nil {
					t.Fatalf("Self = %q, want an error", self)
				}
				return
			}
			if err != nil || self != c.want {
				t.Fatalf("Self = %q, %v; want %q", self, err, c.want)
			}
			if len(calls) != 1 || calls[0] != "GET /api/v1/user" {
				t.Errorf("Self requests = %v, want one GET /api/v1/user", calls)
			}
		})
	}
}

// TestForgejoPermissionForWriteAccessHive is #19914: Forgejo answers the
// permission API about another user only for a repo or site admin, and
// returns 403 to a hive user with write access. The sweep then reads the
// assignee list, which lists the users with write access.
func TestForgejoPermissionForWriteAccessHive(t *testing.T) {
	api, calls := newSweepAPIServer(t, map[string]string{
		"GET " + repoAPI + "/collaborators/fjadmin/permission":  `403`,
		"GET " + repoAPI + "/collaborators/reader/permission":   `403`,
		"GET " + repoAPI + "/collaborators/hive-bot/permission": `{"permission":"write"}`,
		"GET " + repoAPI + "/assignees":                         `[{"login":"hive-bot"},{"login":"FjAdmin"},{"login":""}]`,
	})
	ctx := context.Background()
	if perm, err := api.Permission(ctx, "widgets", "fjadmin"); err != nil || perm != PermissionAssignable {
		t.Errorf("labeller on the assignee list: Permission = %q %v, want %q", perm, err, PermissionAssignable)
	}
	if perm, err := api.Permission(ctx, "widgets", "reader"); err != nil || perm != "none" {
		t.Errorf("labeller missing from the assignee list: Permission = %q %v, want none", perm, err)
	}
	if perm, err := api.Permission(ctx, "widgets", "hive-bot"); err != nil || perm != "write" {
		t.Errorf("own permission: Permission = %q %v, want write", perm, err)
	}
	assigneeReads := 0
	for _, c := range *calls {
		if strings.HasPrefix(c, "GET "+repoAPI+"/assignees") {
			assigneeReads++
		}
	}
	if assigneeReads != 2 {
		t.Errorf("assignee reads = %d, want one per 403 and none for an answered call; calls = %v", assigneeReads, *calls)
	}
}

func TestForgejoPermissionFallbackErrors(t *testing.T) {
	// A 403 with no readable assignee list is an error, never a "none"
	// that reads as a verdict.
	api, _ := newSweepAPIServer(t, map[string]string{
		"GET " + repoAPI + "/collaborators/x/permission": `403`,
		"GET " + repoAPI + "/assignees":                  `500`,
	})
	if perm, err := api.Permission(context.Background(), "widgets", "x"); err == nil || !strings.Contains(err.Error(), "assignee") {
		t.Errorf("Permission = %q %v, want an error that names the assignee read", perm, err)
	}
	// Any status other than 403 stays an error with no fallback.
	api, calls := newSweepAPIServer(t, map[string]string{
		"GET " + repoAPI + "/collaborators/x/permission": `500`,
		"GET " + repoAPI + "/assignees":                  `[{"login":"x"}]`,
	})
	if _, err := api.Permission(context.Background(), "widgets", "x"); err == nil {
		t.Error("Permission 500: want an error")
	}
	for _, c := range *calls {
		if strings.Contains(c, "/assignees") {
			t.Errorf("a 500 read the assignee list: %v", *calls)
		}
	}
}

// TestForgejoPullCommits pins the commit read the queue pass derives the DCO
// verdict from (hivecommons/hive#25939): the nested git commit's message and
// the parent count, paged.
func TestForgejoPullCommits(t *testing.T) {
	api, calls := newSweepAPIServer(t, map[string]string{
		"GET " + repoAPI + "/pulls/66/commits": `[
			{"sha":"aaa","commit":{"message":"fix the widget\n\nSigned-off-by: Dev <dev@example.com>"},"parents":[{"sha":"000"}]},
			{"sha":"bbb","commit":{"message":"merge main into feat"},"parents":[{"sha":"aaa"},{"sha":"999"}]}]`,
	})
	reader, ok := api.(PullCommitReader)
	if !ok {
		t.Fatal("the Forgejo sweep adapter does not implement PullCommitReader")
	}
	commits, err := reader.PullCommits(context.Background(), "widgets", 66)
	if err != nil {
		t.Fatalf("PullCommits: %v", err)
	}
	want := []PullCommit{
		{Message: "fix the widget\n\nSigned-off-by: Dev <dev@example.com>", Parents: 1},
		{Message: "merge main into feat", Parents: 2},
	}
	if !reflect.DeepEqual(commits, want) {
		t.Errorf("commits = %+v, want %+v", commits, want)
	}
	if len(*calls) != 1 || !strings.HasPrefix((*calls)[0], "GET "+repoAPI+"/pulls/66/commits") {
		t.Errorf("calls = %v", *calls)
	}
}

func TestForgejoPullCommitsErrors(t *testing.T) {
	api, _ := newSweepAPIServer(t, map[string]string{
		"GET " + repoAPI + "/pulls/66/commits": `500`,
	})
	reader := api.(PullCommitReader)
	if _, err := reader.PullCommits(context.Background(), "widgets", 66); err == nil || !strings.Contains(err.Error(), "commits") {
		t.Errorf("PullCommits 500: err = %v, want an error that names the commits read", err)
	}
	api2, _ := newSweepAPIServer(t, map[string]string{
		"GET " + repoAPI + "/pulls/66/commits": `{}`,
	})
	if _, err := api2.(PullCommitReader).PullCommits(context.Background(), "widgets", 66); err == nil {
		t.Error("PullCommits decoding an object: want an error")
	}
}
