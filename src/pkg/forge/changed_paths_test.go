package forge

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// The changed-paths seam is optional (hivecommons/hive#28897): without a
// client it is absent (nil), and with one it lists the files the pull request
// changed, the old side of a rename included.
func TestGitHubChangedPathsReader(t *testing.T) {
	if got := NewGitHubChangedPathsReader(nil); got != nil {
		t.Fatalf("reader without a client = %v, want nil", got)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/api/v3")
		if path != "/repos/o/r/pulls/7/files" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"filename": "b.go", "previous_filename": ".gitlab-ci.yml", "status": "renamed"},
			{"filename": "c.go"},
		})
	}))
	t.Cleanup(srv.Close)
	reader := NewGitHubChangedPathsReader(github.NewClient("t", "o", []string{"r"}, slog.Default(), srv.URL))
	paths, err := reader.ChangedPaths(context.Background(), "o/r", 7)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(paths, " ") != "b.go .gitlab-ci.yml c.go" {
		t.Errorf("paths = %v, want both names of the renamed file and the plain one", paths)
	}
}
