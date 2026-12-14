package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// newTestClient creates a Client whose internal go-github client points at the
// provided httptest server instead of api.github.com. Like NewClientForTest it
// forgets 404s earlier tests cached against a server that held this port.
func newTestClient(t *testing.T, server *httptest.Server, org string, repos []string) *Client {
	t.Helper()
	ResetREST404NegativeCacheForTest()
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	c := NewClient("fake-token", org, repos, logger, "")
	base, err := url.Parse(server.URL + "/")
	if err != nil {
		t.Fatalf("parse server URL: %v", err)
	}
	c.client.BaseURL = base
	return c
}

// --------------------------------------------------------------------------
// JSON helpers – mirror the shapes go-github expects from the wire.
// --------------------------------------------------------------------------

type wireLabel struct {
	Name string `json:"name"`
}

type wireUser struct {
	Login string `json:"login"`
}

type wirePR struct {
	Number    int         `json:"number"`
	Title     string      `json:"title"`
	User      wireUser    `json:"user"`
	Labels    []wireLabel `json:"labels"`
	Draft     bool        `json:"draft"`
	CreatedAt string      `json:"created_at"`
	UpdatedAt string      `json:"updated_at,omitempty"`
	HTMLURL   string      `json:"html_url"`
	Mergeable *bool       `json:"mergeable"`
	// Body is the PR description; the `-- hive:` attribution trailer, when
	// present, lives at its end (#7638).
	Body string `json:"body,omitempty"`
	// AuthorAssociation is GitHub's author_association; the stacked-PR
	// trust gate reads it (#22615).
	AuthorAssociation string `json:"author_association,omitempty"`
	// Head / Base carry the branch origin (#7386); nil = absent from the
	// payload, as older fixtures leave them.
	Head *wireBranch `json:"head,omitempty"`
	Base *wireBranch `json:"base,omitempty"`
}

// wireBranch mirrors the head/base object of a REST pull: ref, sha, and the
// repository the branch lives in (null when a fork was deleted).
type wireBranch struct {
	Ref  string    `json:"ref"`
	SHA  string    `json:"sha"`
	Repo *wireRepo `json:"repo"`
}

type wireRepo struct {
	FullName string `json:"full_name"`
}

type wireIssue struct {
	Number    int         `json:"number"`
	Title     string      `json:"title"`
	User      wireUser    `json:"user"`
	Labels    []wireLabel `json:"labels"`
	Assignees []wireUser  `json:"assignees"`
	CreatedAt string      `json:"created_at"`
	UpdatedAt string      `json:"updated_at,omitempty"`
	HTMLURL   string      `json:"html_url,omitempty"`
	Body      string      `json:"body,omitempty"`
	// State is GitHub's open/closed; the #9840 parent check reads it.
	State string `json:"state,omitempty"`
	// AuthorAssociation is GitHub's author_association (OWNER, MEMBER, ...);
	// the #9665 reporter-trust gate reads it.
	AuthorAssociation string `json:"author_association,omitempty"`
	// Setting PullRequest makes IsPullRequest() return true.
	PullRequest *struct{} `json:"pull_request,omitempty"`
	// IssueDependenciesSummary is GitHub's "blocked by" count block (#9839).
	IssueDependenciesSummary *wireDepsSummary `json:"issue_dependencies_summary,omitempty"`
	// SubIssuesSummary is GitHub's sub-issue progress block (#12857).
	SubIssuesSummary *IssueChildren `json:"sub_issues_summary,omitempty"`
}

type wireDepsSummary struct {
	BlockedBy      int `json:"blocked_by"`
	TotalBlockedBy int `json:"total_blocked_by"`
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}

const rfc3339Ago = "2006-01-02T15:04:05Z"

func hoursAgo(h float64) string {
	return time.Now().UTC().Add(-time.Duration(float64(time.Hour) * h)).Format(time.RFC3339)
}

// --------------------------------------------------------------------------
// TestNewClient
// --------------------------------------------------------------------------

func TestNewClient(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	c := NewClient("tok", "myorg", []string{"repo1", "repo2"}, logger, "")
	if c == nil {
		t.Fatal("NewClient returned nil")
	}
	if c.org != "myorg" {
		t.Errorf("org = %q, want %q", c.org, "myorg")
	}
	if len(c.repos) != 2 {
		t.Errorf("repos len = %d, want 2", len(c.repos))
	}
	if c.client == nil {
		t.Error("internal gh.Client is nil")
	}
	if c.logger == nil {
		t.Error("logger is nil")
	}
}

// --------------------------------------------------------------------------
// TestEnumerateActionable – main integration path
// --------------------------------------------------------------------------

// buildMux creates a ServeMux that answers issues + PRs for the given org/repo
// with the provided wire payloads.
func buildMux(t *testing.T, org, repo string, issues []wireIssue, prs []wirePR) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc(fmt.Sprintf("/repos/%s/%s/issues", org, repo), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(mustMarshal(t, issues))
	})
	for _, issue := range issues {
		number := issue.Number
		mux.HandleFunc(fmt.Sprintf("/repos/%s/%s/issues/%d/comments", org, repo, number), func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.Method {
			case http.MethodGet:
				w.Write([]byte(`[]`))
			case http.MethodPost:
				w.WriteHeader(http.StatusCreated)
				w.Write([]byte(`{"html_url":"https://example.test/comment"}`))
			default:
				http.NotFound(w, r)
			}
		})
		mux.HandleFunc(fmt.Sprintf("/repos/%s/%s/issues/%d/labels", org, repo, number), func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`[]`))
		})
		mux.HandleFunc(fmt.Sprintf("/repos/%s/%s/issues/%d/labels/", org, repo, number), func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodDelete {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{}`))
		})
	}
	mux.HandleFunc(fmt.Sprintf("/repos/%s/%s/labels", org, repo), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"name":"created"}`))
	})
	mux.HandleFunc(fmt.Sprintf("/repos/%s/%s/labels/", org, repo), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"message":"not found"}`))
	})
	mux.HandleFunc(fmt.Sprintf("/repos/%s/%s/pulls", org, repo), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(mustMarshal(t, prs))
	})
	return mux
}

func TestEnumerateActionable_BasicCounts(t *testing.T) {
	org, repo := "testorg", "testrepo"
	issues := []wireIssue{
		{Number: 1, Title: "bug one", User: wireUser{"alice"}, Labels: []wireLabel{{Name: "bug"}}, CreatedAt: hoursAgo(2)},
		{Number: 2, Title: "bug two", User: wireUser{"bob"}, Labels: []wireLabel{{Name: "enhancement"}}, CreatedAt: hoursAgo(1)},
		{Number: 3, Title: "held issue", User: wireUser{"carol"}, Labels: []wireLabel{{Name: "hold"}}, CreatedAt: hoursAgo(1)},
		{Number: 4, Title: "exempt issue", User: wireUser{"dave"}, Labels: []wireLabel{{Name: "LFX mentorship"}}, CreatedAt: hoursAgo(1)},
		{Number: 6, Title: "needs human issue", User: wireUser{"fran"}, Labels: []wireLabel{{Name: issueNeedsHumanLabel}}, CreatedAt: hoursAgo(1)},
		// This entry has pull_request set so it should be skipped by fetchIssues.
		// Must have a valid CreatedAt or go-github fails to parse the whole response.
		{Number: 5, Title: "a PR returned in issues", User: wireUser{"eve"}, CreatedAt: hoursAgo(1), PullRequest: &struct{}{}},
	}
	prs := []wirePR{
		{Number: 10, Title: "open pr", User: wireUser{"alice"}, CreatedAt: hoursAgo(3), Draft: false},
		{Number: 11, Title: "draft pr", User: wireUser{"bob"}, CreatedAt: hoursAgo(1), Draft: true},
		{Number: 12, Title: "held pr", User: wireUser{"carol"}, Labels: []wireLabel{{Name: "hold"}}, CreatedAt: hoursAgo(1)},
	}

	mux := buildMux(t, org, repo, issues, prs)
	server := httptest.NewServer(mux)
	defer server.Close()

	c := newTestClient(t, server, org, []string{repo})
	c.SetExemptLabels([]string{"LFX"})
	result, err := c.EnumerateActionable(context.Background())
	if err != nil {
		t.Fatalf("EnumerateActionable: %v", err)
	}

	// 2 actionable issues (1 held, 1 exempt, 1 needs-human, 1 PR-in-issues skipped)
	if result.Issues.Count != 2 {
		t.Errorf("Issues.Count = %d, want 2", result.Issues.Count)
	}
	// 1 actionable PR (draft and held filtered)
	if result.PRs.Count != 1 {
		t.Errorf("PRs.Count = %d, want 1", result.PRs.Count)
	}
	// 1 held issue + 1 held PR = 2 total hold items
	if result.Hold.Total != 2 {
		t.Errorf("Hold.Total = %d, want 2", result.Hold.Total)
	}
	if result.Hold.Issues != 1 {
		t.Errorf("Hold.Issues = %d, want 1", result.Hold.Issues)
	}
	if result.Hold.PRs != 1 {
		t.Errorf("Hold.PRs = %d, want 1", result.Hold.PRs)
	}
}

func TestEnumerateActionable_HiveProvenanceIsNotHold(t *testing.T) {
	org, repo := "testorg", "testrepo"
	issues := []wireIssue{
		{Number: 1, Title: "agent filed issue", User: wireUser{"hivecommons-hive[bot]"}, Labels: []wireLabel{{Name: "agent/scanner"}, {Name: "hive/h1"}}, CreatedAt: hoursAgo(1)},
		{Number: 2, Title: "dashboard held issue", User: wireUser{"alice"}, Labels: []wireLabel{{Name: "hive-pause/h1"}}, CreatedAt: hoursAgo(1)},
	}

	server := httptest.NewServer(buildMux(t, org, repo, issues, nil))
	defer server.Close()

	c := newTestClient(t, server, org, []string{repo})
	c.SetHoldLabels([]string{CanonicalHiveHoldLabel("h1")})
	result, err := c.EnumerateActionable(context.Background())
	if err != nil {
		t.Fatalf("EnumerateActionable: %v", err)
	}
	if result.Issues.Count != 1 || result.Issues.Items[0].Number != 1 {
		t.Fatalf("actionable issues = %+v, want only provenance issue #1", result.Issues.Items)
	}
	if result.Hold.Issues != 1 || result.Hold.Items[0].Number != 2 {
		t.Fatalf("held issues = %+v, want only hive-pause issue #2", result.Hold.Items)
	}
}

func TestEnumerateActionable_SortedOldestFirst(t *testing.T) {
	org, repo := "testorg", "testrepo"
	issues := []wireIssue{
		{Number: 1, Title: "young", User: wireUser{"a"}, CreatedAt: hoursAgo(1)},
		{Number: 2, Title: "old", User: wireUser{"b"}, CreatedAt: hoursAgo(10)},
		{Number: 3, Title: "middle", User: wireUser{"c"}, CreatedAt: hoursAgo(5)},
	}

	mux := buildMux(t, org, repo, issues, nil)
	server := httptest.NewServer(mux)
	defer server.Close()

	c := newTestClient(t, server, org, []string{repo})
	result, err := c.EnumerateActionable(context.Background())
	if err != nil {
		t.Fatalf("EnumerateActionable: %v", err)
	}
	if len(result.Issues.Items) != 3 {
		t.Fatalf("expected 3 issues, got %d", len(result.Issues.Items))
	}
	// oldest first = descending AgeMinutes
	for i := 1; i < len(result.Issues.Items); i++ {
		if result.Issues.Items[i].AgeMinutes > result.Issues.Items[i-1].AgeMinutes {
			t.Errorf("issues not sorted oldest-first at index %d: age[%d]=%d > age[%d]=%d",
				i, i, result.Issues.Items[i].AgeMinutes, i-1, result.Issues.Items[i-1].AgeMinutes)
		}
	}
}

func TestEnumerateActionable_RanksHumanIssuesAheadOfHiveFiledBacklog(t *testing.T) {
	org, repo := "testorg", "testrepo"
	const botIssueCount = 150
	issues := make([]wireIssue, 0, botIssueCount+1)
	for i := 0; i < botIssueCount; i++ {
		issues = append(issues, wireIssue{
			Number:    i + 1,
			Title:     "older hive-filed issue",
			User:      wireUser{"kubestellar-hive[bot]"},
			CreatedAt: hoursAgo(float64(200 - i)),
		})
	}
	issues = append(issues, wireIssue{
		Number:    999,
		Title:     "newer human issue",
		User:      wireUser{"alice"},
		Labels:    []wireLabel{{Name: "triage/accepted"}},
		CreatedAt: hoursAgo(1),
	})

	mux := buildMux(t, org, repo, issues, nil)
	server := httptest.NewServer(mux)
	defer server.Close()

	c := newTestClient(t, server, org, []string{repo})
	result, err := c.EnumerateActionable(context.Background())
	if err != nil {
		t.Fatalf("EnumerateActionable: %v", err)
	}
	if result.Issues.Count != botIssueCount+1 {
		t.Fatalf("Issues.Count = %d, want %d", result.Issues.Count, botIssueCount+1)
	}
	if got := result.Issues.Items[0]; got.Number != 999 || !got.AuthorIsHuman {
		t.Fatalf("first issue = %#v, want human issue #999", got)
	}
	if got := result.Issues.Items[1]; got.Number != 1 {
		t.Fatalf("oldest bot issue should follow the human tier, got #%d", got.Number)
	}
}

func TestRankActionableIssues_PriorityAndTierOrder(t *testing.T) {
	issues := []Issue{
		{Repo: "repo", Number: 1, Author: "alice", AuthorIsHuman: true, AgeMinutes: 60},
		{Repo: "repo", Number: 2, Author: "bob", AuthorIsHuman: true, Labels: []string{"triage/accepted"}, AgeMinutes: 10},
		{Repo: "repo", Number: 3, Author: "carol", AuthorIsHuman: true, AgeMinutes: 30},
		{Repo: "repo", Number: 4, Author: "kubestellar-hive[bot]", Labels: []string{HumanAckLabel}, AgeMinutes: 500},
		{Repo: "repo", Number: 5, Author: "kubestellar-hive[bot]", AgeMinutes: 1000},
		{Repo: "repo", Number: 6, Author: "dave", AuthorIsHuman: true, Labels: []string{"bug"}, AgeMinutes: 20},
	}

	RankActionableIssues(issues)

	got := make([]int, len(issues))
	for i, issue := range issues {
		got[i] = issue.Number
	}
	want := []int{6, 2, 1, 3, 4, 5}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ranked issue numbers = %v, want %v", got, want)
		}
	}
}

func TestRankActionableIssues_EnvPriorityLabels(t *testing.T) {
	t.Setenv(actionablePriorityLabelsEnv, "customer/escalated")
	issues := []Issue{
		{Repo: "repo", Number: 1, Author: "alice", AuthorIsHuman: true, Labels: []string{"bug"}, AgeMinutes: 60},
		{Repo: "repo", Number: 2, Author: "bob", AuthorIsHuman: true, Labels: []string{"customer/escalated"}, AgeMinutes: 10},
	}

	RankActionableIssues(issues)

	if got := issues[0].Number; got != 2 {
		t.Fatalf("custom priority label issue ranked first = #%d, want #2", got)
	}
}

// Inside tier 0 the priority_order labels rank first, highest first, before
// falling back to age (hivecommons/hive#21461). Tiers below 0 keep age order.
func TestRankActionableIssues_PriorityOrderInsideTierZero(t *testing.T) {
	SetActionablePriorityOrder(nil)
	t.Cleanup(func() { SetActionablePriorityOrder(nil) })
	issues := []Issue{
		{Repo: "repo", Number: 1, Author: "alice", AuthorIsHuman: true, Labels: []string{"bug"}, AgeMinutes: 900},
		{Repo: "repo", Number: 2, Author: "bob", AuthorIsHuman: true, Labels: []string{"bug", "priority/important-soon"}, AgeMinutes: 50},
		{Repo: "repo", Number: 3, Author: "carol", AuthorIsHuman: true, Labels: []string{"Priority/Critical-Urgent"}, AgeMinutes: 5},
		{Repo: "repo", Number: 4, Author: "dave", AuthorIsHuman: true, Labels: []string{"good first issue"}, AgeMinutes: 1000},
		{Repo: "repo", Number: 5, Author: "erin", AuthorIsHuman: true, Labels: []string{"priority/important-soon"}, AgeMinutes: 60},
		{Repo: "repo", Number: 6, Author: "kubestellar-hive[bot]", Labels: []string{"priority/critical-urgent"}, AgeMinutes: 2000},
	}

	RankActionableIssues(issues)

	got := make([]int, len(issues))
	for i, issue := range issues {
		got[i] = issue.Number
	}
	want := []int{3, 5, 2, 4, 1, 6}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ranked issue numbers = %v, want %v", got, want)
		}
	}
	if label := ActionableIssuePriorityLabel(issues[0]); label != "priority/critical-urgent" {
		t.Fatalf("ActionableIssuePriorityLabel(#3) = %q, want priority/critical-urgent", label)
	}
	if label := ActionableIssuePriorityLabel(issues[3]); label != "" {
		t.Fatalf("ActionableIssuePriorityLabel(#4) = %q, want empty", label)
	}
	if label := ActionableIssuePriorityLabel(issues[5]); label != "" {
		t.Fatalf("hive-filed issue is not tier 0, ActionableIssuePriorityLabel(#6) = %q, want empty", label)
	}
}

// A configured priority_order replaces the default; an explicit empty list
// restores plain oldest-first order inside tier 0.
func TestRankActionableIssues_ConfiguredPriorityOrder(t *testing.T) {
	t.Cleanup(func() { SetActionablePriorityOrder(nil) })
	newIssues := func() []Issue {
		return []Issue{
			{Repo: "repo", Number: 1, Author: "alice", AuthorIsHuman: true, Labels: []string{"priority/critical-urgent"}, AgeMinutes: 100},
			{Repo: "repo", Number: 2, Author: "bob", AuthorIsHuman: true, Labels: []string{"bug", "p0"}, AgeMinutes: 10},
			{Repo: "repo", Number: 3, Author: "carol", AuthorIsHuman: true, Labels: []string{"bug"}, AgeMinutes: 500},
		}
	}
	numbers := func(issues []Issue) []int {
		out := make([]int, len(issues))
		for i, issue := range issues {
			out[i] = issue.Number
		}
		return out
	}

	SetActionablePriorityOrder([]string{" p0 ", "", "priority/critical-urgent"})
	if got := ActionablePriorityOrder(); len(got) != 2 || got[0] != "p0" {
		t.Fatalf("ActionablePriorityOrder() = %v, want [p0 priority/critical-urgent]", got)
	}
	issues := newIssues()
	RankActionableIssues(issues)
	if got, want := numbers(issues), []int{2, 1, 3}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("configured order ranked %v, want %v", got, want)
	}

	SetActionablePriorityOrder([]string{})
	issues = newIssues()
	RankActionableIssues(issues)
	if got, want := numbers(issues), []int{3, 1, 2}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("empty order ranked %v, want oldest first %v", got, want)
	}
}

func TestEnumerateActionable_SLAViolations(t *testing.T) {
	org, repo := "testorg", "testrepo"
	issues := []wireIssue{
		// 2 hours old — well past 30-min SLA
		{Number: 1, Title: "old", User: wireUser{"a"}, CreatedAt: hoursAgo(2)},
		// 10 minutes old — within SLA
		{Number: 2, Title: "new", User: wireUser{"b"}, CreatedAt: time.Now().UTC().Add(-10 * time.Minute).Format(time.RFC3339)},
	}

	mux := buildMux(t, org, repo, issues, nil)
	server := httptest.NewServer(mux)
	defer server.Close()

	c := newTestClient(t, server, org, []string{repo})
	result, err := c.EnumerateActionable(context.Background())
	if err != nil {
		t.Fatalf("EnumerateActionable: %v", err)
	}
	if result.Issues.SLAViolations != 1 {
		t.Errorf("SLAViolations = %d, want 1", result.Issues.SLAViolations)
	}
}

func TestEnumerateActionable_EmptyRepos(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()

	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	c := NewClient("tok", "org", []string{}, logger, "")
	base, _ := url.Parse(server.URL + "/")
	c.client.BaseURL = base

	result, err := c.EnumerateActionable(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Issues.Count != 0 || result.PRs.Count != 0 {
		t.Errorf("expected empty result, got issues=%d prs=%d", result.Issues.Count, result.PRs.Count)
	}
}

func TestEnumerateActionable_APIError(t *testing.T) {
	org, repo := "testorg", "failrepo"
	mux := http.NewServeMux()
	mux.HandleFunc(fmt.Sprintf("/repos/%s/%s/issues", org, repo), func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "internal server error", http.StatusInternalServerError)
	})
	mux.HandleFunc(fmt.Sprintf("/repos/%s/%s/pulls", org, repo), func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "internal server error", http.StatusInternalServerError)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	c := newTestClient(t, server, org, []string{repo})
	// When EVERY repo fails to enumerate, EnumerateActionable returns an
	// error so the governor keeps prior state instead of reading an API
	// outage as an empty queue.
	result, err := c.EnumerateActionable(context.Background())
	if err == nil {
		t.Fatal("expected error when all repos fail to enumerate")
	}
	if result != nil {
		t.Errorf("expected nil result on total failure, got %+v", result)
	}
}

func TestEnumerateActionable_MultipleRepos(t *testing.T) {
	org := "testorg"
	repos := []string{"repo1", "repo2"}

	mux := http.NewServeMux()
	for i, repo := range repos {
		r := repo
		num := i + 1
		mux.HandleFunc(fmt.Sprintf("/repos/%s/%s/issues", org, r), func(w http.ResponseWriter, _ *http.Request) {
			issues := []wireIssue{
				{Number: num, Title: fmt.Sprintf("issue in %s", r), User: wireUser{"user"}, CreatedAt: hoursAgo(1)},
			}
			b, _ := json.Marshal(issues)
			w.Header().Set("Content-Type", "application/json")
			w.Write(b)
		})
		mux.HandleFunc(fmt.Sprintf("/repos/%s/%s/pulls", org, r), func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte("[]"))
		})
	}
	server := httptest.NewServer(mux)
	defer server.Close()

	c := newTestClient(t, server, org, repos)
	result, err := c.EnumerateActionable(context.Background())
	if err != nil {
		t.Fatalf("EnumerateActionable: %v", err)
	}
	if result.Issues.Count != 2 {
		t.Errorf("Issues.Count = %d, want 2 (one per repo)", result.Issues.Count)
	}
}

func TestEnumerateActionable_GeneratedAtSet(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("[]"))
	}))
	defer server.Close()

	c := newTestClient(t, server, "org", []string{"repo"})
	before := time.Now()
	result, err := c.EnumerateActionable(context.Background())
	after := time.Now()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.GeneratedAt.Before(before) || result.GeneratedAt.After(after) {
		t.Errorf("GeneratedAt %v not between %v and %v", result.GeneratedAt, before, after)
	}
}

// --------------------------------------------------------------------------
// TestFetchIssues — detailed issue-level assertions
// --------------------------------------------------------------------------

func TestFetchIssues_AssigneesAndLabels(t *testing.T) {
	org, repo := "org", "repo"
	issues := []wireIssue{
		{
			Number:    7,
			Title:     "labelled issue",
			User:      wireUser{"testuser"},
			Labels:    []wireLabel{{Name: "bug"}, {Name: "help wanted"}},
			Assignees: []wireUser{{Login: "alice"}, {Login: "bob"}},
			CreatedAt: hoursAgo(1),
		},
	}
	mux := buildMux(t, org, repo, issues, nil)
	server := httptest.NewServer(mux)
	defer server.Close()

	c := newTestClient(t, server, org, []string{repo})
	result, err := c.EnumerateActionable(context.Background())
	if err != nil {
		t.Fatalf("EnumerateActionable: %v", err)
	}
	if result.Issues.Count != 1 {
		t.Fatalf("expected 1 issue, got %d", result.Issues.Count)
	}
	iss := result.Issues.Items[0]
	if iss.Author != "testuser" {
		t.Errorf("Author = %q, want %q", iss.Author, "testuser")
	}
	if len(iss.Labels) != 2 {
		t.Errorf("Labels len = %d, want 2", len(iss.Labels))
	}
	if len(iss.Assignees) != 2 {
		t.Errorf("Assignees len = %d, want 2", len(iss.Assignees))
	}
	if iss.Repo != repo {
		t.Errorf("Repo = %q, want %q", iss.Repo, repo)
	}
	if iss.Number != 7 {
		t.Errorf("Number = %d, want 7", iss.Number)
	}
}

func TestFetchIssues_TrackerByTitle(t *testing.T) {
	org, repo := "org", "repo"
	issues := []wireIssue{
		{Number: 1, Title: "[Tracker] big epic", User: wireUser{"u"}, CreatedAt: hoursAgo(1)},
		{Number: 2, Title: "regular issue", User: wireUser{"u"}, Labels: []wireLabel{{Name: "meta-tracker"}}, CreatedAt: hoursAgo(1)},
		{Number: 3, Title: "plain issue", User: wireUser{"u"}, CreatedAt: hoursAgo(1)},
	}
	mux := buildMux(t, org, repo, issues, nil)
	server := httptest.NewServer(mux)
	defer server.Close()

	c := newTestClient(t, server, org, []string{repo})
	result, err := c.EnumerateActionable(context.Background())
	if err != nil {
		t.Fatalf("EnumerateActionable: %v", err)
	}
	byNum := map[int]Issue{}
	for _, iss := range result.Issues.Items {
		byNum[iss.Number] = iss
	}
	if !byNum[1].IsTracker {
		t.Error("issue 1 ([Tracker] prefix) should be IsTracker=true")
	}
	if !byNum[2].IsTracker {
		t.Error("issue 2 (meta-tracker label) should be IsTracker=true")
	}
	if byNum[3].IsTracker {
		t.Error("issue 3 (plain) should be IsTracker=false")
	}
}

// --------------------------------------------------------------------------
// TestFetchPRs — PR-specific paths
// --------------------------------------------------------------------------

func TestFetchPRs_DraftFiltered(t *testing.T) {
	org, repo := "org", "repo"
	prs := []wirePR{
		{Number: 1, Title: "real pr", User: wireUser{"u"}, Draft: false, CreatedAt: hoursAgo(1)},
		{Number: 2, Title: "draft pr", User: wireUser{"u"}, Draft: true, CreatedAt: hoursAgo(1)},
	}
	mux := buildMux(t, org, repo, nil, prs)
	server := httptest.NewServer(mux)
	defer server.Close()

	c := newTestClient(t, server, org, []string{repo})
	result, err := c.EnumerateActionable(context.Background())
	if err != nil {
		t.Fatalf("EnumerateActionable: %v", err)
	}
	if result.PRs.Count != 1 {
		t.Errorf("PRs.Count = %d, want 1 (draft filtered)", result.PRs.Count)
	}
	if result.PRs.Items[0].Number != 1 {
		t.Errorf("expected PR #1, got #%d", result.PRs.Items[0].Number)
	}
}

func TestFetchPRs_HoldBeforeDraftCheck(t *testing.T) {
	// A held+draft PR should count as held, not just silently dropped.
	org, repo := "org", "repo"
	prs := []wirePR{
		{Number: 1, Title: "held draft", User: wireUser{"u"}, Draft: true,
			Labels: []wireLabel{{Name: "hold"}}, CreatedAt: hoursAgo(1)},
	}
	mux := buildMux(t, org, repo, nil, prs)
	server := httptest.NewServer(mux)
	defer server.Close()

	c := newTestClient(t, server, org, []string{repo})
	result, err := c.EnumerateActionable(context.Background())
	if err != nil {
		t.Fatalf("EnumerateActionable: %v", err)
	}
	if result.Hold.PRs != 1 {
		t.Errorf("Hold.PRs = %d, want 1 (held draft should be in hold list)", result.Hold.PRs)
	}
	if result.PRs.Count != 0 {
		t.Errorf("PRs.Count = %d, want 0", result.PRs.Count)
	}
}

func TestFetchPRs_PRFields(t *testing.T) {
	org, repo := "org", "repo"
	mergeable := true
	prs := []wirePR{
		{
			Number:    42,
			Title:     "my pr",
			User:      wireUser{"prauthor"},
			Labels:    []wireLabel{{Name: "ready"}},
			Draft:     false,
			CreatedAt: hoursAgo(2),
			HTMLURL:   "https://github.com/org/repo/pull/42",
			Mergeable: &mergeable,
		},
	}
	mux := buildMux(t, org, repo, nil, prs)
	server := httptest.NewServer(mux)
	defer server.Close()

	c := newTestClient(t, server, org, []string{repo})
	result, err := c.EnumerateActionable(context.Background())
	if err != nil {
		t.Fatalf("EnumerateActionable: %v", err)
	}
	if result.PRs.Count != 1 {
		t.Fatalf("expected 1 PR, got %d", result.PRs.Count)
	}
	pr := result.PRs.Items[0]
	if pr.Number != 42 {
		t.Errorf("PR Number = %d, want 42", pr.Number)
	}
	if pr.Author != "prauthor" {
		t.Errorf("PR Author = %q, want %q", pr.Author, "prauthor")
	}
	if pr.URL != "https://github.com/org/repo/pull/42" {
		t.Errorf("PR URL = %q", pr.URL)
	}
	if pr.Repo != repo {
		t.Errorf("PR Repo = %q, want %q", pr.Repo, repo)
	}
	// Mergeability is NOT read from the list endpoint: GitHub never populates
	// "mergeable" there. It stays MergeableUnknown until EnrichCIStatus fills
	// it in from a per-PR GET. (This assertion previously expected true, which
	// only held because the fixture supplied a field the real API omits.)
	if pr.Mergeable != MergeableUnknown {
		t.Errorf("PR Mergeable = %q, want MergeableUnknown from a list response", pr.Mergeable)
	}
}

// --------------------------------------------------------------------------
// Helper function unit tests
// --------------------------------------------------------------------------

func TestIsHeld(t *testing.T) {
	tests := []struct {
		labels []string
		want   bool
	}{
		{[]string{"hold"}, true},
		{[]string{"on-hold"}, true},
		{[]string{"hold/review"}, true},
		{[]string{"HOLD"}, true},        // case-insensitive
		{[]string{"bug", "hold"}, true}, // mixed labels
		{[]string{"bug", "enhancement"}, false},
		{[]string{}, false},
		{nil, false},
		{[]string{"holdover"}, true}, // "hold" is a substring of "holdover"
	}
	for _, tt := range tests {
		got := isHeld(tt.labels)
		if got != tt.want {
			t.Errorf("isHeld(%v) = %v, want %v", tt.labels, got, tt.want)
		}
	}
}

func TestHasHoldLabelWithExactCanonicalHivePause(t *testing.T) {
	canonical := CanonicalHiveHoldLabel("h1")
	if canonical != "hive-pause/h1" {
		t.Fatalf("canonical hive hold = %q, want hive-pause/h1", canonical)
	}
	if HasHoldLabelWith([]string{HiveProvenanceLabel("h1")}, []string{canonical}) {
		t.Fatal("hive/<id> provenance label must not match canonical hive hold")
	}
	if !HasHoldLabelWith([]string{"hive-pause/h1"}, []string{canonical}) {
		t.Fatal("exact canonical hive hold label did not hold item")
	}
	if HasHoldLabelWith([]string{"hive-pause/h1-extra"}, []string{canonical}) {
		t.Fatal("canonical hive hold must be exact, not substring")
	}
}

// TestCanonicalHiveHoldLabelFitsGitHubCap: GitHub refuses a label name over
// 50 characters with 422, so a hosted hive id (40 chars) made the plain
// hive-pause/<id> spelling impossible to create and Hold failed on every
// item of that hive (hivecommons/hive#17037). The label stays exact,
// unique per id and stable across calls.
func TestCanonicalHiveHoldLabelFitsGitHubCap(t *testing.T) {
	long := "hosted-available-oke-11-placeholder-r05x"
	if len(HiveHoldLabelPrefix+long) <= githubLabelNameMaxLen {
		t.Fatalf("fixture must exceed the cap: %d", len(HiveHoldLabelPrefix+long))
	}
	got := CanonicalHiveHoldLabel(long)
	if len(got) > githubLabelNameMaxLen {
		t.Fatalf("CanonicalHiveHoldLabel(%q) = %q (%d chars), exceeds GitHub's %d", long, got, len(got), githubLabelNameMaxLen)
	}
	if !strings.HasPrefix(got, HiveHoldLabelPrefix+"hosted-available-oke-11-") {
		t.Fatalf("truncated label %q should keep the readable id prefix", got)
	}
	if got != CanonicalHiveHoldLabel(" "+long+" ") {
		t.Fatal("label must be stable for the same id")
	}
	if other := CanonicalHiveHoldLabel(long[:len(long)-1] + "y"); other == got {
		t.Fatalf("two ids with a shared long prefix collapsed onto %q", got)
	}
	if !HasHoldLabelWith([]string{got}, []string{got}) {
		t.Fatal("the shortened label must still read as an exact hive hold")
	}
	if short := CanonicalHiveHoldLabel("h1"); short != "hive-pause/h1" {
		t.Fatalf("a short id is unchanged: %q", short)
	}
	if hyph := CanonicalHiveHoldLabel("abcdefghij-abcdefghij-abcdefghij-xxxxxxxxxx"); strings.Contains(hyph, "--") {
		t.Fatalf("a truncation ending on '-' must not double the separator: %q", hyph)
	}
}

// TestEnsureIssueLabelReturnsNonAlreadyExists422: only GitHub's
// already_exists 422 means the label is there; a "name is too long" 422
// must come back to the caller, not be swallowed as success
// (hivecommons/hive#17037).
func TestEnsureIssueLabelReturnsNonAlreadyExists422(t *testing.T) {
	var creates int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/labels/"):
			http.NotFound(w, r)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels"):
			creates++
			var body struct{ Name string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			w.WriteHeader(http.StatusUnprocessableEntity)
			if strings.HasPrefix(body.Name, "dup") {
				_, _ = io.WriteString(w, `{"message":"Validation Failed","errors":[{"resource":"Label","code":"already_exists","field":"name"}]}`)
				return
			}
			_, _ = io.WriteString(w, `{"message":"Validation Failed","errors":[{"resource":"Label","code":"custom","field":"name","message":"name is too long (maximum is 50 characters)"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := NewClient("token", "o", []string{"r"}, slog.Default(), srv.URL)
	if err := c.EnsureIssueLabel(context.Background(), "o/r", "dup-label", "8250df", "d"); err != nil {
		t.Fatalf("already_exists must be success, got %v", err)
	}
	err := c.EnsureIssueLabel(context.Background(), "o/r", "hive-pause/hosted-available-oke-11-placeholder-r05x", "8250df", "d")
	if err == nil || !strings.Contains(err.Error(), "name is too long") {
		t.Fatalf("an over-long name must surface GitHub's reason, got %v", err)
	}
	if creates != 2 {
		t.Fatalf("creates = %d, want 2", creates)
	}
}

func TestIsExempt(t *testing.T) {
	t.Run("permanent labels always exempt", func(t *testing.T) {
		c := &Client{}
		tests := []struct {
			labels []string
			want   bool
		}{
			{[]string{"do-not-merge"}, true},
			{[]string{"do-not-merge/hold"}, true},
			{[]string{"bug", "enhancement"}, false},
			{[]string{}, false},
			{nil, false},
		}
		for _, tt := range tests {
			got := c.isExempt(tt.labels)
			if got != tt.want {
				t.Errorf("isExempt(%v) = %v, want %v", tt.labels, got, tt.want)
			}
		}
	})

	t.Run("configured exempt labels", func(t *testing.T) {
		c := &Client{}
		c.SetExemptLabels([]string{"kind/enhancement", "status/discussing"})
		tests := []struct {
			labels []string
			want   bool
		}{
			{[]string{"kind/enhancement", "area/dx"}, true},
			{[]string{"status/discussing"}, true},
			{[]string{"do-not-merge"}, true},
			{[]string{"kind/bug"}, false},
			{[]string{"status/queued"}, false},
			{[]string{}, false},
			{nil, false},
		}
		for _, tt := range tests {
			got := c.isExempt(tt.labels)
			if got != tt.want {
				t.Errorf("isExempt(%v) = %v, want %v", tt.labels, got, tt.want)
			}
		}
	})
}

func TestIssueResultFromItemsPinsGitHubSLAThreshold(t *testing.T) {
	result := IssueResultFromItems([]Issue{
		{Repo: "hivecommons/hive", Number: 1, AgeMinutes: slaThresholdMinutes},
		{Repo: "hivecommons/hive", Number: 2, AgeMinutes: slaThresholdMinutes + 1},
	})
	if result.Count != 2 || len(result.Items) != 2 {
		t.Fatalf("summary count/items = %d/%d, want 2/2", result.Count, len(result.Items))
	}
	if result.Items[0].Repo != "hivecommons/hive" || result.Items[0].Number != 1 {
		t.Fatalf("GitHub issue identity changed: %+v", result.Items[0])
	}
	if result.SLAViolations != 1 {
		t.Fatalf("SLAViolations = %d, want 1", result.SLAViolations)
	}
}

func TestFilterExemptIssuesPinsGitHubIdentityAndExemptRules(t *testing.T) {
	items := []Issue{
		{Repo: "hivecommons/hive", Number: 1, Labels: []string{"kind/bug"}},
		{Repo: "hivecommons/hive", Number: 2, Labels: []string{"LFX"}},
		{Repo: "hivecommons/hive", Number: 3, Labels: []string{"do-not-merge/hold"}},
	}
	got := FilterExemptIssues(items, []string{"LFX"})
	if len(got) != 1 {
		t.Fatalf("len = %d, want 1: %+v", len(got), got)
	}
	if got[0].Repo != "hivecommons/hive" || got[0].Number != 1 {
		t.Fatalf("GitHub issue identity changed: %+v", got[0])
	}
}

func TestIsTracker(t *testing.T) {
	tests := []struct {
		title  string
		labels []string
		body   string
		want   bool
	}{
		{"[Tracker] big epic", []string{}, "", true},
		{"[Tracker]", []string{}, "", true},
		{"regular issue", []string{"meta-tracker"}, "", true},
		{"regular issue", []string{"bug", "meta-tracker"}, "", true},
		{"regular issue", []string{"bug"}, "", false},
		{"regular issue", []string{}, "", false},
		{"", []string{}, "", false},
		// #7995 widened the markers to the ones the rest of this package
		// already honoured (incompleteIssueReason) and this function did not.
		// A `tracker` label previously read as "not a tracker" HERE, which is
		// where Issue.IsTracker — the flag the contribute queue gates on — is
		// computed, so a tracking issue was offered as one task and re-offered
		// after each child merged.
		{"Not a tracker", []string{"tracker"}, "", true},
		{"regular issue", []string{"tracking"}, "", true},
		{"regular issue", []string{"kind/epic"}, "", true},
		{"regular issue", []string{"Type: Tracking"}, "", true},
		{"[epic] lower case marker", []string{}, "", true},
		{"🌱 [Epic] emoji-prefixed marker", []string{}, "", true},
		// Still narrow: a label that merely CONTAINS a marker word is not one,
		// and a marker that is not a prefix does not make a title a tracker.
		{"regular issue", []string{"epic-failure"}, "", false},
		{"a fix for the [epic] rollout", []string{}, "", false},
		{"regular issue", []string{"tracked-by-someone"}, "", false},
	}
	for _, tt := range tests {
		got := isTracker(tt.title, tt.labels, tt.body)
		if got != tt.want {
			t.Errorf("isTracker(%q, %v, body=%d bytes) = %v, want %v", tt.title, tt.labels, len(tt.body), got, tt.want)
		}
	}
}

// A coordination-only umbrella carries its children as a Markdown task list of
// issue references. kubestellar/hive#4188 is the live case: no labels, an
// ordinary "feature:" title, and a 13-item child list — offered to a
// contributor, which burned the whole 30-minute budget on work no single agent
// can complete.
//
// The threshold matters in both directions, so both are pinned here: three or
// more refs is a tracking list by construction, while one or two are ordinary
// on real work (a blocked-on note, an acceptance criterion) and must stay
// claimable.
func TestIsTrackerFromBodyTaskList(t *testing.T) {
	umbrella := `## Linked 30-minute work items

- [ ] #4199 — Capture rootless startup and exit-77 behavior.
- [ ] #4200 — Verify the rootful egress-gate baseline.
- [ ] #4205 — Add explicit runtime selection with Docker as the default.
`
	twoRefs := "Blocked until these land:\n\n- [ ] #101\n- [x] #102\n"
	oneRef := "Acceptance:\n\n- [ ] #101 must merge first\n"
	prose := "We should track #101, #102, #103 and #104 before shipping.\n"
	checklistNoRefs := "- [ ] write the tests\n- [ ] update docs\n- [x] file the issue\n"

	tests := []struct {
		name string
		body string
		want bool
	}{
		{"umbrella with a child task list", umbrella, true},
		{"cross-repo refs count too", "- [ ] owner/repo#1\n- [x] owner/repo#2\n* [ ] other/repo#3\n", true},
		{"two refs stay claimable", twoRefs, false},
		{"one ref stays claimable", oneRef, false},
		{"bare prose mentions are not a task list", prose, false},
		{"a checklist without issue refs is not a tracker", checklistNoRefs, false},
		{"empty body", "", false},
		// spektacular#114: the Spek-published RFC carries the publish marker
		// with no task=; its children carry task= and stay claimable.
		{"spek-published RFC is the umbrella", "RFC body\n<!-- spek:publish name=n artifact_id=a target=github -->", true},
		{"spek-published child is work", "child body\n<!-- spek:publish name=n artifact_id=a target=github task=t1 -->", false},
	}
	for _, tt := range tests {
		if got := isTracker("feature: something", nil, tt.body); got != tt.want {
			t.Errorf("%s: isTracker(body) = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestExtractLabels(t *testing.T) {
	name1 := "bug"
	name2 := "enhancement"
	labels := []*gh.Label{
		{Name: &name1},
		{Name: &name2},
	}
	got := extractLabels(labels)
	if len(got) != 2 || got[0] != "bug" || got[1] != "enhancement" {
		t.Errorf("extractLabels = %v, want [bug enhancement]", got)
	}
}

func TestExtractLabels_Nil(t *testing.T) {
	got := extractLabels(nil)
	if len(got) != 0 {
		t.Errorf("extractLabels(nil) = %v, want nil/empty", got)
	}
}

func TestExtractPRLabels(t *testing.T) {
	name := "wip"
	labels := []*gh.Label{{Name: &name}}
	got := extractPRLabels(labels)
	if len(got) != 1 || got[0] != "wip" {
		t.Errorf("extractPRLabels = %v, want [wip]", got)
	}
}

func TestExtractAssignees(t *testing.T) {
	login1, login2 := "alice", "bob"
	users := []*gh.User{
		{Login: &login1},
		{Login: &login2},
	}
	got := extractAssignees(users)
	if len(got) != 2 || got[0] != "alice" || got[1] != "bob" {
		t.Errorf("extractAssignees = %v, want [alice bob]", got)
	}
}

func TestExtractAssignees_Nil(t *testing.T) {
	got := extractAssignees(nil)
	if len(got) != 0 {
		t.Errorf("extractAssignees(nil) = %v, want nil/empty", got)
	}
}

// --------------------------------------------------------------------------
// Edge-case / corner-case tests
// --------------------------------------------------------------------------

func TestEnumerateActionable_HoldItemsHaveCorrectType(t *testing.T) {
	org, repo := "org", "repo"
	issues := []wireIssue{
		{Number: 1, Title: "held iss", User: wireUser{"u"}, Labels: []wireLabel{{Name: "on-hold"}}, CreatedAt: hoursAgo(1)},
	}
	prs := []wirePR{
		{Number: 2, Title: "held pr", User: wireUser{"u"}, Labels: []wireLabel{{Name: "hold/review"}}, CreatedAt: hoursAgo(1)},
	}
	mux := buildMux(t, org, repo, issues, prs)
	server := httptest.NewServer(mux)
	defer server.Close()

	c := newTestClient(t, server, org, []string{repo})
	result, err := c.EnumerateActionable(context.Background())
	if err != nil {
		t.Fatalf("EnumerateActionable: %v", err)
	}
	for _, h := range result.Hold.Items {
		if h.Number == 1 && h.Type != "issue" {
			t.Errorf("hold item #1 Type = %q, want issue", h.Type)
		}
		if h.Number == 2 && h.Type != "pr" {
			t.Errorf("hold item #2 Type = %q, want pr", h.Type)
		}
	}
}

func TestEnumerateActionable_IssuesErrorContinuesToPRs(t *testing.T) {
	// Issues endpoint 500s but PRs endpoint succeeds — we should still see PRs.
	org, repo := "org", "repo"
	mux := http.NewServeMux()
	mux.HandleFunc(fmt.Sprintf("/repos/%s/%s/issues", org, repo), func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	mux.HandleFunc(fmt.Sprintf("/repos/%s/%s/pulls", org, repo), func(w http.ResponseWriter, r *http.Request) {
		prs := []wirePR{{Number: 99, Title: "works", User: wireUser{"u"}, CreatedAt: hoursAgo(1)}}
		w.Header().Set("Content-Type", "application/json")
		w.Write(mustMarshal(t, prs))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	c := newTestClient(t, server, org, []string{repo})
	result, err := c.EnumerateActionable(context.Background())
	// The issues failure skips fetchPRs, so the single repo counts as fully
	// failed — and with every repo failed, an error is returned.
	if err == nil {
		t.Fatal("expected error when the only repo fails to enumerate")
	}
	if result != nil {
		t.Errorf("expected nil result on total failure, got %+v", result)
	}
}

func TestEnumerateActionable_AllExemptIssues(t *testing.T) {
	org, repo := "org", "repo"
	issues := []wireIssue{
		{Number: 1, Labels: []wireLabel{{Name: "LFX mentorship"}}, User: wireUser{"u"}, CreatedAt: hoursAgo(1)},
		{Number: 2, Labels: []wireLabel{{Name: "LFX"}}, User: wireUser{"u"}, CreatedAt: hoursAgo(2)},
	}
	mux := buildMux(t, org, repo, issues, nil)
	server := httptest.NewServer(mux)
	defer server.Close()

	c := newTestClient(t, server, org, []string{repo})
	c.SetExemptLabels([]string{"LFX"})
	result, err := c.EnumerateActionable(context.Background())
	if err != nil {
		t.Fatalf("EnumerateActionable: %v", err)
	}
	if result.Issues.Count != 0 {
		t.Errorf("Issues.Count = %d, want 0 (all exempt)", result.Issues.Count)
	}
	if result.Hold.Total != 0 {
		t.Errorf("Hold.Total = %d, want 0 (exempt != held)", result.Hold.Total)
	}
}

func TestEnumerateActionable_NoSLAViolationsWhenAllFresh(t *testing.T) {
	org, repo := "org", "repo"
	// 5 minutes old — within the 30-minute SLA threshold.
	issues := []wireIssue{
		{Number: 1, Title: "fresh", User: wireUser{"u"}, CreatedAt: time.Now().UTC().Add(-5 * time.Minute).Format(time.RFC3339)},
	}
	mux := buildMux(t, org, repo, issues, nil)
	server := httptest.NewServer(mux)
	defer server.Close()

	c := newTestClient(t, server, org, []string{repo})
	result, err := c.EnumerateActionable(context.Background())
	if err != nil {
		t.Fatalf("EnumerateActionable: %v", err)
	}
	if result.Issues.SLAViolations != 0 {
		t.Errorf("SLAViolations = %d, want 0", result.Issues.SLAViolations)
	}
}

// --------------------------------------------------------------------------
// SHA Hold Enforcement Tests
// --------------------------------------------------------------------------

type wireComment struct {
	User      wireUser `json:"user"`
	Body      string   `json:"body"`
	CreatedAt string   `json:"created_at,omitempty"`
}

func buildSHAHoldMux(t *testing.T, org, repo string, issues []wireIssue, commentsByIssue map[int][]wireComment) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()

	mux.HandleFunc(fmt.Sprintf("/repos/%s/%s/issues", org, repo), func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			w.Header().Set("Content-Type", "application/json")
			w.Write(mustMarshal(t, issues))
		}
	})

	for num, comments := range commentsByIssue {
		n := num
		c := comments
		mux.HandleFunc(fmt.Sprintf("/repos/%s/%s/issues/%d/comments", org, repo, n), func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "GET" {
				w.Header().Set("Content-Type", "application/json")
				w.Write(mustMarshal(t, c))
				return
			}
			if r.Method == "POST" {
				w.WriteHeader(http.StatusCreated)
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"id":1}`))
			}
		})
	}

	mux.HandleFunc(fmt.Sprintf("/repos/%s/%s/issues/", org, repo), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "POST" {
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"id":1}`))
			return
		}
		w.Write([]byte(`{}`))
	})

	return mux
}

// The SHA-hold sweep may only lift a `hold` it applied itself (#8927). Two
// pieces of evidence are required: the newest `hold` label event is a
// `labeled` by the App bot (as the level-hold and #5117 releases decide it),
// AND an App-authored SHA-hold notice was posted at or after that event — so
// a human's hold, a human re-hold after the App's, a hold applied by another
// Hive subsystem through the same App (no notice), or a re-hold after the
// notice all stay.
func TestEnforceSHAHold_UnholdOnlyReleasesOwnHold(t *testing.T) {
	type labelEvent struct {
		kind, actor, at string
	}
	shaComment := wireComment{User: wireUser{"external-user"}, Body: "Here is the SHA: abc1234def", CreatedAt: "2026-09-15T15:00:00Z"}
	notice := func(at string) wireComment {
		return wireComment{User: wireUser{testHiveAppBotLogin}, Body: shaHoldComment, CreatedAt: at}
	}
	legacyNotice := func(at string) wireComment {
		return wireComment{User: wireUser{testHiveAppBotLogin}, Body: "Thanks for filing this issue! " + shaHoldLegacyNoticeSentence + " Simply add a comment with the SHA._", CreatedAt: at}
	}
	cases := []struct {
		name        string
		appBotLogin string
		events      []labelEvent
		comments    []wireComment
		wantUnheld  int
		wantSkipped int
		wantRemoved bool
	}{
		{
			name:        "sweep applied the hold and posted its notice",
			appBotLogin: testHiveAppBotLogin,
			events:      []labelEvent{{"labeled", testHiveAppBotLogin, "2026-09-15T12:00:00Z"}},
			comments:    []wireComment{notice("2026-09-15T12:00:01Z"), shaComment},
			wantUnheld:  1,
			wantRemoved: true,
		},
		{
			name:        "notice posted before the marker existed still counts",
			appBotLogin: testHiveAppBotLogin,
			events:      []labelEvent{{"labeled", testHiveAppBotLogin, "2026-09-15T12:00:00Z"}},
			comments:    []wireComment{legacyNotice("2026-09-15T12:00:00Z"), shaComment},
			wantUnheld:  1,
			wantRemoved: true,
		},
		{
			name:        "human applied the hold",
			appBotLogin: testHiveAppBotLogin,
			events:      []labelEvent{{"labeled", "alice", "2026-09-15T12:00:00Z"}},
			comments:    []wireComment{shaComment},
			wantSkipped: 1,
		},
		{
			name:        "human re-held after the sweep released",
			appBotLogin: testHiveAppBotLogin,
			events: []labelEvent{
				{"labeled", testHiveAppBotLogin, "2026-09-15T12:00:00Z"},
				{"unlabeled", testHiveAppBotLogin, "2026-09-15T13:00:00Z"},
				{"labeled", "alice", "2026-09-15T14:00:00Z"},
			},
			comments:    []wireComment{notice("2026-09-15T12:00:01Z"), shaComment},
			wantSkipped: 1,
		},
		{
			name:        "another hive subsystem held through the same app without a notice",
			appBotLogin: testHiveAppBotLogin,
			events:      []labelEvent{{"labeled", testHiveAppBotLogin, "2026-09-15T12:00:00Z"}},
			comments:    []wireComment{shaComment},
			wantSkipped: 1,
		},
		{
			name:        "same app re-held after the sweep's notice",
			appBotLogin: testHiveAppBotLogin,
			events: []labelEvent{
				{"labeled", testHiveAppBotLogin, "2026-09-15T12:00:00Z"},
				{"unlabeled", "alice", "2026-09-15T13:00:00Z"},
				{"labeled", testHiveAppBotLogin, "2026-09-15T14:00:00Z"},
			},
			comments:    []wireComment{notice("2026-09-15T12:00:01Z"), shaComment},
			wantSkipped: 1,
		},
		{
			name:        "notice from a non-app author is not evidence",
			appBotLogin: testHiveAppBotLogin,
			events:      []labelEvent{{"labeled", testHiveAppBotLogin, "2026-09-15T12:00:00Z"}},
			comments:    []wireComment{{User: wireUser{"mallory"}, Body: shaHoldComment, CreatedAt: "2026-09-15T12:00:01Z"}, shaComment},
			wantSkipped: 1,
		},
		{
			name:        "no bot login fails closed",
			appBotLogin: "",
			events:      []labelEvent{{"labeled", testHiveAppBotLogin, "2026-09-15T12:00:00Z"}},
			comments:    []wireComment{notice("2026-09-15T12:00:01Z"), shaComment},
			wantSkipped: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			org, repo := "testorg", "console"
			issues := []wireIssue{{
				Number:    14391,
				Title:     "Bug: something broken",
				User:      wireUser{"external-user"},
				Labels:    []wireLabel{{Name: "kind/bug"}, {Name: "hold"}},
				CreatedAt: hoursAgo(2),
			}}
			comments := map[int][]wireComment{14391: tc.comments}

			removed := false
			mux := buildSHAHoldMux(t, org, repo, issues, comments)
			mux.HandleFunc(fmt.Sprintf("/repos/%s/%s/issues/14391/events", org, repo), func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				out := make([]map[string]any, 0, len(tc.events))
				for _, ev := range tc.events {
					out = append(out, map[string]any{
						"event":      ev.kind,
						"created_at": ev.at,
						"actor":      map[string]string{"login": ev.actor},
						"label":      map[string]string{"name": "hold"},
					})
				}
				w.Write(mustMarshal(t, out))
			})
			mux.HandleFunc(fmt.Sprintf("/repos/%s/%s/issues/14391/labels/hold", org, repo), func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "DELETE" {
					removed = true
					w.WriteHeader(http.StatusOK)
					w.Write([]byte(`[]`))
				}
			})

			server := httptest.NewServer(mux)
			defer server.Close()

			c := newTestClient(t, server, org, []string{repo})
			c.SetAppBotLogin(tc.appBotLogin)
			result, err := c.EnforceSHAHold(context.Background(), SHAHoldConfig{
				PrimaryRepo: repo,
				AIAuthor:    "hive-bot",
			})
			if err != nil {
				t.Fatalf("EnforceSHAHold: %v", err)
			}
			if result.Unheld != tc.wantUnheld || result.Skipped != tc.wantSkipped || result.Held != 0 {
				t.Errorf("result = %+v, want Unheld=%d Skipped=%d Held=0", result, tc.wantUnheld, tc.wantSkipped)
			}
			if removed != tc.wantRemoved {
				t.Errorf("hold label DELETE called = %v, want %v", removed, tc.wantRemoved)
			}
		})
	}
}

func TestEnforceSHAHold_HoldWhenNoSHA(t *testing.T) {
	org, repo := "testorg", "console"
	issues := []wireIssue{
		{
			Number:    100,
			Title:     "Bug: crash on startup",
			User:      wireUser{"external-user"},
			Labels:    []wireLabel{{Name: "kind/bug"}},
			CreatedAt: hoursAgo(1),
		},
	}

	var addedLabels []string
	var commentPosted bool
	mux := http.NewServeMux()
	mux.HandleFunc(fmt.Sprintf("/repos/%s/%s/issues", org, repo), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(mustMarshal(t, issues))
	})
	mux.HandleFunc(fmt.Sprintf("/repos/%s/%s/issues/100/labels", org, repo), func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			addedLabels = append(addedLabels, "hold")
			w.WriteHeader(http.StatusOK)
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`[{"name":"hold"}]`))
		}
	})
	mux.HandleFunc(fmt.Sprintf("/repos/%s/%s/issues/100/comments", org, repo), func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			commentPosted = true
			w.WriteHeader(http.StatusCreated)
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"id":1}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`[]`))
	})

	oldSources := HoldSourcesPath
	HoldSourcesPath = filepath.Join(t.TempDir(), HoldSourcesFile)
	t.Cleanup(func() { HoldSourcesPath = oldSources })

	server := httptest.NewServer(mux)
	defer server.Close()

	c := newTestClient(t, server, org, []string{repo})
	result, err := c.EnforceSHAHold(context.Background(), SHAHoldConfig{
		PrimaryRepo: repo,
		AIAuthor:    "hive-bot",
	})
	if err != nil {
		t.Fatalf("EnforceSHAHold: %v", err)
	}

	if result.Held != 1 {
		t.Errorf("Held = %d, want 1", result.Held)
	}
	if len(addedLabels) == 0 {
		t.Error("hold label was not added")
	}
	if !commentPosted {
		t.Error("SHA hold comment was not posted")
	}
	// The SHA sweep applies needs-sha, never `hold` (hivecommons/hive#18468),
	// so it no longer writes a #11564 hold-source record.
}

func TestEnforceSHAHold_SkipsInternalAuthors(t *testing.T) {
	org, repo := "testorg", "console"
	issues := []wireIssue{
		{
			Number:    200,
			Title:     "Bug from AI",
			User:      wireUser{"hive-bot"},
			Labels:    []wireLabel{{Name: "kind/bug"}},
			CreatedAt: hoursAgo(1),
		},
		{
			Number:    201,
			Title:     "Bug from maintainer",
			User:      wireUser{"clubanderson"},
			Labels:    []wireLabel{{Name: "kind/bug"}},
			CreatedAt: hoursAgo(1),
		},
	}

	mux := buildSHAHoldMux(t, org, repo, issues, nil)
	server := httptest.NewServer(mux)
	defer server.Close()

	c := newTestClient(t, server, org, []string{repo})
	result, err := c.EnforceSHAHold(context.Background(), SHAHoldConfig{
		PrimaryRepo:     repo,
		AIAuthor:        "hive-bot",
		InternalAuthors: []string{"clubanderson"},
	})
	if err != nil {
		t.Fatalf("EnforceSHAHold: %v", err)
	}

	if result.Skipped != 2 {
		t.Errorf("Skipped = %d, want 2 (AI + internal)", result.Skipped)
	}
	if result.Held != 0 {
		t.Errorf("Held = %d, want 0", result.Held)
	}
}

func TestEnforceSHAHold_AlreadyHeldNoSHA_Skips(t *testing.T) {
	org, repo := "testorg", "console"
	issues := []wireIssue{
		{
			Number:    300,
			Title:     "Bug already held, no SHA yet",
			User:      wireUser{"external-user"},
			Labels:    []wireLabel{{Name: "kind/bug"}, {Name: "hold"}},
			CreatedAt: hoursAgo(1),
		},
	}
	comments := map[int][]wireComment{
		300: {{User: wireUser{"external-user"}, Body: "still working on getting the SHA"}},
	}

	mux := buildSHAHoldMux(t, org, repo, issues, comments)
	server := httptest.NewServer(mux)
	defer server.Close()

	c := newTestClient(t, server, org, []string{repo})
	result, err := c.EnforceSHAHold(context.Background(), SHAHoldConfig{
		PrimaryRepo: repo,
		AIAuthor:    "hive-bot",
	})
	if err != nil {
		t.Fatalf("EnforceSHAHold: %v", err)
	}
	if result.Skipped != 1 {
		t.Errorf("Skipped = %d, want 1 (already held, no SHA → no-op)", result.Skipped)
	}
	if result.Held != 0 {
		t.Errorf("Held = %d, want 0", result.Held)
	}
	if result.Unheld != 0 {
		t.Errorf("Unheld = %d, want 0", result.Unheld)
	}
}

func TestSHAPattern(t *testing.T) {
	tests := []struct {
		input string
		want  bool
	}{
		{"abc1234", true},
		{"abc1234def5678901234567890123456789012", true},
		{"Running on commit abc1234 on main", true},
		{"SHA: deadbeef", true},
		{"no sha here", false},
		{"ABCDEF1", false},
		{"12345", false},
		{"1234567", true},
	}
	for _, tt := range tests {
		got := shaPattern.MatchString(tt.input)
		if got != tt.want {
			t.Errorf("shaPattern.MatchString(%q) = %v, want %v", tt.input, got, tt.want)
		}
	}
}

func TestIsInternalAuthor(t *testing.T) {
	internal := []string{"alice", "Bob"}
	if !isInternalAuthor("alice", internal) {
		t.Error("alice should be internal")
	}
	if !isInternalAuthor("ALICE", internal) {
		t.Error("ALICE should match alice (case-insensitive)")
	}
	if !isInternalAuthor("bob", internal) {
		t.Error("bob should match Bob")
	}
	if isInternalAuthor("charlie", internal) {
		t.Error("charlie should not be internal")
	}
	if isInternalAuthor("alice", nil) {
		t.Error("nil list should not match")
	}
}

func init() {
	_ = rfc3339Ago // suppress unused-constant warning
}
