package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

// A rename out of .github/workflows/ still needs the Workflows permission to
// push, so the review planner's changed paths carry a renamed file's old path
// as well as its new one.
func TestReviewPRChangedFilesIncludesRenamedFromPath(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/acme/widget/pulls/7/files", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"filename": "README.md", "status": "modified"},
			{"filename": "disabled/build.yml", "previous_filename": ".github/workflows/build.yml", "status": "renamed"},
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})

	paths, known := c.ReviewPRChangedFiles(context.Background(), "acme/widget", 7)
	want := []string{"README.md", "disabled/build.yml", ".github/workflows/build.yml"}
	if !known || !reflect.DeepEqual(paths, want) {
		t.Fatalf("ReviewPRChangedFiles = %v (known %v), want %v", paths, known, want)
	}
}
