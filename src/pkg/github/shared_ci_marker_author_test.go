package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"testing"
)

// A shared-CI marker names a wait reason that silences the stall fallback's
// needs-human escalation (hivecommons/hive#27868), so only the hive's own
// comments may set it.
func TestEnrichCIStatus_SharedCIIncidentOnlyFromHiveComments(t *testing.T) {
	const marker = "<!-- hive-shared-ci-500 -->"
	authors := map[int]string{1: "hivecommons-hive[bot]", 2: "mallory"}
	commentsRE := regexp.MustCompile(`^/repos/org/repo/issues/(\d+)/comments$`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if m := commentsRE.FindStringSubmatch(r.URL.Path); m != nil {
			n, _ := strconv.Atoi(m[1])
			_ = json.NewEncoder(w).Encode([]map[string]any{{"body": marker, "user": map[string]any{"login": authors[n]}}})
			return
		}
		if r.URL.Path == "/repos/org/repo/issues/500" {
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 500, "state": "open"})
			return
		}
		if regexp.MustCompile(`/commits/[^/]+/check-runs$`).MatchString(r.URL.Path) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count": 1,
				"check_runs":  []map[string]any{{"id": 1, "name": "build", "status": "completed", "conclusion": "failure"}},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv, "org", []string{"repo"})
	c.SetAppBotLogin("hivecommons-hive[bot]")
	prs := []PullRequest{
		{Repo: "org/repo", Number: 1, HeadSHA: "a1"},
		{Repo: "org/repo", Number: 2, HeadSHA: "a2"},
	}
	c.EnrichCIStatus(context.Background(), prs)

	if got := prs[0].SharedCIIncident; got != 500 {
		t.Errorf("the hive's own shared-CI marker: SharedCIIncident = %d, want 500", got)
	}
	if got := prs[1].SharedCIIncident; got != 0 {
		t.Errorf("a shared-CI marker from someone outside the hive: SharedCIIncident = %d, want 0", got)
	}
}
