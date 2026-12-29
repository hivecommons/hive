package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestNewestSharedCIMarker(t *testing.T) {
	cases := []struct {
		name  string
		texts []string
		want  int
	}{
		{"none", []string{"", "plain comment", "<!-- hive-finding: abc -->"}, 0},
		{"earlier marker kept when later comments have none", []string{"<!-- hive-shared-ci-42 -->", "later"}, 42},
		{"newest comment wins", []string{"", "<!-- hive-shared-ci-10 -->", "x", "<!-- hive-shared-ci-12 -->"}, 12},
		{"last marker in one comment wins", []string{"<!-- hive-shared-ci-7 --> then <!-- hive-shared-ci-9 -->"}, 9},
		{"malformed markers ignored", []string{"<!-- hive-shared-ci-0 -->", "<!-- hive-shared-ci-#5 -->", "<!--hive-shared-ci-5-->"}, 0},
	}
	for _, tc := range cases {
		if got := newestSharedCIMarker(tc.texts); got != tc.want {
			t.Errorf("%s: newestSharedCIMarker = %d, want %d", tc.name, got, tc.want)
		}
	}
}

// sharedCIServer serves a red check run for every PR, each PR's comments from
// comments, and incident issues whose state comes from incidentState. It
// counts issue GETs per incident.
func sharedCIServer(t *testing.T, comments map[int][]string, incidentState map[int]string) (*httptest.Server, map[int]int, *sync.Mutex) {
	t.Helper()
	incidents := map[int]map[string]any{}
	for n, state := range incidentState {
		incidents[n] = map[string]any{"state": state}
	}
	return sharedCIServerIssues(t, comments, incidents)
}

// sharedCIServerIssues is sharedCIServer with each incident issue's full
// payload (state, closed_at, state_reason).
func sharedCIServerIssues(t *testing.T, comments map[int][]string, incidentIssues map[int]map[string]any) (*httptest.Server, map[int]int, *sync.Mutex) {
	t.Helper()
	commentsRE := regexp.MustCompile(`^/repos/org/repo/issues/(\d+)/comments$`)
	issueRE := regexp.MustCompile(`^/repos/org/repo/issues/(\d+)$`)
	var mu sync.Mutex
	issueGets := map[int]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if m := commentsRE.FindStringSubmatch(r.URL.Path); m != nil {
			n, _ := strconv.Atoi(m[1])
			out := []map[string]any{}
			for _, body := range comments[n] {
				out = append(out, map[string]any{"body": body})
			}
			_ = json.NewEncoder(w).Encode(out)
			return
		}
		if m := issueRE.FindStringSubmatch(r.URL.Path); m != nil {
			n, _ := strconv.Atoi(m[1])
			fields, ok := incidentIssues[n]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			mu.Lock()
			issueGets[n]++
			mu.Unlock()
			out := map[string]any{"number": n}
			for k, v := range fields {
				out[k] = v
			}
			_ = json.NewEncoder(w).Encode(out)
			return
		}
		if regexp.MustCompile(`/commits/[^/]+/check-runs$`).MatchString(r.URL.Path) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count": 1,
				"check_runs": []map[string]any{
					{"id": 1, "name": "build", "status": "completed", "conclusion": "failure"},
				},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return srv, issueGets, &mu
}

// A red PR whose newest shared-CI marker names a still-open incident is
// deferred; a closed incident, an older marker superseded by a newer one,
// or no marker at all leaves the PR in the repair lists (hivecommons/hive#10528).
func TestEnrichCIStatus_SharedCIIncidentOnlyWhileIncidentOpen(t *testing.T) {
	srv, issueGets, mu := sharedCIServer(t, map[int][]string{
		1: {"triage", "Deferred to #500.\n<!-- hive-shared-ci-500 -->"},
		2: {"Deferred to #600.\n<!-- hive-shared-ci-600 -->"},
		3: {"<!-- hive-shared-ci-500 -->", "Re-deferred to #600.\n<!-- hive-shared-ci-600 -->"},
		4: {"no marker"},
		5: {"<!-- hive-shared-ci-500 -->"},
	}, map[int]string{500: "open", 600: "closed"})

	c := newTestClient(t, srv, "org", []string{"repo"})
	prs := []PullRequest{
		{Repo: "org/repo", Number: 1, HeadSHA: "a1"},
		{Repo: "org/repo", Number: 2, HeadSHA: "a2"},
		{Repo: "org/repo", Number: 3, HeadSHA: "a3"},
		{Repo: "org/repo", Number: 4, HeadSHA: "a4"},
		{Repo: "org/repo", Number: 5, HeadSHA: "a5"},
	}
	c.EnrichCIStatus(context.Background(), prs)

	want := map[int]int{1: 500, 2: 0, 3: 0, 4: 0, 5: 500}
	for _, pr := range prs {
		if pr.CIStatus != "failure" {
			t.Fatalf("PR %d CIStatus = %q, want failure (fixture serves a red check)", pr.Number, pr.CIStatus)
		}
		if pr.SharedCIIncident != want[pr.Number] {
			t.Errorf("PR %d SharedCIIncident = %d, want %d", pr.Number, pr.SharedCIIncident, want[pr.Number])
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if issueGets[500] != 1 || issueGets[600] != 1 {
		t.Errorf("incident state must be fetched once per incident per pass, got %v", issueGets)
	}
}

// An incident closed as completed moments ago keeps its PRs deferred until
// the rerun sweep has re-run them (its rerun marker): until then the head is
// red only because the failed jobs have not run again on the repaired base,
// and handing it back to its author then posted a "will not merge until the
// head changes" nudge (hivecommons/hive#17003). An old close, a not-planned
// close (no re-run comes) or a re-run already stamped releases the PR.
func TestEnrichCIStatus_SharedCIIncidentHeldUntilRerunAfterClose(t *testing.T) {
	recent := time.Now().Add(-5 * time.Minute).UTC().Format(time.RFC3339)
	old := time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	srv, issueGets, mu := sharedCIServerIssues(t, map[int][]string{
		1: {"<!-- hive-shared-ci-700 -->"},
		2: {"<!-- hive-shared-ci-700 -->", "Re-ran the failed jobs.\n<!-- hive-shared-ci-rerun-700 -->"},
		3: {"<!-- hive-shared-ci-701 -->"},
		4: {"<!-- hive-shared-ci-702 -->"},
		5: {"<!-- hive-shared-ci-700 -->", "<!-- hive-shared-ci-rerun-650 -->"},
	}, map[int]map[string]any{
		700: {"state": "closed", "state_reason": "completed", "closed_at": recent},
		701: {"state": "closed", "state_reason": "completed", "closed_at": old},
		702: {"state": "closed", "state_reason": "not_planned", "closed_at": recent},
	})
	c := newTestClient(t, srv, "org", []string{"repo"})
	prs := []PullRequest{
		{Repo: "org/repo", Number: 1, HeadSHA: "a1"},
		{Repo: "org/repo", Number: 2, HeadSHA: "a2"},
		{Repo: "org/repo", Number: 3, HeadSHA: "a3"},
		{Repo: "org/repo", Number: 4, HeadSHA: "a4"},
		{Repo: "org/repo", Number: 5, HeadSHA: "a5"},
	}
	c.EnrichCIStatus(context.Background(), prs)
	want := map[int]int{1: 700, 2: 0, 3: 0, 4: 0, 5: 700}
	for _, pr := range prs {
		if pr.SharedCIIncident != want[pr.Number] {
			t.Errorf("PR %d SharedCIIncident = %d, want %d", pr.Number, pr.SharedCIIncident, want[pr.Number])
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if issueGets[700] != 1 {
		t.Errorf("incident 700 fetched %d times in one pass, want 1", issueGets[700])
	}
}

// A lookup failure must never hide a PR: an unknown incident (404) leaves
// it listed.
func TestEnrichCIStatus_SharedCIIncidentLookupFailureKeepsPRListed(t *testing.T) {
	srv, _, _ := sharedCIServer(t, map[int][]string{
		1: {"<!-- hive-shared-ci-777 -->"},
	}, map[int]string{})
	c := newTestClient(t, srv, "org", []string{"repo"})
	prs := []PullRequest{{Repo: "org/repo", Number: 1, HeadSHA: "a1"}}
	c.EnrichCIStatus(context.Background(), prs)
	if prs[0].SharedCIIncident != 0 {
		t.Errorf("SharedCIIncident = %d, want 0 when the incident state cannot be read", prs[0].SharedCIIncident)
	}
}

// Green PRs are never looked up: the marker only matters for a red PR.
func TestEnrichCIStatus_GreenPRSkipsSharedCILookup(t *testing.T) {
	var commentCalls int
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case regexp.MustCompile(`/check-runs$`).MatchString(r.URL.Path):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count": 1,
				"check_runs":  []map[string]any{{"name": "build", "status": "completed", "conclusion": "success"}},
			})
		case regexp.MustCompile(`/comments$`).MatchString(r.URL.Path):
			mu.Lock()
			commentCalls++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode([]map[string]any{{"body": "<!-- hive-shared-ci-1 -->"}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv, "org", []string{"repo"})
	prs := []PullRequest{{Repo: "org/repo", Number: 1, HeadSHA: "a1"}}
	c.EnrichCIStatus(context.Background(), prs)
	mu.Lock()
	defer mu.Unlock()
	if commentCalls != 0 || prs[0].SharedCIIncident != 0 {
		t.Errorf("green PR: comment calls = %d, SharedCIIncident = %d; want 0, 0", commentCalls, prs[0].SharedCIIncident)
	}
}

// The rerun sweep re-runs a PR for an open incident only after the
// incident's check passed on the base again, so its rerun marker lifts the
// deferral while the tracker stays open: a red that survives the re-run is
// the PR's own. A PR not yet re-run stays deferred.
func TestEnrichCIStatus_SharedCIRerunMarkerLiftsOpenIncident(t *testing.T) {
	srv, _, _ := sharedCIServer(t, map[int][]string{
		1: {"<!-- hive-shared-ci-1336 -->", "<!-- hive-shared-ci-rerun-1336 -->\n<!-- hive-shared-ci-lifted-1336 -->"},
		2: {"<!-- hive-shared-ci-1336 -->"},
	}, map[int]string{1336: "open"})
	c := newTestClient(t, srv, "org", []string{"repo"})
	prs := []PullRequest{{Repo: "org/repo", Number: 1, HeadSHA: "a1"}, {Repo: "org/repo", Number: 2, HeadSHA: "a2"}}
	c.EnrichCIStatus(context.Background(), prs)
	if prs[0].SharedCIIncident != 0 || prs[1].SharedCIIncident != 1336 {
		t.Fatalf("SharedCIIncident = %d, %d; want 0 (re-run after recovery) and 1336 (still deferred)", prs[0].SharedCIIncident, prs[1].SharedCIIncident)
	}
}

// sharedCITrackerServer serves each head's failing checks from checks (head
// SHA to check names, all failing), each PR's comments from comments and the
// tracker issues from issues, counting issue GETs per number.
func sharedCITrackerServer(t *testing.T, checks map[string][]string, comments map[int][]string, issues map[int]map[string]any) (*httptest.Server, map[int]int, *sync.Mutex) {
	t.Helper()
	commentsRE := regexp.MustCompile(`^/repos/org/repo/issues/(\d+)/comments$`)
	issueRE := regexp.MustCompile(`^/repos/org/repo/issues/(\d+)$`)
	checksRE := regexp.MustCompile(`^/repos/org/repo/commits/([^/]+)/check-runs$`)
	var mu sync.Mutex
	issueGets := map[int]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if m := checksRE.FindStringSubmatch(r.URL.Path); m != nil {
			runs := []map[string]any{}
			for i, name := range checks[m[1]] {
				runs = append(runs, map[string]any{"id": 100 + i, "name": name, "status": "completed", "conclusion": "failure"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs})
			return
		}
		if m := commentsRE.FindStringSubmatch(r.URL.Path); m != nil {
			n, _ := strconv.Atoi(m[1])
			out := []map[string]any{}
			for _, body := range comments[n] {
				out = append(out, map[string]any{"body": body})
			}
			_ = json.NewEncoder(w).Encode(out)
			return
		}
		if m := issueRE.FindStringSubmatch(r.URL.Path); m != nil {
			n, _ := strconv.Atoi(m[1])
			fields, ok := issues[n]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			mu.Lock()
			issueGets[n]++
			mu.Unlock()
			out := map[string]any{"number": n}
			for k, v := range fields {
				out[k] = v
			}
			_ = json.NewEncoder(w).Encode(out)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return srv, issueGets, &mu
}

// A red PR with no marker is held on the open [shared-ci] tracker the issue
// sweep owns and lists it on, when every check failing on its head is that
// tracker's check (hivecommons/hive#27772): the tracker is the one fix task,
// so its PRs stay out of the repair lists without an agent having stamped a
// marker. A PR with a red check of its own, one the tracker does not list,
// one that closes the tracker (the fix itself), one whose failed jobs were
// already re-run and one whose tracker closed is listed as before.
func TestEnrichCIStatus_SharedCITrackerHoldsListedPRWithoutMarker(t *testing.T) {
	recent := time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	srv, issueGets, mu := sharedCITrackerServer(t,
		map[string][]string{
			"a1": {"build"},
			"a2": {"build", "lint"},
			"a3": {"build"},
			"a4": {"build"},
			"a5": {"build"},
			"a6": {"lint"},
		},
		map[int][]string{5: {"Re-ran the failed jobs.\n<!-- hive-shared-ci-rerun-800 -->"}},
		map[int]map[string]any{
			800: {"state": "open"},
			801: {"state": "closed", "state_reason": "completed", "closed_at": recent},
		})
	c := newTestClient(t, srv, "org", []string{"repo"})
	c.sharedCITrackersMu.Lock()
	// The tracker memory is keyed by the sweep's redMainRepoKey form, while
	// enumeration stamps pr.Repo with the bare configured repo name on a
	// same-org hive (config strips the org prefix from project.repos): the
	// PRs below carry the bare form, as production reads them.
	c.sharedCITrackers = []sharedCIOwnedTracker{
		{repo: "org/repo", check: "build", issue: 800, prs: map[int]bool{1: true, 2: true, 4: true, 5: true}},
		{repo: "org/repo", check: "lint", issue: 801, prs: map[int]bool{6: true}},
	}
	c.sharedCITrackersMu.Unlock()
	prs := []PullRequest{
		{Repo: "repo", Number: 1, HeadSHA: "a1"},
		{Repo: "repo", Number: 2, HeadSHA: "a2"},
		{Repo: "repo", Number: 3, HeadSHA: "a3"},
		{Repo: "repo", Number: 4, HeadSHA: "a4", ReferencedIssues: []PRLinkedIssue{{Number: 800, Repo: "repo", Via: PRLinkViaFixes}}},
		{Repo: "repo", Number: 5, HeadSHA: "a5"},
		{Repo: "repo", Number: 6, HeadSHA: "a6"},
	}
	c.EnrichCIStatus(context.Background(), prs)
	want := map[int]int{1: 800, 2: 0, 3: 0, 4: 0, 5: 0, 6: 0}
	for _, pr := range prs {
		if pr.CIStatus != "failure" {
			t.Fatalf("PR %d CIStatus = %q, want failure (fixture serves red checks)", pr.Number, pr.CIStatus)
		}
		if pr.SharedCIIncident != want[pr.Number] {
			t.Errorf("PR %d SharedCIIncident = %d, want %d", pr.Number, pr.SharedCIIncident, want[pr.Number])
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if issueGets[800] != 1 || issueGets[801] != 1 {
		t.Errorf("tracker state must be fetched once per tracker per pass, got %v", issueGets)
	}
}

// A PR that only mentions the tracker (Refs #N) does not close it, so the
// hold stands; a closing keyword (GitHub's closing reference or the body's
// own) releases the fix PR to the repair lists. The PR carries the bare repo
// name enumeration stamps, the tracker memory the redMainRepoKey
// "owner/repo" form, LinkedIssues the full GraphQL name and ReferencedIssues
// the bare name — the forms production reads on a same-org hive.
func TestSharedCIOwnedTrackerForPRReleaseOnClosingReferenceOnly(t *testing.T) {
	c := &Client{org: "org"}
	c.sharedCITrackersMu.Lock()
	c.sharedCITrackers = []sharedCIOwnedTracker{{repo: "org/repo", check: "build", issue: 800, prs: map[int]bool{7: true}}}
	c.sharedCITrackersMu.Unlock()
	cases := []struct {
		name string
		pr   PullRequest
		want int
	}{
		{"no references", PullRequest{Repo: "repo", Number: 7, FailingChecks: []string{"build"}}, 800},
		{"a soft reference does not close the tracker", PullRequest{Repo: "repo", Number: 7, FailingChecks: []string{"build"},
			ReferencedIssues: []PRLinkedIssue{{Number: 800, Repo: "repo", Via: PRLinkViaRefs}}}, 800},
		{"a closing keyword in the body releases the fix", PullRequest{Repo: "repo", Number: 7, FailingChecks: []string{"build"},
			ReferencedIssues: []PRLinkedIssue{{Number: 800, Repo: "repo", Via: PRLinkViaFixes}}}, 0},
		{"GitHub's closing reference releases the fix", PullRequest{Repo: "repo", Number: 7, FailingChecks: []string{"build"},
			LinkedIssues: []PRLinkedIssue{{Number: 800, Repo: "org/repo"}}}, 0},
		{"a closing reference in another repository does not", PullRequest{Repo: "repo", Number: 7, FailingChecks: []string{"build"},
			LinkedIssues: []PRLinkedIssue{{Number: 800, Repo: "other/repo"}}}, 800},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := c.sharedCIOwnedTrackerForPR(&tc.pr); got != tc.want {
				t.Fatalf("sharedCIOwnedTrackerForPR = %d, want %d", got, tc.want)
			}
		})
	}
}
