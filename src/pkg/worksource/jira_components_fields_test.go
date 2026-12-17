package worksource

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// jiraFieldsOnlyServer behaves like Jira Cloud's enhanced search and the
// single-issue endpoint: it returns only the fields the request names. Every
// field list it receives is recorded so a test can assert on what the real
// request builders sent.
func jiraFieldsOnlyServer(t *testing.T, apiVersion string, seen *[][]string) *httptest.Server {
	t.Helper()
	issue := func(requested []string) map[string]any {
		all := map[string]any{
			"summary":    "Edge outage",
			"status":     map[string]any{"name": "To Do"},
			"labels":     []string{},
			"components": []map[string]any{{"id": "1", "name": "Edge"}},
			"created":    "2024-01-02T03:04:05.000+0000",
			"updated":    "2024-01-03T03:04:05.000+0000",
		}
		fields := map[string]any{}
		for _, f := range requested {
			if v, ok := all[f]; ok {
				fields[f] = v
			}
		}
		return map[string]any{"key": "ENG-1", "fields": fields}
	}
	record := func(fields []string) []string {
		*seen = append(*seen, fields)
		return fields
	}
	prefix := "/rest/api/" + apiVersion + "/"
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == prefix+"search/jql":
			var body struct {
				Fields []string `json:"fields"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode search body: %v", err)
			}
			requested := record(body.Fields)
			_ = json.NewEncoder(w).Encode(map[string]any{"issues": []any{issue(requested)}, "isLast": true})
		case r.Method == http.MethodGet && r.URL.Path == prefix+"search":
			requested := record(strings.Split(r.URL.Query().Get("fields"), ","))
			_ = json.NewEncoder(w).Encode(map[string]any{"issues": []any{issue(requested)}, "startAt": 0, "maxResults": jiraMaxResults, "total": 1})
		case r.Method == http.MethodGet && r.URL.Path == prefix+"issue/ENG-1":
			requested := record(strings.Split(r.URL.Query().Get("fields"), ","))
			_ = json.NewEncoder(w).Encode(issue(requested))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
}

// TestJiraRequestsAskForComponents guards the component routing rules: Jira
// Cloud's enhanced search returns only the requested fields, so dropping
// "components" from the search or fetch field list would silently send every
// issue to the fallback repo.
func TestJiraRequestsAskForComponents(t *testing.T) {
	rules := []JiraRepoRule{{Component: "Edge", Repo: "org/edge"}}
	for _, tc := range []struct {
		name       string
		deployment string
		apiVersion string
	}{
		{"cloud", "", "3"},
		{"datacenter", jiraDeploymentDataCenter, "2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var seen [][]string
			srv := jiraFieldsOnlyServer(t, tc.apiVersion, &seen)
			defer srv.Close()
			ws := NewJiraSource(JiraConfig{
				Deployment: tc.deployment,
				BaseURL:    srv.URL,
				Email:      "bot@x.com",
				Username:   "bot",
				APIToken:   "tok",
				Password:   "pw",
				Repo:       "org/default",
				RepoRules:  rules,
			})
			got, err := ws.ListIssues(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if len(seen) != 1 || !slices.Contains(seen[0], "components") {
				t.Fatalf("search fields = %v, want components requested", seen)
			}
			if len(got) != 1 || got[0].Repo != "org/edge" {
				t.Fatalf("issues = %+v, want one routed to org/edge", got)
			}

			src, ok := ws.(*jiraSource)
			if !ok {
				t.Fatalf("source type %T", ws)
			}
			issue, err := src.fetchIssue(context.Background(), "ENG-1")
			if err != nil {
				t.Fatal(err)
			}
			if len(seen) != 2 || !slices.Contains(seen[1], "components") {
				t.Fatalf("fetch fields = %v, want components requested", seen)
			}
			if got := src.repoFor(issue.Fields); got != "org/edge" {
				t.Fatalf("fetched issue repo = %q, want org/edge", got)
			}
		})
	}
}

// TestBuildJiraSourceRejectsBadRepoRules checks that repos rules loaded from
// hive.yaml go through the same validation as the dashboard PUT: a rule with
// no selector or a repo that is not owner/name fails the source build instead
// of being ignored or routed into Issue.Repo.
func TestBuildJiraSourceRejectsBadRepoRules(t *testing.T) {
	base := func(rules ...config.JiraRepoRuleConfig) config.WorkSourceConfig {
		return config.WorkSourceConfig{Type: "jira", Jira: config.JiraSourceConfig{
			BaseURL: "https://example.atlassian.net",
			Email:   "bot@x.com",
			Repo:    "org/default",
			Repos:   rules,
		}}
	}
	for _, tc := range []struct {
		name    string
		rule    config.JiraRepoRuleConfig
		wantErr string
	}{
		{"no selector", config.JiraRepoRuleConfig{Repo: "org/edge"}, "needs a component or a label"},
		{"bare repo", config.JiraRepoRuleConfig{Component: "Edge", Repo: "foo"}, "owner/name"},
		{"empty repo", config.JiraRepoRuleConfig{Label: "edge"}, "owner/name"},
		{"dot segment", config.JiraRepoRuleConfig{Component: "Edge", Repo: "org/.."}, "owner/name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := buildJiraSource(base(tc.rule), PrimaryDeps{})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("buildJiraSource err = %v, want it to mention %q", err, tc.wantErr)
			}
		})
	}

	ws, err := buildJiraSource(base(
		config.JiraRepoRuleConfig{Component: " Edge ", Repo: " org/edge "},
		config.JiraRepoRuleConfig{Label: "auth", Repo: "org/.github"},
	), PrimaryDeps{})
	if err != nil {
		t.Fatalf("valid rules rejected: %v", err)
	}
	src, ok := ws.(*jiraSource)
	if !ok {
		t.Fatalf("source type %T", ws)
	}
	if len(src.cfg.RepoRules) != 2 || src.cfg.RepoRules[0].Repo != "org/edge" {
		t.Fatalf("RepoRules = %+v", src.cfg.RepoRules)
	}
}
