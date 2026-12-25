package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// Every review-backlog title of one perspective has the same canonical
// subject, so the open-issue scan must ask the fold rule about each of those
// issues. It used to keep only the oldest one: when that was an unrelated
// finding, a reworded copy of a newer open issue was filed a second time
// (hivecommons/hive#26831).
//
// Issue 41 is the real twin and 45 a newer copy of it; both cite README.md:118.
// Issue 30 is older than both and unrelated. 41 and 45 are already covered by
// a pull request, so no other fold path may pick them.
func TestReviewBacklogFoldsIntoTwinBehindOlderUnrelatedItem(t *testing.T) {
	withReviewBacklogState(t)
	covered := []map[string]any{{"name": CoveredByPRLabel}}
	open := []map[string]any{
		{
			"number": 45, "state": "open", "html_url": "https://github.example/o/r/issues/45",
			"title":  "[reviewer] Review backlog (correctness): front page has an old installer sentence",
			"body":   "Perspective: correctness\nEvidence: `README.md:118`\n\nSee also build/iso.sh:4.",
			"labels": covered, "user": map[string]any{"login": testBot},
		},
		{
			"number": 41, "state": "open", "html_url": "https://github.example/o/r/issues/41",
			"title":  "[reviewer] Review backlog (correctness): live session described as permissive",
			"body":   "Perspective: correctness\nEvidence: `README.md:118`\n\nSee also build/iso.sh:4.",
			"labels": covered, "user": map[string]any{"login": testBot},
		},
		{
			"number": 30, "state": "open", "html_url": "https://github.example/o/r/issues/30",
			"title": "[reviewer] Review backlog (correctness): backup guide names a removed command",
			"body":  "Perspective: correctness\nEvidence: `docs/backup.md:9`\n\nThe command is gone.",
			"user":  map[string]any{"login": testBot},
		},
	}
	raw, err := json.Marshal(open)
	if err != nil {
		t.Fatal(err)
	}
	comments := map[int][]string{}
	created := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues":
			if r.URL.Query().Get("state") != "open" {
				_, _ = io.WriteString(w, `[]`)
				return
			}
			_, _ = w.Write(raw)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/o/r/labels/"):
			_, _ = io.WriteString(w, `{"name":"x"}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels"):
			_, _ = io.WriteString(w, `[{"name":"nit"}]`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
			var n int
			_, _ = fmt.Sscanf(r.URL.Path, "/repos/o/r/issues/%d/comments", &n)
			var payload struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			comments[n] = append(comments[n], payload.Body)
			_, _ = io.WriteString(w, `{"id":1}`)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/issues":
			created++
			_, _ = io.WriteString(w, `{"number":99,"html_url":"https://github.example/o/r/issues/99"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"not found"}`)
		}
	}))
	defer srv.Close()
	c := reviewTestClient(t, srv.URL)
	c.appBotLogin = testBot
	c.SetReviewBacklogRouting(func() ReviewBacklogRouting {
		return ReviewBacklogRouting{
			Severity: config.ReviewSeverityConfig{BlockAt: "P2"},
			Backlog:  config.ReviewBacklogConfig{Destination: config.ReviewBacklogGitHubIssue, Labels: []string{"nit"}, MinSeverity: "P3"},
		}
	})
	finding := nit("installer security mode is out of date", "low", "README.md", 118, "The sentence no longer matches the image.")
	if err := c.fileOutOfScopeReviewBacklog(context.Background(), ReviewRequest{Repo: "o/r", Number: 5, Agent: "reviewer", Report: routingReport(t, 5, "abc", finding)}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if created != 0 || len(comments[41]) != 1 || len(comments[45]) != 0 || len(comments[30]) != 0 {
		t.Fatalf("created=%d, comments on #41=%d #45=%d #30=%d, want 0 created and one comment on #41, the oldest open issue about the same line",
			created, len(comments[41]), len(comments[45]), len(comments[30]))
	}
	if !strings.Contains(comments[41][0], "installer security mode is out of date") {
		t.Fatalf("the comment on #41 must carry the finding:\n%s", comments[41][0])
	}
}
