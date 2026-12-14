package github

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// hivecommons/hive#23644: on renovate's base-image bump the reviewer's only
// finding was "Low, non-blocking: two notes still say fedora:44 ... make the
// fix on main". The aggregation now lets the PR through, but the note itself
// must become a follow-up item the hive can work, not die on a branch the
// bot rewrites.
func TestReviewBacklogFilesNonBlockingNoteOnDependencyBotPR(t *testing.T) {
	for _, tc := range []struct {
		name, author, headRef, severity, blockAt string
		want                                     int
	}{
		{name: "renovate low note is filed", author: "renovate[bot]", headRef: "renovate/fedora-45", severity: "low", want: 1},
		{name: "renovate branch under another account", author: "some-app[bot]", headRef: "renovate/fedora-45", severity: "low", want: 1},
		{name: "dependabot low note is filed", author: "dependabot[bot]", headRef: "dependabot/docker/fedora-45", severity: "low", want: 1},
		{name: "contributor PR keeps the note on the PR", author: "alice", headRef: "fix-notes", severity: "low"},
		{name: "medium finding is not a note", author: "renovate[bot]", headRef: "renovate/fedora-45", severity: "medium"},
		{name: "block_at P3 makes low blocking", author: "renovate[bot]", headRef: "renovate/fedora-45", severity: "low", blockAt: "P3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withReviewBacklogState(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/repos/o/r/issues/5/comments":
					fmt.Fprint(w, `{"id":1}`)
				case "/repos/o/r/pulls/5":
					fmt.Fprintf(w, `{"base":{"ref":"main"},"head":{"ref":%q},"user":{"login":%q}}`, tc.headRef, tc.author)
				case "/repos/o/r/contents/docs/notes.md":
					fmt.Fprint(w, `{"type":"file","path":"docs/notes.md"}`)
				case "/repos/o/r/pulls/5/files":
					fmt.Fprint(w, `[{"filename":"Containerfile"}]`)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			sink := &fakeBacklogSink{dest: config.ReviewBacklogLinear}
			c := reviewTestClient(t, srv.URL)
			c.appBotLogin = "hive-app[bot]"
			c.SetReviewBacklog(func() (bool, int) { return true, 3 })
			// Default min_severity (P2) and no block_at unless the case
			// sets one: a low note would otherwise go nowhere.
			c.SetReviewBacklogRouting(func() ReviewBacklogRouting {
				return ReviewBacklogRouting{
					Severity: config.ReviewSeverityConfig{BlockAt: tc.blockAt},
					Backlog:  config.ReviewBacklogConfig{Destination: config.ReviewBacklogLinear},
					Sink:     sink,
				}
			})
			report := routingReport(t, 5, "abc", nit("two notes still say fedora:44", tc.severity, "docs/notes.md", 12, "Renovate overwrites this branch on each run, so make the fix on main."))
			if err := c.fileOutOfScopeReviewBacklog(context.Background(), ReviewRequest{Repo: "o/r", Number: 5, Agent: "reviewer", Report: report}, time.Now()); err != nil {
				t.Fatal(err)
			}
			if len(sink.created) != tc.want {
				t.Fatalf("created %d items, want %d: %+v", len(sink.created), tc.want, sink.created)
			}
			for _, item := range sink.created {
				if strings.Contains(strings.Join(item.Labels, ","), BlockedLabel) {
					t.Fatalf("note in a file the PR does not touch was parked on the PR: labels %v", item.Labels)
				}
				if !strings.Contains(item.Body, "dependency bot's PR") {
					t.Fatalf("item body does not say why it was filed: %q", item.Body)
				}
			}
		})
	}
}
