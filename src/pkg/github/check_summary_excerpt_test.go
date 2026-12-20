package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The DCO app reports why it failed only in the check run's summary and
// leaves no annotations. The excerpt must carry that reason
// (hivecommons/hive#25690); a check with annotations keeps using them and
// costs no extra request.
func TestFetchFailureExcerpt_SummaryWhenNoAnnotations(t *testing.T) {
	const summary = "There is one commit incorrectly signed off.\n\n---\n\n### Preferred method\n\n```\ngit commit -s\n```\n\n### Summary\n\n" +
		"Commit sha: [7774b7b](https://github.com/o/r/pull/1/commits/7774b7b), Author: Jane D, Committer: scanner-2; " +
		"Can not find \"Jane D <jd@example.com>\", in [\"janed <jd@example.com>\"]."
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/o/r/check-runs/201/annotations", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode([]map[string]any{})
	})
	mux.HandleFunc("/repos/o/r/check-runs/201", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"id": 201, "name": "DCO", "output": map[string]any{"title": "DCO", "summary": summary}})
	})
	mux.HandleFunc("/repos/o/r/check-runs/202/annotations", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode([]map[string]any{{"annotation_level": "failure", "message": "undefined: Foo"}})
	})
	mux.HandleFunc("/repos/o/r/check-runs/202", func(w http.ResponseWriter, r *http.Request) {
		t.Error("read the summary of a check run that has annotations")
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	c := newTestClient(t, server, "o", []string{"o/r"})
	got := c.fetchFailureExcerpt(context.Background(), "o", "r", []int64{201, 202}, []string{"DCO", "build"})
	want := "DCO: Commit sha: 7774b7b, Author: Jane D, Committer: scanner-2; Can not find \"Jane D <jd@example.com>\", in [\"janed <jd@example.com>\"].\nbuild: undefined: Foo"
	if got != want {
		t.Fatalf("excerpt = %q, want %q", got, want)
	}
}
