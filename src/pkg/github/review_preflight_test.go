package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReviewPreflightReadsFailClosedWithoutAClient(t *testing.T) {
	ctx := context.Background()
	var nilClient *Client
	if _, ok := nilClient.ReviewPreflightFile(ctx, "o/r", "abc", "README.md"); ok {
		t.Fatal("a nil client cannot read a file")
	}
	if _, ok := (&Client{}).ReviewPreflightFile(ctx, "o/r", "", "README.md"); ok {
		t.Fatal("no ref means no read")
	}
	if _, ok := nilClient.ReviewPreflightTree(ctx, "o/r", "abc"); ok {
		t.Fatal("a nil client cannot list a tree")
	}
}

// The dependency preflight sees every changed file of a mixed PR, including
// manifests under an ignore_paths glob: an ignored go.mod would otherwise
// reach merge with no vulnerability or release-age check at all (#22244).
// Rule-document discovery (the tree read) still skips ignored paths.
func TestReviewPreflightFilesKeepIgnoredPaths(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/pulls/7/files") {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`[{"filename":"pkg/a.go","patch":"@@ -1 +1 @@\n+x\n"},
{"filename":"apps/sandbox/go.mod","patch":"@@ -1 +1 @@\n+module example.com/sandbox\n"}]`))
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	c.SetRepoPathIgnored(func(repo, path string) bool { return strings.HasPrefix(path, "apps/sandbox/") })

	files, known := c.ReviewPreflightFiles(context.Background(), "o/r", 7)
	if !known {
		t.Fatal("files were reported unknown")
	}
	var paths []string
	for _, f := range files {
		paths = append(paths, f.Path)
	}
	if strings.Join(paths, ",") != "pkg/a.go,apps/sandbox/go.mod" {
		t.Fatalf("paths = %v, want the ignored manifest kept", paths)
	}
}
