package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// The >100-check pagination regression fixture named on #26175. GitHub caps a
// check-runs page at 100, so a head with more checks than that is split over
// several pages joined by Link headers. Both readers of a head's check runs —
// the merge CI gate (EvaluateCommitCI) and the review-evidence CI summary
// (reviewEvidenceCI) — must walk every page: a required check that lands past
// the first 100 must still be seen, and a red one must still block.

const paginationFixtureChecks = 250 // three pages: 100, 100, 50

// paginationFixtureLateCheck sits on the third page.
const paginationFixtureLateCheck = "check-237"

// checkRunPaginationServer serves paginationFixtureChecks check runs for
// /repos/acme/widget/commits/sha/check-runs, 100 a page with GitHub's Link
// header, and an empty combined status. lateConclusion is the conclusion of
// paginationFixtureLateCheck; every other run succeeded. pages records each
// check-runs page served, in order.
func checkRunPaginationServer(t *testing.T, lateConclusion string) (*gh.Client, func() []int) {
	t.Helper()
	var (
		mu    sync.Mutex
		pages []int
	)
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/status":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": "success", "total_count": 0, "statuses": []any{}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/check-runs":
			if got := r.URL.Query().Get("per_page"); got != "100" {
				t.Errorf("check-runs per_page = %q, want 100", got)
			}
			page := 1
			if p := r.URL.Query().Get("page"); p != "" {
				n, err := strconv.Atoi(p)
				if err != nil {
					t.Errorf("check-runs page = %q", p)
					return
				}
				page = n
			}
			mu.Lock()
			pages = append(pages, page)
			mu.Unlock()
			start, end := (page-1)*100, page*100
			if end > paginationFixtureChecks {
				end = paginationFixtureChecks
			}
			runs := []map[string]any{}
			for i := start; i < end; i++ {
				name := fmt.Sprintf("check-%03d", i)
				conclusion := "success"
				if name == paginationFixtureLateCheck {
					conclusion = lateConclusion
				}
				runs = append(runs, map[string]any{
					"id": i + 1, "name": name, "head_sha": "sha",
					"status": "completed", "conclusion": conclusion,
					"app": map[string]any{"id": 15368},
				})
			}
			if end < paginationFixtureChecks {
				w.Header().Set("Link", fmt.Sprintf(`<%s%s?per_page=100&page=%d>; rel="next"`, srvURL, r.URL.Path, page+1))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": paginationFixtureChecks, "check_runs": runs})
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	srvURL = srv.URL
	client := gh.NewClient(nil)
	base, err := url.Parse(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	client.BaseURL = base
	return client, func() []int {
		mu.Lock()
		defer mu.Unlock()
		return append([]int(nil), pages...)
	}
}

func assertAllCheckRunPagesRead(t *testing.T, pages []int) {
	t.Helper()
	if fmt.Sprint(pages) != "[1 2 3]" {
		t.Fatalf("check-runs pages read = %v, want [1 2 3]", pages)
	}
}

func TestEvaluateCommitCIReadsCheckRunsPastFirstPage(t *testing.T) {
	opts := func() CommitCIOptions {
		return CommitCIOptions{
			Required:      map[string]bool{paginationFixtureLateCheck: true},
			RequiredKnown: true,
		}
	}

	t.Run("required check on third page passes", func(t *testing.T) {
		client, pages := checkRunPaginationServer(t, "success")
		st, err := EvaluateCommitCI(context.Background(), client, "acme", "widget", "sha", opts())
		if err != nil {
			t.Fatalf("EvaluateCommitCI: %v", err)
		}
		assertAllCheckRunPagesRead(t, pages())
		if !st.Green || st.Reason != "" {
			t.Fatalf("EvaluateCommitCI = (%v,%q), want green", st.Green, st.Reason)
		}
		if len(st.MissingRequired) != 0 {
			t.Fatalf("MissingRequired = %v: a required check past the first 100 was not seen", st.MissingRequired)
		}
		if st.Evidence != paginationFixtureChecks {
			t.Fatalf("Evidence = %d, want %d check runs from every page", st.Evidence, paginationFixtureChecks)
		}
	})

	t.Run("red required check on third page blocks", func(t *testing.T) {
		client, pages := checkRunPaginationServer(t, "failure")
		st, err := EvaluateCommitCI(context.Background(), client, "acme", "widget", "sha", opts())
		if err != nil {
			t.Fatalf("EvaluateCommitCI: %v", err)
		}
		assertAllCheckRunPagesRead(t, pages())
		want := "required-check-failing:" + paginationFixtureLateCheck
		if st.Green || st.Reason != want {
			t.Fatalf("EvaluateCommitCI = (%v,%q), want (false,%q)", st.Green, st.Reason, want)
		}
	})
}

func TestReviewEvidenceCIReadsCheckRunsPastFirstPage(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		late, wantStatus string
	}{
		{late: "success", wantStatus: "success"},
		{late: "failure", wantStatus: "failure"},
	} {
		t.Run(tc.late, func(t *testing.T) {
			client, pages := checkRunPaginationServer(t, tc.late)
			ci, err := reviewEvidenceCI(context.Background(), client, "acme", "widget", "sha", now)
			if err != nil {
				t.Fatalf("reviewEvidenceCI: %v", err)
			}
			assertAllCheckRunPagesRead(t, pages())
			if len(ci.Checks) != paginationFixtureChecks {
				t.Fatalf("evidence checks = %d, want %d from every page", len(ci.Checks), paginationFixtureChecks)
			}
			if ci.Status != tc.wantStatus {
				t.Fatalf("evidence CI status = %q, want %q", ci.Status, tc.wantStatus)
			}
			var late string
			for _, c := range ci.Checks {
				if c.Name == paginationFixtureLateCheck {
					late = c.Conclusion
				}
			}
			if late != tc.late {
				t.Fatalf("%s conclusion = %q, want %q", paginationFixtureLateCheck, late, tc.late)
			}
		})
	}
}
