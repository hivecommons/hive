package github

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestAddedInternalMetadata(t *testing.T) {
	filed := "*" + "Filed" + " by outreach agent (ACMM L6 — full mode)*"
	hive := "— " + "hive" + ": agent=outreach backend=agy"
	tests := []struct {
		name     string
		patch    string
		wantLine int
		wantKind string
	}{
		{
			name:     "agent attribution added",
			patch:    "@@ -8,2 +8,3 @@\n context\n+" + filed + "\n context\n",
			wantLine: 9,
			wantKind: "agent attribution",
		},
		{name: "ts object key named hive", patch: "@@ -0,0 +1 @@\n+    hive: { ...shared },\n"},
		{name: "yaml hive true", patch: "@@ -0,0 +1 @@\n+hive: true\n"},
		{name: "yaml hive key", patch: "@@ -0,0 +1 @@\n+hive:\n"},
		{name: "yaml hive key with comment", patch: "@@ -0,0 +1 @@\n+hive:  # comment\n"},
		{name: "yaml indented hive key", patch: "@@ -0,0 +1 @@\n+  hive:\n"},
		{
			name:     "hive footer with dashes",
			patch:    "@@ -0,0 +1 @@\n+-- " + "hive" + ": agent=scanner backend=claude model=x hive_version=1\n",
			wantLine: 1,
			wantKind: "hive run",
		},
		{
			name:     "hive footer with em dash",
			patch:    "@@ -0,0 +1 @@\n+\u2014 " + "hive" + ": backend=omp model=x effort=high\n",
			wantLine: 1,
			wantKind: "hive run",
		},
		{
			name:     "hive footer bare",
			patch:    "@@ -0,0 +1 @@\n+" + "hive" + ": agent=scanner backend=claude\n",
			wantLine: 1,
			wantKind: "hive run",
		},
		{
			name:     "hive run trailer added",
			patch:    "@@ -0,0 +1,2 @@\n+# Page\n+" + hive + "\n",
			wantLine: 2,
			wantKind: "hive run",
		},
		{
			name:  "removed attribution allowed",
			patch: "@@ -1,2 +1 @@\n-" + filed + "\n clean\n",
		},
		{
			name:  "context attribution allowed",
			patch: "@@ -1,2 +1,3 @@\n " + filed + "\n+real content\n context\n",
		},
		{
			name:  "edited pre-existing attribution line allowed",
			patch: "@@ -5 +5 @@\n-gh pr create --body \"Closes #1\" " + filed + "\n+gh pr create --body \"Fixes #1\" " + filed + "\n",
		},
		{
			name:  "edited pre-existing hive run line allowed",
			patch: "@@ -5 +5 @@\n-" + hive + " model=a\n+" + hive + " model=b\n",
		},
		{
			name:     "new attribution beside removed different attribution",
			patch:    "@@ -5 +5,2 @@\n-" + filed + "\n+" + strings.Replace(filed, "outreach", "scanner", 1) + "\n+ok\n",
			wantLine: 5,
			wantKind: "agent attribution",
		},
		{
			name:     "added attribution beside removed hive run",
			patch:    "@@ -5 +5,2 @@\n-" + hive + "\n+text\n+" + filed + "\n",
			wantLine: 6,
			wantKind: "agent attribution",
		},
		{
			name:  "ordinary authorship prose allowed",
			patch: "@@ -1 +1 @@\n+Filed by the release engineering team.\n",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			line, kind, found := addedInternalMetadata(tc.patch)
			if tc.wantKind == "" {
				if found {
					t.Fatalf("unexpected match at line %d (%s)", line, kind)
				}
				return
			}
			if !found || line != tc.wantLine || kind != tc.wantKind {
				t.Fatalf("got (%d, %q, %v), want (%d, %q, true)", line, kind, found, tc.wantLine, tc.wantKind)
			}
		})
	}
}

func TestPRRequestWatcherRejectsInternalMetadata(t *testing.T) {
	created := 0
	filed := "*" + "Filed" + " by outreach agent (ACMM L6 — full mode)*"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r":
			_, _ = io.WriteString(w, `{"default_branch":"docs"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/compare/docs...outreach/page":
			_ = json.NewEncoder(w).Encode(map[string]any{"files": []map[string]string{{
				"filename": "docs/page.md",
				"patch":    "@@ -1 +1,3 @@\n # Page\n+copy\n+" + filed,
			}}})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/pulls":
			created++
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClientForTest(srv.URL, "o", []string{"r"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	c.prAuthz = func(string, int) error { return nil }
	dir := t.TempDir()
	old := prRequestDirForTest
	prRequestDirForTest = dir
	defer func() { prRequestDirForTest = old }()

	reqPath, err := WritePRRequest(dir, PRRequest{
		Repo: "o/r", Head: "outreach/page", Title: "docs: add page", Body: "adds the docs page", Agent: "outreach",
	})
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessPRRequestsOnce(context.Background())

	if created != 0 {
		t.Fatalf("unsafe content must not create a PR; got %d creates", created)
	}
	if _, err := os.Stat(reqPath + ".rejected"); err != nil {
		t.Fatalf("unsafe request was not quarantined as .rejected: %v", err)
	}
	result, err := os.ReadFile(strings.TrimSuffix(reqPath, ".json") + ".result.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"docs/page.md:3", "PR body or commit trailer"} {
		if !strings.Contains(string(result), want) {
			t.Errorf("result %q does not contain %q", result, want)
		}
	}
}

// TestPRRequestWatcherRejectsBaseDrift covers hivecommons/hive#6807: a head
// cut from the repository default instead of the PR target compares hundreds
// of commits behind the base. The watcher must reject the request loudly
// instead of opening an unmergeable, unreviewable PR.
func TestPRRequestWatcherRejectsBaseDrift(t *testing.T) {
	created := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/compare/testing...quality/fix":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"behind_by": 546,
				"files":     []map[string]string{},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/pulls":
			created++
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClientForTest(srv.URL, "o", []string{"r"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	c.prAuthz = func(string, int) error { return nil }
	dir := t.TempDir()
	old := prRequestDirForTest
	prRequestDirForTest = dir
	defer func() { prRequestDirForTest = old }()

	reqPath, err := WritePRRequest(dir, PRRequest{
		Repo: "o/r", Head: "quality/fix", Base: "testing", Title: "fix: small change", Body: "a real change", Agent: "quality",
	})
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessPRRequestsOnce(context.Background())

	if created != 0 {
		t.Fatalf("wrongly-cut branch must not create a PR; got %d creates", created)
	}
	if _, err := os.Stat(reqPath + ".rejected"); err != nil {
		t.Fatalf("drifted request was not quarantined as .rejected: %v", err)
	}
	result, err := os.ReadFile(strings.TrimSuffix(reqPath, ".json") + ".result.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"546 commits behind", "origin/testing"} {
		if !strings.Contains(string(result), want) {
			t.Errorf("result %q does not contain %q", result, want)
		}
	}
}

// TestValidatePRRequestContentAllowsOrdinaryStaleness pins the boundary: a
// branch cut from the base's own tip is behind only by commits that landed
// since the cut, which must not trip the drift gate.
func TestValidatePRRequestContentAllowsOrdinaryStaleness(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"behind_by": prRequestMaxBaseDriftCommits,
			"files":     []map[string]string{},
		})
	}))
	defer srv.Close()
	c := NewClientForTest(srv.URL, "o", []string{"r"}, slog.Default())

	err := c.validatePRRequestContent(context.Background(), PRRequest{Repo: "o/r", Base: "testing", Head: "fix"})
	if err != nil {
		t.Fatalf("behind_by at the limit must pass, got: %v", err)
	}
}

// TestValidatePRRequestContentDriftBeatsFileLimit pins the check order: a
// wrongly-cut branch usually also has a huge diff. The drift rejection —
// permanent, with the actual cause — must win.
func TestValidatePRRequestContentDriftBeatsFileLimit(t *testing.T) {
	files := make([]map[string]string, githubCompareFileLimit)
	for i := range files {
		files[i] = map[string]string{"filename": "f", "patch": ""}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"behind_by": 546, "files": files})
	}))
	defer srv.Close()
	c := NewClientForTest(srv.URL, "o", []string{"r"}, slog.Default())

	err := c.validatePRRequestContent(context.Background(), PRRequest{Repo: "o/r", Base: "testing", Head: "fix"})
	if _, policy := prBaseDriftReason(err); !policy {
		t.Fatalf("want base-drift rejection to take precedence over the file-scan cap, got: %v", err)
	}
}

func TestValidatePRRequestContentUsesExplicitBase(t *testing.T) {
	var comparePath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		comparePath = r.URL.Path
		_, _ = io.WriteString(w, `{"files":[]}`)
	}))
	defer srv.Close()
	c := NewClientForTest(srv.URL, "o", []string{"r"}, slog.Default())

	err := c.validatePRRequestContent(context.Background(), PRRequest{Repo: "o/r", Base: "release", Head: "fix"})
	if err != nil {
		t.Fatal(err)
	}
	if comparePath != "/repos/o/r/compare/release...fix" {
		t.Fatalf("compare path = %q", comparePath)
	}
}

func TestValidatePRRequestContentPagesCompareFiles(t *testing.T) {
	leak := "@@ -0,0 +1,1 @@\n+" + "Filed" + " by x agent (acmm 1)\n"
	var pages []string
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Query().Get("page")
		pages = append(pages, page)
		if r.URL.Query().Get("per_page") != "300" {
			t.Errorf("per_page = %q", r.URL.Query().Get("per_page"))
		}
		n, patchAt := 300, -1
		if page == "2" {
			n, patchAt = 5, 4
		} else {
			w.Header().Set("Link", "<"+srv.URL+"/repos/o/r/compare/testing...fix?per_page=300&page=2>; rel=\"next\"")
		}
		files := make([]map[string]string, n)
		for i := range files {
			files[i] = map[string]string{"filename": "f", "patch": ""}
			if i == patchAt {
				files[i]["filename"] = "late.md"
				files[i]["patch"] = leak
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"files": files})
	}))
	defer srv.Close()
	c := NewClientForTest(srv.URL, "o", []string{"r"}, slog.Default())

	err := c.validatePRRequestContent(context.Background(), PRRequest{Repo: "o/r", Base: "testing", Head: "fix"})
	if _, ok := prContentMetadataReason(err); !ok {
		t.Fatalf("want metadata rejection from page 2 file, got: %v", err)
	}
	if len(pages) != 2 {
		t.Fatalf("pages requested = %v, want exactly 2", pages)
	}
}

func TestValidatePRRequestContentExactlyFullPageWithoutNextPasses(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		files := make([]map[string]string, githubCompareFileLimit)
		for i := range files {
			files[i] = map[string]string{"filename": "f", "patch": ""}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"files": files})
	}))
	defer srv.Close()
	c := NewClientForTest(srv.URL, "o", []string{"r"}, slog.Default())

	if err := c.validatePRRequestContent(context.Background(), PRRequest{Repo: "o/r", Base: "testing", Head: "fix"}); err != nil {
		t.Fatalf("300 files must not be an error: %v", err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
}

// TestPRRequestWatcherRejectsMissingBase covers hivecommons/hive#19211: a
// request whose base branch does not exist 404s on compare although the head
// exists. That is permanent, so it must be rejected once instead of retried
// with an unclassified WARN on every backoff.
func TestPRRequestWatcherRejectsMissingBase(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r":
			_, _ = io.WriteString(w, `{"name":"r"}`)
		case "/repos/o/r/git/ref/heads/quality/fix":
			_, _ = io.WriteString(w, `{"ref":"refs/heads/quality/fix"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
	}))
	defer srv.Close()

	c := NewClientForTest(srv.URL, "o", []string{"r"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	c.prAuthz = func(string, int) error { return nil }
	dir := t.TempDir()
	old := prRequestDirForTest
	prRequestDirForTest = dir
	defer func() { prRequestDirForTest = old }()

	reqPath, err := WritePRRequest(dir, PRRequest{
		Repo: "o/r", Head: "quality/fix", Base: "main", Title: "fix: small change", Body: "a real change", Agent: "quality",
	})
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessPRRequestsOnce(context.Background())

	if _, err := os.Stat(reqPath + ".rejected"); err != nil {
		t.Fatalf("missing-base request was not quarantined as .rejected: %v", err)
	}
	result, err := os.ReadFile(strings.TrimSuffix(reqPath, ".json") + ".result.json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(result), `base branch \"main\" does not exist`) {
		t.Errorf("result %q does not name the missing base", result)
	}
}
