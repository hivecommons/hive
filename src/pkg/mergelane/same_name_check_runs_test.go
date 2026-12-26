package mergelane

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ghub "github.com/hivecommons/hive/pkg/github"
)

// Two workflows can report the same required check on one head. GitHub blocks
// the merge until both runs have finished, so a run that is still going must
// not be hidden by one that already passed: the lane read the required set as
// passed, saw GitHub say "blocked", and threw a healthy front out.
func TestRESTGitHubCheckRunsKeepsAnUnfinishedRunOfTheSameName(t *testing.T) {
	const name = "Shell tests and coverage"
	passed := map[string]any{"id": 160334867210, "name": name, "status": "completed", "conclusion": "success"}
	running := map[string]any{"id": 160334866363, "name": name, "status": "in_progress"}
	queued := map[string]any{"id": 160334866363, "name": name, "status": "queued"}
	failed := map[string]any{"id": 160334867210, "name": name, "status": "completed", "conclusion": "failure"}
	cases := []struct {
		head string
		runs []map[string]any
		want CheckRun
	}{
		{"passed-then-running", []map[string]any{passed, running}, CheckRun{Status: "in_progress"}},
		{"passed-then-queued", []map[string]any{passed, queued}, CheckRun{Status: "queued"}},
		{"running-then-passed", []map[string]any{running, passed}, CheckRun{Status: "in_progress"}},
		{"passed-then-passed", []map[string]any{passed, passed}, CheckRun{Status: "completed", Conclusion: "success"}},
		{"failed-then-running", []map[string]any{failed, running}, CheckRun{Status: "completed", Conclusion: "failure"}},
	}
	byHead := map[string][]map[string]any{}
	for _, tc := range cases {
		byHead[tc.head] = tc.runs
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/api/v3"), "/repos/acme/widgets/commits/")
		head, what, _ := strings.Cut(path, "/")
		if what == "check-runs" {
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(byHead[head]), "check_runs": byHead[head]})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"state": "pending", "statuses": []any{}})
	}))
	defer api.Close()
	client := ghub.NewClient("token", "acme", []string{"widgets"}, nil, api.URL)
	g := &RESTGitHub{Client: func() *ghub.Client { return client }}
	for _, tc := range cases {
		got, err := g.CheckRuns(context.Background(), testRepo, tc.head)
		if err != nil {
			t.Fatalf("%s: CheckRuns: %v", tc.head, err)
		}
		if got[name] != tc.want {
			t.Errorf("%s: check = %+v, want %+v", tc.head, got[name], tc.want)
		}
	}
}
