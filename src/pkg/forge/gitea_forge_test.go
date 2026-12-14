package forge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// newTestGitea builds a giteaForge pointed at a test server. The PR review
// listing the open change-request gate reads before a merge or an approval
// label (hivecommons/hive#20067) is answered with no reviews here, so the
// fakes below need not serve it; gitea_review_gate_test.go builds its forge
// without this stub.
func newTestGitea(t *testing.T, serverURL, org string) *giteaForge {
	t.Helper()
	f, err := newGiteaForge("test-token", Options{BaseURL: serverURL, Org: org})
	if err != nil {
		t.Fatalf("newGiteaForge: %v", err)
	}
	f.http.Transport = noReviewsTransport{}
	return f
}

// noReviewsTransport answers GET .../pulls/{n}/reviews with an empty list and
// sends every other request on.
type noReviewsTransport struct{}

func (noReviewsTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/pulls/") && strings.HasSuffix(r.URL.Path, "/reviews") {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader("[]")),
			Request:    r,
		}, nil
	}
	return http.DefaultTransport.RoundTrip(r)
}

const giteaRepoJSON = `{
	"name": "hive",
	"full_name": "hivecommons/hive",
	"html_url": "https://gitea.example.com/hivecommons/hive",
	"default_branch": "main",
	"description": "Fleet automation",
	"owner": {"login": "hivecommons"}
}`

const giteaIssuesJSON = `[
	{
		"number": 7,
		"title": "Fix the widget",
		"state": "open",
		"labels": [{"name": "kind/bug"}, {"name": "priority/high"}],
		"html_url": "https://gitea.example.com/hivecommons/hive/issues/7",
		"created_at": "2026-07-01T12:00:00Z",
		"user": {"login": "alice"},
		"assignees": [{"login": "bob"}, {"login": "carol"}]
	},
	{
		"number": 8,
		"title": "Add docs",
		"state": "open",
		"labels": [],
		"html_url": "https://gitea.example.com/hivecommons/hive/issues/8",
		"created_at": "2026-07-02T09:30:00Z",
		"user": {"login": "dave"},
		"assignees": []
	},
	{
		"number": 9,
		"title": "A PR masquerading as an issue",
		"state": "open",
		"labels": [],
		"user": {"login": "erin"},
		"pull_request": {"merged": false}
	}
]`

const giteaPullsJSON = `[
	{
		"number": 101,
		"title": "Implement forge abstraction",
		"state": "open",
		"labels": [{"name": "enhancement"}],
		"html_url": "https://gitea.example.com/hivecommons/hive/pulls/101",
		"created_at": "2026-07-05T08:00:00Z",
		"draft": false,
		"user": {"login": "frank"},
		"head": {"ref": "feat-forge", "sha": "abc123def"},
		"base": {"ref": "main", "sha": "base000"}
	},
	{
		"number": 102,
		"title": "WIP refactor",
		"state": "open",
		"labels": [],
		"html_url": "https://gitea.example.com/hivecommons/hive/pulls/102",
		"created_at": "2026-07-06T10:15:00Z",
		"draft": true,
		"user": {"login": "grace"},
		"head": {"ref": "refactor", "sha": "def456"},
		"base": {"ref": "main", "sha": "base111"}
	}
]`

// --- Factory ---

func TestNewForgeGitea(t *testing.T) {
	f, err := NewForge(KindGitea, "token", Options{BaseURL: "https://gitea.example.com", Org: "acme"})
	if err != nil {
		t.Fatalf("NewForge(gitea): %v", err)
	}
	if f.Kind() != KindGitea {
		t.Errorf("Kind() = %q, want %q", f.Kind(), KindGitea)
	}
}

func TestNewForgeGiteaMissingBaseURL(t *testing.T) {
	_, err := NewForge(KindGitea, "token", Options{Org: "acme"})
	if err == nil {
		t.Fatal("expected error for missing Gitea base URL, got nil")
	}
}

// TestNewGiteaForgeBaseURL exercises base-URL handling: required, trailing-slash
// trimming, and invalid/relative URLs.
func TestNewGiteaForgeBaseURL(t *testing.T) {
	tests := []struct {
		name    string
		baseURL string
		want    string
		wantErr bool
	}{
		{"empty errors", "", "", true},
		{"absolute ok", "https://gitea.example.com", "https://gitea.example.com", false},
		{"trailing slash trimmed", "https://gitea.example.com/", "https://gitea.example.com", false},
		{"multiple trailing slashes trimmed", "https://gitea.example.com///", "https://gitea.example.com", false},
		{"relative errors (no host)", "gitea.example.com", "", true},
		{"invalid url errors", "://missing-scheme", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, err := newGiteaForge("test-token", Options{BaseURL: tt.baseURL})
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got nil", tt.baseURL)
				}
				return
			}
			if err != nil {
				t.Fatalf("newGiteaForge(%q): %v", tt.baseURL, err)
			}
			if f.baseURL != tt.want {
				t.Errorf("baseURL = %q, want %q", f.baseURL, tt.want)
			}
		})
	}
}

func TestGiteaErrorsKeepGiteaPrefix(t *testing.T) {
	_, err := newGiteaForge("test-token", Options{})
	if err == nil || err.Error() != "gitea: BaseURL is required (no public Gitea default)" {
		t.Errorf("missing BaseURL error = %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	f := newTestGitea(t, srv.URL, "hivecommons")
	_, err = f.GetRepo(context.Background(), "hivecommons/hive")
	if err == nil || !strings.HasPrefix(err.Error(), "gitea: get repo hivecommons/hive: gitea API ") {
		t.Errorf("GetRepo error = %v", err)
	}
}

// --- Read path ---

func TestGiteaGetRepo(t *testing.T) {
	var gotAuth, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get(giteaAuthHeader)
		gotPath = r.RequestURI
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(giteaRepoJSON))
	}))
	defer srv.Close()

	f := newTestGitea(t, srv.URL, "hivecommons")
	repo, err := f.GetRepo(context.Background(), "hive")
	if err != nil {
		t.Fatalf("GetRepo: %v", err)
	}
	if gotAuth != giteaTokenScheme+"test-token" {
		t.Errorf("Authorization = %q, want %q", gotAuth, giteaTokenScheme+"test-token")
	}
	if !strings.HasPrefix(gotPath, giteaAPIPath+"/repos/hivecommons/hive") {
		t.Errorf("path = %q, want %s/repos/hivecommons/hive", gotPath, giteaAPIPath)
	}
	if repo.FullName != "hivecommons/hive" || repo.Owner != "hivecommons" || repo.Name != "hive" {
		t.Errorf("repo = %+v", repo)
	}
	if repo.DefaultBranch != "main" || repo.URL == "" || repo.Description != "Fleet automation" {
		t.Errorf("repo fields = %+v", repo)
	}
}

// TestGiteaGetRepoFallbacks covers deriving FullName/Owner/Name from the request
// slug when the response omits them.
func TestGiteaGetRepoFallbacks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"html_url":"https://gitea.example.com/o/p"}`))
	}))
	defer srv.Close()

	f := newTestGitea(t, srv.URL, "")
	repo, err := f.GetRepo(context.Background(), "myorg/myrepo")
	if err != nil {
		t.Fatalf("GetRepo: %v", err)
	}
	if repo.FullName != "myorg/myrepo" {
		t.Errorf("FullName fallback = %q", repo.FullName)
	}
	if repo.Owner != "myorg" || repo.Name != "myrepo" {
		t.Errorf("owner/name fallback = %q/%q", repo.Owner, repo.Name)
	}
}

// TestGiteaBareRepoUsesOrg verifies a bare repo name is prefixed with the org.
func TestGiteaBareRepoUsesOrg(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(giteaRepoJSON))
	}))
	defer srv.Close()

	f := newTestGitea(t, srv.URL, "hivecommons")
	if _, err := f.GetRepo(context.Background(), "hive"); err != nil {
		t.Fatalf("GetRepo: %v", err)
	}
	if !strings.Contains(gotPath, "/repos/hivecommons/hive") {
		t.Errorf("path = %q, want /repos/hivecommons/hive", gotPath)
	}
}

func TestGiteaListOpenIssues(t *testing.T) {
	var gotState, gotType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/issues") {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		gotState = r.URL.Query().Get("state")
		gotType = r.URL.Query().Get("type")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(giteaIssuesJSON))
	}))
	defer srv.Close()

	f := newTestGitea(t, srv.URL, "hivecommons")
	issues, err := f.ListOpenIssues(context.Background(), "hivecommons/hive")
	if err != nil {
		t.Fatalf("ListOpenIssues: %v", err)
	}
	if gotState != giteaStateOpen {
		t.Errorf("state = %q, want open", gotState)
	}
	if gotType != "issues" {
		t.Errorf("type = %q, want issues", gotType)
	}
	// Three entries in JSON but one is a pull_request => filtered to 2.
	if len(issues) != 2 {
		t.Fatalf("got %d issues, want 2 (PR filtered out)", len(issues))
	}
	i0 := issues[0]
	if i0.Number != 7 || i0.Title != "Fix the widget" || i0.Author != "alice" || i0.State != "open" {
		t.Errorf("issue[0] = %+v", i0)
	}
	if len(i0.Labels) != 2 || i0.Labels[0] != "kind/bug" {
		t.Errorf("issue[0].Labels = %v", i0.Labels)
	}
	if len(i0.Assignees) != 2 || i0.Assignees[0] != "bob" {
		t.Errorf("issue[0].Assignees = %v", i0.Assignees)
	}
	if i0.Repo != "hivecommons/hive" {
		t.Errorf("issue[0].Repo = %q", i0.Repo)
	}
	if i0.CreatedAt.IsZero() {
		t.Error("issue[0].CreatedAt is zero")
	}
	// Empty labels must map to a non-nil slice.
	if issues[1].Labels == nil {
		t.Error("issue[1].Labels should be non-nil empty slice")
	}
}

func TestGiteaListOpenChangeRequests(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/pulls") {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(giteaPullsJSON))
	}))
	defer srv.Close()

	f := newTestGitea(t, srv.URL, "hivecommons")
	crs, err := f.ListOpenChangeRequests(context.Background(), "hivecommons/hive")
	if err != nil {
		t.Fatalf("ListOpenChangeRequests: %v", err)
	}
	if len(crs) != 2 {
		t.Fatalf("got %d change requests, want 2", len(crs))
	}
	c0 := crs[0]
	if c0.Number != 101 || c0.Title != "Implement forge abstraction" || c0.Author != "frank" {
		t.Errorf("cr[0] = %+v", c0)
	}
	if c0.Draft {
		t.Error("cr[0].Draft should be false")
	}
	if c0.SourceBranch != "feat-forge" || c0.TargetBranch != "main" || c0.HeadSHA != "abc123def" {
		t.Errorf("cr[0] branches/sha = %q -> %q / %q", c0.SourceBranch, c0.TargetBranch, c0.HeadSHA)
	}
	if !crs[1].Draft {
		t.Error("cr[1] (draft) should map to Draft=true")
	}
}

func TestGiteaChangeRequestsForSourceIncludesClosedAcrossPages(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("state") != "all" {
			t.Errorf("state = %q, want all", r.URL.Query().Get("state"))
		}
		switch r.URL.Query().Get("page") {
		case "1":
			_, _ = w.Write([]byte("[" + strings.Repeat(`{"number":1,"head":{"ref":"other"}},`, giteaPerPage-1) + `{"number":1,"head":{"ref":"other"}}]`))
		case "2":
			_, _ = w.Write([]byte(`[{"number":7,"state":"closed","user":{"login":"person"},"head":{"ref":"topic","repo":{"full_name":"new-owner/widgets"}},"base":{"repo":{"full_name":"New-Owner/widgets"}},"labels":[{"name":"merge-method/merge"}]},{"number":8,"head":{"ref":"topic","repo":{"full_name":"fork/widgets"}},"base":{"repo":{"full_name":"new-owner/widgets"}}}]`))
		default:
			t.Errorf("unexpected page %q", r.URL.Query().Get("page"))
		}
	}))
	defer srv.Close()
	crs, err := newTestGitea(t, srv.URL, "acme").ListChangeRequestsForSource(context.Background(), "acme/widgets", "topic")
	if err != nil || len(crs) != 1 || crs[0].Number != 7 || crs[0].Author != "person" || len(crs[0].Labels) != 1 || crs[0].Labels[0] != "merge-method/merge" {
		t.Fatalf("change requests = %+v, error = %v", crs, err)
	}
}

func TestGiteaChangeRequestsForSourceRejectsUnreadableListing(t *testing.T) {
	for _, body := range []string{`null`, `[{"number":7,"user":{"login":"person"}}]`, `[{"number":7,"head":{"ref":"topic","repo":null}}]`, `[{"number":7,"head":{"ref":"topic","repo":{"full_name":"acme/widgets"}},"base":{"repo":null}}]`, `[{"number":7,"head":{"ref":"topic","repo":{"full_name":"acme/widgets"}},"base":{"repo":{"full_name":""}}}]`} {
		t.Run(body, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()
			if _, err := newTestGitea(t, srv.URL, "acme").ListChangeRequestsForSource(context.Background(), "acme/widgets", "topic"); err == nil {
				t.Fatal("unreadable listing must not establish that the branch is safe")
			}
		})
	}
}

// TestGiteaPagination verifies the loop pages until a short page arrives.
func TestGiteaPagination(t *testing.T) {
	// Build a full first page (giteaPerPage items) then a short second page.
	fullPage := makeGiteaIssuePage(1, giteaPerPage)
	shortPage := makeGiteaIssuePage(giteaPerPage+1, 3)
	var pages []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("limit") != strconv.Itoa(giteaPerPage) {
			t.Errorf("limit = %q, want %d", r.URL.Query().Get("limit"), giteaPerPage)
		}
		pages = append(pages, r.URL.Query().Get("page"))
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("page") {
		case "1":
			_, _ = w.Write([]byte(fullPage))
		case "2":
			_, _ = w.Write([]byte(shortPage))
		default:
			t.Errorf("unexpected page %q", r.URL.Query().Get("page"))
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	defer srv.Close()

	f := newTestGitea(t, srv.URL, "hivecommons")
	issues, err := f.ListOpenIssues(context.Background(), "hivecommons/hive")
	if err != nil {
		t.Fatalf("ListOpenIssues: %v", err)
	}
	if len(issues) != giteaPerPage+3 {
		t.Fatalf("got %d issues across pages, want %d", len(issues), giteaPerPage+3)
	}
	if len(pages) != 2 {
		t.Errorf("requested %d pages, want 2 (stop on short page)", len(pages))
	}
}

// TestGiteaPaginationCap asserts the loop stops after giteaMaxPages even when
// the server always returns full pages.
func TestGiteaPaginationCap(t *testing.T) {
	fullPage := makeGiteaIssuePage(1, giteaPerPage)
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(fullPage)) // always full => would loop without the cap
	}))
	defer srv.Close()

	f := newTestGitea(t, srv.URL, "hivecommons")
	if _, err := f.ListOpenIssues(context.Background(), "hivecommons/hive"); err != nil {
		t.Fatalf("ListOpenIssues: %v", err)
	}
	if requests != giteaMaxPages {
		t.Errorf("made %d requests, want giteaMaxPages=%d", requests, giteaMaxPages)
	}
}

// TestGiteaReadErrorStatuses covers non-2xx responses across all read ops.
func TestGiteaReadErrorStatuses(t *testing.T) {
	statuses := []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusInternalServerError}
	for _, status := range statuses {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"message":"boom"}`))
			}))
			defer srv.Close()

			f := newTestGitea(t, srv.URL, "hivecommons")
			ctx := context.Background()
			if _, err := f.GetRepo(ctx, "hivecommons/hive"); err == nil {
				t.Errorf("GetRepo: expected error for %d", status)
			} else if !strings.Contains(err.Error(), strconv.Itoa(status)) {
				t.Errorf("GetRepo error should mention %d: %v", status, err)
			}
			if _, err := f.ListOpenIssues(ctx, "hivecommons/hive"); err == nil {
				t.Errorf("ListOpenIssues: expected error for %d", status)
			}
			if _, err := f.ListOpenChangeRequests(ctx, "hivecommons/hive"); err == nil {
				t.Errorf("ListOpenChangeRequests: expected error for %d", status)
			}
		})
	}
}

// TestGiteaMalformedJSON ensures malformed bodies surface a decode error.
func TestGiteaMalformedJSON(t *testing.T) {
	bodies := map[string]string{
		"garbage":         "not json",
		"empty":           "",
		"truncated array": "[{",
		"wrong type":      `{"not":"an array"}`,
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()

			f := newTestGitea(t, srv.URL, "hivecommons")
			ctx := context.Background()
			if name != "wrong type" {
				if _, err := f.GetRepo(ctx, "hivecommons/hive"); err == nil {
					t.Errorf("GetRepo: expected decode error for %q", name)
				}
			}
			if _, err := f.ListOpenIssues(ctx, "hivecommons/hive"); err == nil {
				t.Errorf("ListOpenIssues: expected decode error for %q", name)
			}
			if _, err := f.ListOpenChangeRequests(ctx, "hivecommons/hive"); err == nil {
				t.Errorf("ListOpenChangeRequests: expected decode error for %q", name)
			}
		})
	}
}

// TestGiteaReadBodyError exercises the getRaw read-error branch via a truncated
// body under an advertised Content-Length.
func TestGiteaReadBodyError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Fatal("ResponseWriter is not a Hijacker")
			return
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 1000\r\n\r\nshort"))
		_ = conn.Close()
	}))
	defer srv.Close()

	f := newTestGitea(t, srv.URL, "hivecommons")
	_, err := f.GetRepo(context.Background(), "hivecommons/hive")
	if err == nil {
		t.Fatal("expected read error for truncated body")
	}
	if !strings.Contains(err.Error(), "reading body") {
		t.Errorf("error should mention reading body: %v", err)
	}
}

// TestGiteaRequestBuildError forces http.NewRequestWithContext to fail.
func TestGiteaRequestBuildError(t *testing.T) {
	f := &giteaForge{
		baseURL: "http://example.com/\x7f",
		http:    &http.Client{},
	}
	if _, err := f.GetRepo(context.Background(), "a/b"); err == nil {
		t.Fatal("expected request-build error, got nil")
	}
}

// --- Write path ---

func TestGiteaCreateIssueComment(t *testing.T) {
	var gotMethod, gotAuth, gotCT, gotBody, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotAuth = r.Method, r.Header.Get(giteaAuthHeader)
		gotCT, gotPath = r.Header.Get("Content-Type"), r.URL.Path
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":1}`))
	}))
	defer srv.Close()

	f := newTestGitea(t, srv.URL, "hivecommons")
	if err := f.CreateIssueComment(context.Background(), "hive", 7, "hello"); err != nil {
		t.Fatalf("CreateIssueComment: %v", err)
	}
	if gotMethod != http.MethodPost {
		t.Errorf("method = %q, want POST", gotMethod)
	}
	if gotAuth != giteaTokenScheme+"test-token" {
		t.Errorf("Authorization = %q", gotAuth)
	}
	if gotCT != "application/json" {
		t.Errorf("Content-Type = %q", gotCT)
	}
	if !strings.HasSuffix(gotPath, "/repos/hivecommons/hive/issues/7/comments") {
		t.Errorf("path = %q", gotPath)
	}
	if !strings.Contains(gotBody, `"body":"hello"`) {
		t.Errorf("body = %q", gotBody)
	}
}

func TestGiteaAddLabels(t *testing.T) {
	var requests int
	var gotMethod, gotBody, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		gotMethod, gotPath = r.Method, r.URL.Path
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusOK)
		// Echo the requested labels back as applied, as the forge does
		// for labels the repo has.
		_, _ = w.Write(echoAppliedLabels(b))
	}))
	defer srv.Close()

	f := newTestGitea(t, srv.URL, "hivecommons")

	// Empty labels => no-op.
	if err := f.AddLabels(context.Background(), "hive", 7, nil); err != nil {
		t.Fatalf("AddLabels(empty): %v", err)
	}
	if requests != 0 {
		t.Errorf("empty AddLabels made %d requests, want 0", requests)
	}

	if err := f.AddLabels(context.Background(), "hive", 7, []string{"kind/bug", "hold"}); err != nil {
		t.Fatalf("AddLabels: %v", err)
	}
	if gotMethod != http.MethodPost {
		t.Errorf("method = %q, want POST", gotMethod)
	}
	if !strings.HasSuffix(gotPath, "/repos/hivecommons/hive/issues/7/labels") {
		t.Errorf("path = %q", gotPath)
	}
	// Verify the labels array round-trips.
	var payload struct {
		Labels []string `json:"labels"`
	}
	if err := json.Unmarshal([]byte(gotBody), &payload); err != nil {
		t.Fatalf("body not valid JSON: %v (%q)", err, gotBody)
	}
	if len(payload.Labels) != 2 || payload.Labels[0] != "kind/bug" {
		t.Errorf("labels = %v", payload.Labels)
	}
}

func TestGiteaAddLabelsReportsDroppedNames(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"name":"kind/bug"}]`))
	}))
	defer srv.Close()
	f := newTestGitea(t, srv.URL, "hivecommons")

	err := f.AddLabels(context.Background(), "hive", 7, []string{"kind/bug", "no-such-label"})
	if err == nil || !strings.Contains(err.Error(), "no-such-label") {
		t.Fatalf("err = %v, want it to name no-such-label", err)
	}
}

func TestGiteaRemoveLabel(t *testing.T) {
	var gotMethod, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == giteaAPIPath+"/repos/hivecommons/hive/issues/7/labels" {
			_, _ = w.Write([]byte(`[{"id":98,"name":"kind/bug"},{"id":99,"name":"hold"}]`))
			return
		}
		gotMethod, gotPath = r.Method, r.URL.Path
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	f := newTestGitea(t, srv.URL, "hivecommons")
	if err := f.RemoveLabel(context.Background(), "hive", 7, "hold"); err != nil {
		t.Fatalf("RemoveLabel: %v", err)
	}
	if gotMethod != http.MethodDelete {
		t.Errorf("method = %q, want DELETE", gotMethod)
	}
	if !strings.HasSuffix(gotPath, "/repos/hivecommons/hive/issues/7/labels/99") {
		t.Errorf("path = %q", gotPath)
	}
}

// TestGiteaSetHoldClearsOrgLevelLabel covers #9180: a hold label defined at
// the organisation level is absent from /repos/{owner}/{repo}/labels, so
// resolving the id from the repo list returned nil without deleting and the PR
// stayed held. The id must come from the labels actually on the PR.
func TestGiteaSetHoldClearsOrgLevelLabel(t *testing.T) {
	var deleted string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == giteaAPIPath+"/repos/hivecommons/hive/labels":
			_, _ = w.Write([]byte(`[{"id":3,"name":"kind/bug"}]`))
		case r.Method == http.MethodGet && r.URL.Path == giteaAPIPath+"/repos/hivecommons/hive/issues/7/labels":
			_, _ = w.Write([]byte(`[{"id":3,"name":"kind/bug"},{"id":501,"name":"hold"}]`))
		case r.Method == http.MethodDelete:
			deleted = r.URL.Path
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	f := newTestGitea(t, srv.URL, "hivecommons")
	if err := f.SetHold(context.Background(), "hive", 7, false); err != nil {
		t.Fatalf("SetHold(false): %v", err)
	}
	if want := giteaAPIPath + "/repos/hivecommons/hive/issues/7/labels/501"; deleted != want {
		t.Fatalf("DELETE path = %q, want %q (org-level hold label left on the PR)", deleted, want)
	}
}

// TestGiteaRemoveLabelAttachedWithoutIDErrors: a label that is on the PR but
// carries no usable id cannot be deleted; reporting success would leave it in
// place silently (#9180), so RemoveLabel must return an error.
func TestGiteaRemoveLabelAttachedWithoutIDErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`[{"name":"hold"}]`))
			return
		}
		t.Errorf("unexpected write for unresolvable label: %s %s", r.Method, r.URL.Path)
	}))
	defer srv.Close()

	f := newTestGitea(t, srv.URL, "hivecommons")
	err := f.RemoveLabel(context.Background(), "hive", 7, "hold")
	if err == nil || !strings.Contains(err.Error(), "no resolvable id") {
		t.Fatalf("RemoveLabel = %v, want unresolvable-id error", err)
	}
}

// TestGiteaRemoveLabelNotFoundIsOK verifies a 404 on remove is treated as
// success (idempotent-remove contract).
func TestGiteaRemoveLabelNotFoundIsOK(t *testing.T) {
	var deleted bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`[{"id":99,"name":"other"}]`))
			return
		}
		t.Fatalf("unexpected delete for absent label: %s %s", r.Method, r.URL.Path)
	}))
	defer srv.Close()

	f := newTestGitea(t, srv.URL, "hivecommons")
	if err := f.RemoveLabel(context.Background(), "hive", 7, "absent"); err != nil {
		t.Errorf("RemoveLabel of an undefined label should be nil, got %v", err)
	}
	if deleted {
		t.Error("RemoveLabel of an undefined label should not reach the DELETE")
	}
}

// TestGiteaRemoveLabelByIDString verifies that a decimal id passed as the
// label argument (the stage-engine labeler's spelling, taken from its fresh
// issue read) deletes by that id directly, without the repo-labels lookup a
// name needs.
func TestGiteaRemoveLabelByIDString(t *testing.T) {
	var gotMethod, gotPath string
	var listedLabels bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/repos/hivecommons/hive/labels"):
			listedLabels = true
			_, _ = w.Write([]byte(`[{"id": 42, "name": "hold"}]`))
		default:
			gotMethod, gotPath = r.Method, r.URL.Path
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()

	f := newTestGitea(t, srv.URL, "hivecommons")
	if err := f.RemoveLabel(context.Background(), "hive", 7, "42"); err != nil {
		t.Fatalf("RemoveLabel by id string: %v", err)
	}
	if gotMethod != http.MethodDelete || !strings.HasSuffix(gotPath, "/repos/hivecommons/hive/issues/7/labels/42") {
		t.Errorf("RemoveLabel sent %s %s, want DELETE .../issues/7/labels/42", gotMethod, gotPath)
	}
	if listedLabels {
		t.Error("RemoveLabel by id string should not list the repo labels")
	}
}

func TestGiteaSetHold(t *testing.T) {
	var lastMethod, lastPath, lastBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/labels") {
			_, _ = w.Write([]byte(`[{"id":99,"name":"hold"}]`))
			return
		}
		lastMethod, lastPath = r.Method, r.URL.Path
		b, _ := io.ReadAll(r.Body)
		lastBody = string(b)
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/repos/hivecommons/hive/labels"):
			_, _ = w.Write([]byte(`[{"id": 5, "name": "hold"}]`))
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(echoAppliedLabels(b))
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()

	f := newTestGitea(t, srv.URL, "hivecommons")

	if err := f.SetHold(context.Background(), "hive", 7, true); err != nil {
		t.Fatalf("SetHold(true): %v", err)
	}
	if lastMethod != http.MethodPost || !strings.Contains(lastBody, holdLabel) {
		t.Errorf("SetHold(true) = %s body=%q", lastMethod, lastBody)
	}

	if err := f.SetHold(context.Background(), "hive", 7, false); err != nil {
		t.Fatalf("SetHold(false): %v", err)
	}
	if lastMethod != http.MethodDelete {
		t.Errorf("SetHold(false) method = %q, want DELETE", lastMethod)
	}
	if !strings.HasSuffix(lastPath, "/repos/hivecommons/hive/issues/7/labels/99") {
		t.Errorf("SetHold(false) path = %q, want the hold label's id", lastPath)
	}
}

func TestGiteaSetIssueState(t *testing.T) {
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || r.URL.Path != giteaAPIPath+"/repos/hivecommons/hive/issues/7" {
			t.Fatalf("request = %s %s", r.Method, r.URL.Path)
		}
		data, _ := io.ReadAll(r.Body)
		gotBody = string(data)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	f := newTestGitea(t, srv.URL, "hivecommons")
	if err := f.SetIssueState(context.Background(), "hive", 7, "closed"); err != nil {
		t.Fatalf("SetIssueState: %v", err)
	}
	if !strings.Contains(gotBody, `"state":"closed"`) {
		t.Fatalf("body = %q", gotBody)
	}
}

// TestGiteaWriteErrorStatuses covers non-2xx (excluding the tolerated 404 on
// remove) on the write ops.
func TestGiteaWriteErrorStatuses(t *testing.T) {
	statuses := []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusInternalServerError}
	for _, status := range statuses {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"message":"boom"}`))
			}))
			defer srv.Close()

			f := newTestGitea(t, srv.URL, "hivecommons")
			ctx := context.Background()
			if err := f.CreateIssueComment(ctx, "hive", 7, "x"); err == nil {
				t.Errorf("CreateIssueComment: expected error for %d", status)
			} else if !strings.Contains(err.Error(), strconv.Itoa(status)) {
				t.Errorf("error should mention %d: %v", status, err)
			}
			if err := f.AddLabels(ctx, "hive", 7, []string{"x"}); err == nil {
				t.Errorf("AddLabels: expected error for %d", status)
			}
			if err := f.RemoveLabel(ctx, "hive", 7, "x"); err == nil {
				t.Errorf("RemoveLabel: expected error for %d", status)
			}
		})
	}
}

// TestGiteaWriteRequestBuildError covers the doWrite build-error branch.
func TestGiteaWriteRequestBuildError(t *testing.T) {
	f := &giteaForge{baseURL: "http://example.com/\x7f", http: &http.Client{}}
	if err := f.CreateIssueComment(context.Background(), "a/b", 1, "x"); err == nil {
		t.Fatal("expected request-build error, got nil")
	}
}

// TestGiteaNoTokenNoAuthHeader verifies the Authorization header is omitted when
// no token is configured, on both read and write.
func TestGiteaNoTokenNoAuthHeader(t *testing.T) {
	var sawAuth bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(giteaAuthHeader) != "" {
			sawAuth = true
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(giteaRepoJSON))
	}))
	defer srv.Close()

	f, err := newGiteaForge("", Options{BaseURL: srv.URL, Org: "hivecommons"})
	if err != nil {
		t.Fatalf("newGiteaForge: %v", err)
	}
	if _, err := f.GetRepo(context.Background(), "hive"); err != nil {
		t.Fatalf("GetRepo: %v", err)
	}
	if err := f.CreateIssueComment(context.Background(), "hive", 7, "x"); err != nil {
		t.Fatalf("CreateIssueComment: %v", err)
	}
	if sawAuth {
		t.Error("Authorization header should be absent with empty token")
	}
}

// --- Helper / guard tests ---

func TestGiteaOwnerRepo(t *testing.T) {
	tests := []struct {
		name, org, repo, wantOwner, wantName string
	}{
		{"bare with org", "acme", "widget", "acme", "widget"},
		{"already qualified", "acme", "other/widget", "other", "widget"},
		{"bare no org", "", "widget", "", "widget"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &giteaForge{org: tt.org}
			owner, name := f.ownerRepo(tt.repo)
			if owner != tt.wantOwner || name != tt.wantName {
				t.Errorf("ownerRepo(%q) = %q,%q want %q,%q", tt.repo, owner, name, tt.wantOwner, tt.wantName)
			}
		})
	}
}

func TestLabelNames(t *testing.T) {
	// nil => non-nil empty slice.
	if got := labelNames(nil); got == nil || len(got) != 0 {
		t.Errorf("labelNames(nil) = %v, want non-nil empty", got)
	}
	in := []gtLabel{{Name: "a"}, {Name: ""}, {Name: "b"}}
	got := labelNames(in)
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("labelNames(%v) = %v, want [a b] (empty skipped)", in, got)
	}
}

func TestLoginNames(t *testing.T) {
	if got := loginNames(nil); got == nil || len(got) != 0 {
		t.Errorf("loginNames(nil) = %v, want non-nil empty", got)
	}
	in := []gtUser{{Login: "x"}, {Login: ""}, {Login: "y"}}
	got := loginNames(in)
	if len(got) != 2 || got[0] != "x" || got[1] != "y" {
		t.Errorf("loginNames(%v) = %v, want [x y]", in, got)
	}
}

// makeGiteaIssuePage builds a JSON array of n plain issues starting at issue
// number `start`, for pagination tests.
func makeGiteaIssuePage(start, n int) string {
	var b strings.Builder
	b.WriteByte('[')
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"number":%d,"title":"t","state":"open","user":{"login":"a"}}`, start+i)
	}
	b.WriteByte(']')
	return b.String()
}

// --- Merge path tests ---

// giteaMergeServer serves the two endpoints the merge path uses: the PR read
// that decides the gates, and the merge POST. get shapes the PR body; post
// writes the merge answer. A nil post fails the test if the merge is called,
// which is how the gate cases prove they refuse before the wire.
func giteaMergeServer(t *testing.T, get func() map[string]any, post func(w http.ResponseWriter, p giteaMergePayload)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(get())
		case http.MethodPost:
			if post == nil {
				t.Errorf("POST %s called — the gate must refuse before the merge", r.URL.Path)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			var p giteaMergePayload
			_ = json.NewDecoder(r.Body).Decode(&p)
			post(w, p)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

// openPR is the forge-neutral "mergeable, ungated" PR the cases start from.
func openPR(sha string) map[string]any {
	return map[string]any{
		"number": 1,
		"state":  "open",
		"merged": false,
		"head":   map[string]any{"ref": "feature", "sha": sha},
		"base":   map[string]any{"ref": "main"},
	}
}

func TestGiteaMergeSuccess(t *testing.T) {
	var gotAuth, gotPath, gotCT string
	var gotPayload giteaMergePayload

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/hivecommons/hive/pulls/101":
			_ = json.NewEncoder(w).Encode(openPR("1111111111111111111111111111111111111111"))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/hivecommons/hive/pulls/101/merge":
			gotAuth = r.Header.Get(giteaAuthHeader)
			gotPath = r.URL.Path
			gotCT = r.Header.Get("Content-Type")
			_ = json.NewDecoder(r.Body).Decode(&gotPayload)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "pull request merged"})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	f := newTestGitea(t, srv.URL, "hivecommons")
	if err := f.Merge(context.Background(), "hivecommons/hive", 101, MergeOptions{}); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if gotAuth != giteaTokenScheme+"test-token" {
		t.Errorf("Authorization = %q", gotAuth)
	}
	if gotPath != "/api/v1/repos/hivecommons/hive/pulls/101/merge" {
		t.Errorf("path = %s", gotPath)
	}
	if gotCT != "application/json" {
		t.Errorf("Content-Type = %q", gotCT)
	}
	if gotPayload.Do != "merge" {
		t.Errorf("Do = %q, want merge", gotPayload.Do)
	}
	if gotPayload.HeadCommitID != "" || gotPayload.DeleteBranchAfterMerge {
		t.Errorf("payload = %+v, want no pin and no branch delete", gotPayload)
	}
}

func TestGiteaMergeStrategies(t *testing.T) {
	cases := []struct {
		strategy string
		wantDo   string
	}{
		{"", "merge"},
		{string(MergeStrategyMerge), "merge"},
		{string(MergeStrategySquash), "squash"},
		{string(MergeStrategyRebase), "rebase"},
		{"rebase-merge", "rebase-merge"},
	}

	for _, tc := range cases {
		t.Run(tc.strategy, func(t *testing.T) {
			var gotDo string
			srv := giteaMergeServer(t,
				func() map[string]any { return openPR("abc") },
				func(w http.ResponseWriter, p giteaMergePayload) {
					gotDo = p.Do
					_ = json.NewEncoder(w).Encode(map[string]any{})
				})
			defer srv.Close()

			f := newTestGitea(t, srv.URL, "o")
			if err := f.Merge(context.Background(), "o/r", 1, MergeOptions{Strategy: tc.strategy}); err != nil {
				t.Fatalf("Merge: %v", err)
			}
			if gotDo != tc.wantDo {
				t.Errorf("Do = %q, want %q", gotDo, tc.wantDo)
			}
		})
	}
}

func TestGiteaMergeStrategyUnsupported(t *testing.T) {
	f := newTestGitea(t, "https://gitea.example.com", "o")
	err := f.Merge(context.Background(), "o/r", 1, MergeOptions{Strategy: "fast-forward-only"})
	if err == nil || !strings.Contains(err.Error(), "unsupported merge strategy") {
		t.Fatalf("err = %v, want an unsupported-strategy refusal", err)
	}
}

func TestGiteaMergeDeleteBranch(t *testing.T) {
	var gotDelete bool
	srv := giteaMergeServer(t,
		func() map[string]any { return openPR("abc") },
		func(w http.ResponseWriter, p giteaMergePayload) {
			gotDelete = p.DeleteBranchAfterMerge
			_ = json.NewEncoder(w).Encode(map[string]any{})
		})
	defer srv.Close()

	f := newTestGitea(t, srv.URL, "o")
	if err := f.Merge(context.Background(), "o/r", 1, MergeOptions{DeleteBranch: true}); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if !gotDelete {
		t.Errorf("delete_branch_after_merge = false, want true")
	}
}

// TestGiteaMergeHeadCommitIDGuard pins the server-side half of the head guard:
// the SHA the caller decided on is sent as head_commit_id, so a push landing
// between the read and the merge is refused by Gitea, not only locally.
func TestGiteaMergeHeadCommitIDGuard(t *testing.T) {
	var gotHeadCommitID string
	const expected = "commit-12345"
	srv := giteaMergeServer(t,
		func() map[string]any { return openPR(expected) },
		func(w http.ResponseWriter, p giteaMergePayload) {
			gotHeadCommitID = p.HeadCommitID
			_ = json.NewEncoder(w).Encode(map[string]any{})
		})
	defer srv.Close()

	f := newTestGitea(t, srv.URL, "o")
	if err := f.Merge(context.Background(), "o/r", 1, MergeOptions{HeadSHA: expected}); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if gotHeadCommitID != expected {
		t.Errorf("head_commit_id = %q, want %q", gotHeadCommitID, expected)
	}
}

func TestGiteaMergeHeadMismatchLocal(t *testing.T) {
	srv := giteaMergeServer(t, func() map[string]any { return openPR("head-actual") }, nil)
	defer srv.Close()

	f := newTestGitea(t, srv.URL, "o")
	err := f.Merge(context.Background(), "o/r", 1, MergeOptions{HeadSHA: "head-stale"})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}
}

func TestGiteaMergeHoldGate(t *testing.T) {
	srv := giteaMergeServer(t, func() map[string]any {
		pr := openPR("h1")
		pr["labels"] = []map[string]any{{"name": "hold"}}
		return pr
	}, nil)
	defer srv.Close()

	f := newTestGitea(t, srv.URL, "o")
	err := f.Merge(context.Background(), "o/r", 1, MergeOptions{})
	if !errors.Is(err, ErrHoldActive) {
		t.Fatalf("err = %v, want ErrHoldActive", err)
	}
}

func TestGiteaMergeAlreadyMerged(t *testing.T) {
	srv := giteaMergeServer(t, func() map[string]any {
		return map[string]any{
			"number":           1,
			"state":            "closed",
			"merged":           true,
			"merge_commit_sha": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			"head":             map[string]any{"sha": "h1"},
		}
	}, nil)
	defer srv.Close()

	f := newTestGitea(t, srv.URL, "o")
	err := f.Merge(context.Background(), "o/r", 1, MergeOptions{})
	if !errors.Is(err, ErrAlreadyMerged) {
		t.Fatalf("err = %v, want ErrAlreadyMerged", err)
	}
}

// TestGiteaMergeForgejoParity covers the Forgejo spelling of a merged PR
// (merged_commit_id rather than merge_commit_sha): the state field is what
// decides, so the already-merged answer is identical on both servers.
func TestGiteaMergeForgejoParity(t *testing.T) {
	srv := giteaMergeServer(t, func() map[string]any {
		return map[string]any{
			"number":           1,
			"state":            "closed",
			"merged":           true,
			"merged_commit_id": "dddddddddddddddddddddddddddddddddddddddd",
			"head":             map[string]any{"sha": "h1"},
		}
	}, nil)
	defer srv.Close()

	f := newTestGitea(t, srv.URL, "o")
	if err := f.Merge(context.Background(), "o/r", 1, MergeOptions{}); !errors.Is(err, ErrAlreadyMerged) {
		t.Fatalf("err = %v, want ErrAlreadyMerged", err)
	}
}

// TestGiteaMerge409Conflict covers both things Gitea answers 409 for. Both are
// ErrConflict under this contract, but the message must name the right one:
// classifying on "was a pin supplied" reported every genuine merge conflict as
// a moved head, which is the opposite diagnosis.
func TestGiteaMerge409Conflict(t *testing.T) {
	t.Run("head out of date", func(t *testing.T) {
		srv := giteaMergeServer(t,
			func() map[string]any { return openPR("h1") },
			func(w http.ResponseWriter, _ giteaMergePayload) {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"message": "head out of date"})
			})
		defer srv.Close()

		f := newTestGitea(t, srv.URL, "o")
		err := f.Merge(context.Background(), "o/r", 1, MergeOptions{HeadSHA: "h1"})
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("err = %v, want ErrConflict", err)
		}
		if !strings.Contains(err.Error(), "head moved") {
			t.Errorf("err = %v, want the head-moved diagnosis", err)
		}
	})

	// The quadrant the pin used to hide: a real git conflict, reported as a
	// bare ErrMergeConflicts object with no "message" key, while the caller
	// did pin a head that has NOT moved.
	t.Run("git conflict with an unchanged pinned head", func(t *testing.T) {
		srv := giteaMergeServer(t,
			func() map[string]any { return openPR("h1") },
			func(w http.ResponseWriter, _ giteaMergePayload) {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"Style": "merge", "StdOut": "CONFLICT (content): Merge conflict in a.go", "StdErr": "", "Err": "exit status 1",
				})
			})
		defer srv.Close()

		f := newTestGitea(t, srv.URL, "o")
		err := f.Merge(context.Background(), "o/r", 1, MergeOptions{HeadSHA: "h1"})
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("err = %v, want ErrConflict", err)
		}
		if strings.Contains(err.Error(), "head moved") {
			t.Errorf("err = %v, want a merge-conflict diagnosis, not head-moved", err)
		}
	})

	t.Run("git conflict without a pin", func(t *testing.T) {
		srv := giteaMergeServer(t,
			func() map[string]any { return openPR("h1") },
			func(w http.ResponseWriter, _ giteaMergePayload) {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"message": "merge conflict"})
			})
		defer srv.Close()

		f := newTestGitea(t, srv.URL, "o")
		err := f.Merge(context.Background(), "o/r", 1, MergeOptions{})
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("err = %v, want ErrConflict", err)
		}
		if strings.Contains(err.Error(), "head moved") {
			t.Errorf("err = %v, want a merge-conflict diagnosis, not head-moved", err)
		}
	})
}

func TestGiteaMerge405MethodNotAllowed(t *testing.T) {
	t.Run("not mergeable", func(t *testing.T) {
		srv := giteaMergeServer(t,
			func() map[string]any { return openPR("h1") },
			func(w http.ResponseWriter, _ giteaMergePayload) {
				w.WriteHeader(http.StatusMethodNotAllowed)
				_ = json.NewEncoder(w).Encode(map[string]any{"message": "PR is not mergeable"})
			})
		defer srv.Close()

		f := newTestGitea(t, srv.URL, "o")
		err := f.Merge(context.Background(), "o/r", 1, MergeOptions{})
		if !errors.Is(err, ErrNotMergeable) {
			t.Fatalf("err = %v, want ErrNotMergeable", err)
		}
	})

	// Gitea answers 405 for an already-merged PR too, and not always with a
	// message that says so — the re-read of the change's state is what decides.
	t.Run("already merged on 405, state is the evidence", func(t *testing.T) {
		calls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.Method {
			case http.MethodGet:
				calls++
				_ = json.NewEncoder(w).Encode(map[string]any{
					"number": 1, "state": "closed", "merged": calls > 1,
					"merge_commit_sha": "cccccccccccccccccccccccccccccccccccccccc",
					"head":             map[string]any{"sha": "h1"},
				})
			case http.MethodPost:
				w.WriteHeader(http.StatusMethodNotAllowed)
				_ = json.NewEncoder(w).Encode(map[string]any{"message": "cannot merge"})
			}
		}))
		defer srv.Close()

		f := newTestGitea(t, srv.URL, "o")
		err := f.Merge(context.Background(), "o/r", 1, MergeOptions{})
		if !errors.Is(err, ErrAlreadyMerged) {
			t.Fatalf("err = %v, want ErrAlreadyMerged", err)
		}
	})
}

func TestGiteaMergeInvalidNumber(t *testing.T) {
	f := newTestGitea(t, "https://gitea.example.com", "o")
	for _, n := range []int{0, -1} {
		err := f.Merge(context.Background(), "o/r", n, MergeOptions{})
		if err == nil || !strings.Contains(err.Error(), "change number must be > 0") {
			t.Errorf("Merge(n=%d) err = %v, want a number refusal", n, err)
		}
	}
}

// TestGiteaMergeEmptyPostResponseIsSuccess pins Gitea's standard answer: the
// merge endpoint returns APIEmpty ({}), which is success and needs no further
// call to confirm it.
func TestGiteaMergeEmptyPostResponseIsSuccess(t *testing.T) {
	getCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			getCalls++
			_ = json.NewEncoder(w).Encode(openPR("h1"))
		case http.MethodPost:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	f := newTestGitea(t, srv.URL, "o")
	if err := f.Merge(context.Background(), "o/r", 1, MergeOptions{}); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if getCalls != 1 {
		t.Errorf("got %d GET calls, want 1 (the gate read only)", getCalls)
	}
}
