package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

// The newest blocked-on comment decides what a remainder blocker waits on. An
// older comment naming several blockers must not count once a newer one waits
// on an artifact instead (hivecommons/hive#27505).
func TestRemainderBlockerWaitsOnReadsTheNewestMarker(t *testing.T) {
	const fullRepo = "hivecommons/hive"
	several := blockedOnIssueMarker(fullRepo, 872) + "\n" + blockedOnIssueMarker(fullRepo, 999)
	for _, tc := range []struct {
		name     string
		comments []string
		want     bool
	}{
		{"several blockers, one of them this issue", []string{several}, true},
		{"a newer artifact wait replaced them", []string{several, "<!-- hive:blocked-on artifact=report.json -->"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repos/hivecommons/hive/issues/224/comments" {
					http.NotFound(w, r)
					return
				}
				out := make([]map[string]any, 0, len(tc.comments))
				for i, body := range tc.comments {
					out = append(out, map[string]any{"id": i + 1, "body": body})
				}
				_ = json.NewEncoder(w).Encode(out)
			}))
			defer server.Close()
			c := newTestClient(t, server, "hivecommons", []string{"hive"})
			blocker := &gh.Issue{Number: gh.Ptr(224), Labels: []*gh.Label{{Name: gh.Ptr(BlockedLabel)}}}
			got, err := c.remainderBlockerWaitsOn(context.Background(), "hivecommons", "hive", blocker, fullRepo, 872)
			if err != nil {
				t.Fatalf("remainderBlockerWaitsOn: %v", err)
			}
			if got != tc.want {
				t.Errorf("waits on the issue = %v, want %v", got, tc.want)
			}
		})
	}
}
