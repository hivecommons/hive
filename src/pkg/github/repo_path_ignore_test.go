package github

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func ignoreTestClient(t *testing.T, serverURL string, ignored func(repo, path string) bool) *Client {
	t.Helper()
	c := NewClientForTest(serverURL, "acme", []string{"flux"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if ignored != nil {
		c.SetRepoPathIgnored(ignored)
	}
	return c
}

// Default off: with no predicate installed nothing is ignored and no compare
// call is made.
func TestRepoPathIgnore_DefaultOff(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		http.Error(w, "must not be called", http.StatusInternalServerError)
	}))
	defer srv.Close()
	c := ignoreTestClient(t, srv.URL, nil)

	if c.RepoPathIgnored("acme/flux", "apps/sandbox/x.yaml") {
		t.Fatal("nothing should be ignored without a predicate")
	}
	if c.AllRepoPathsIgnored("acme/flux", []string{"a/b"}) {
		t.Fatal("AllRepoPathsIgnored must be false without a predicate")
	}
	if reason := c.PRPathIgnoreRefusal(context.Background(), "acme/flux", "main", "feat/x"); reason != "" {
		t.Fatalf("refusal without a predicate: %q", reason)
	}
	if calls != 0 {
		t.Fatalf("default-off path made %d API calls", calls)
	}
	var nilClient *Client
	if nilClient.RepoPathIgnored("acme/flux", "a/b") || nilClient.AllRepoPathsIgnored("acme/flux", []string{"a/b"}) {
		t.Fatal("nil client must ignore nothing")
	}
}

func TestRepoPathIgnore_AllOrNothing(t *testing.T) {
	c := ignoreTestClient(t, "http://127.0.0.1:1", func(repo, path string) bool {
		return strings.HasPrefix(path, "apps/sandbox/")
	})
	cases := []struct {
		name  string
		paths []string
		want  bool
	}{
		{"empty", nil, false},
		{"all ignored", []string{"apps/sandbox/a.yaml", "apps/sandbox/b.yaml"}, true},
		{"one in scope", []string{"apps/sandbox/a.yaml", "apps/business/main.go"}, false},
		{"none ignored", []string{"apps/business/main.go"}, false},
		{"blank entries do not count", []string{"", "apps/sandbox/a.yaml"}, true},
	}
	for _, tc := range cases {
		if got := c.AllRepoPathsIgnored("acme/flux", tc.paths); got != tc.want {
			t.Errorf("%s: AllRepoPathsIgnored = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A finding whose only evidence is out-of-scope paths is not filed, and the
// suppression costs no API call.
func TestCreateIssueSuppressesAllIgnoredFinding(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		http.Error(w, "must not be called", http.StatusInternalServerError)
	}))
	defer srv.Close()
	c := ignoreTestClient(t, srv.URL, func(repo, path string) bool {
		return strings.HasPrefix(path, "apps/sandbox/")
	})

	_, err := c.CreateIssue(context.Background(), CreateIssueRequest{
		Repo:   "acme/flux",
		Title:  "[scanner] Broken sandbox manifest",
		Body:   "apps/sandbox/manifest.yaml:12 has an invalid field",
		Origin: "scanner",
	})
	if err == nil || !strings.Contains(err.Error(), "out of scope") {
		t.Fatalf("all-ignored finding was not suppressed: %v", err)
	}
	if calls != 0 {
		t.Fatalf("suppression made %d API calls", calls)
	}
}

// A configured pattern removes the file from the tree a lane reads for rule
// documents, while protected metadata stays.
func TestReviewPreflightTreeSkipsIgnoredPaths(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/git/trees/") {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sha": "abc",
			"tree": []map[string]any{
				{"path": "apps/sandbox/manifest.yaml", "type": "blob", "size": 10},
				{"path": "apps/business/main.go", "type": "blob", "size": 10},
				{"path": ".github/workflows/ci.yml", "type": "blob", "size": 10},
			},
		})
	}))
	defer srv.Close()
	c := ignoreTestClient(t, srv.URL, func(repo, path string) bool {
		return strings.HasPrefix(path, "apps/sandbox/")
	})
	entries, known := c.ReviewPreflightTree(context.Background(), "acme/flux", "main")
	if !known {
		t.Fatal("tree was reported unknown")
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Path)
	}
	want := "apps/business/main.go,.github/workflows/ci.yml"
	if strings.Join(got, ",") != want {
		t.Fatalf("entries = %v, want %s", got, want)
	}
}

func compareMux(files []string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/compare/") {
			http.NotFound(w, r)
			return
		}
		out := map[string]any{"status": "ahead"}
		wire := make([]map[string]any, 0, len(files))
		for _, f := range files {
			wire = append(wire, map[string]any{"filename": f, "status": "modified"})
		}
		out["files"] = wire
		_ = json.NewEncoder(w).Encode(out)
	})
}

func TestPRPathIgnoreRefusal(t *testing.T) {
	all := func(repo, path string) bool { return true }

	t.Run("every changed path ignored", func(t *testing.T) {
		srv := httptest.NewServer(compareMux([]string{"apps/sandbox/a.yaml", "apps/sandbox/b.yaml"}))
		defer srv.Close()
		c := ignoreTestClient(t, srv.URL, all)
		reason := c.PRPathIgnoreRefusal(context.Background(), "acme/flux", "main", "feat/x")
		if !strings.Contains(reason, "ignore_paths") || !strings.Contains(reason, "apps/sandbox/a.yaml") {
			t.Fatalf("refusal = %q", reason)
		}
	})

	t.Run("a mixed diff is allowed", func(t *testing.T) {
		srv := httptest.NewServer(compareMux([]string{"apps/sandbox/a.yaml", "apps/business/main.go"}))
		defer srv.Close()
		c := ignoreTestClient(t, srv.URL, func(repo, path string) bool {
			return strings.HasPrefix(path, "apps/sandbox/")
		})
		if reason := c.PRPathIgnoreRefusal(context.Background(), "acme/flux", "main", "feat/x"); reason != "" {
			t.Fatalf("mixed diff refused: %q", reason)
		}
	})

	t.Run("an unreadable diff is not a refusal", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "boom", http.StatusInternalServerError)
		}))
		defer srv.Close()
		c := ignoreTestClient(t, srv.URL, all)
		if reason := c.PRPathIgnoreRefusal(context.Background(), "acme/flux", "main", "feat/x"); reason != "" {
			t.Fatalf("error was treated as a refusal: %q", reason)
		}
	})
}
