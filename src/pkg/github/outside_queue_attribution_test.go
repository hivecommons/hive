package github

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// outsideQueuePR is a closed, merged PR with no hive trailer, authored by
// login. It is the shape the parent issue (#24042) observed on the live hub:
// a registered contributor's PR that bypassed the queue entirely.
func outsideQueuePR(number int, login string, mergedAt time.Time) map[string]any {
	return map[string]any{
		"number":     number,
		"title":      fmt.Sprintf("outside %d", number),
		"state":      "closed",
		"body":       "No hive trailer here.",
		"user":       map[string]any{"login": login},
		"html_url":   fmt.Sprintf("https://github.com/o/r/pull/%d", number),
		"created_at": mergedAt.Add(-time.Hour).Format(time.RFC3339),
		"updated_at": mergedAt.Format(time.RFC3339),
		"closed_at":  mergedAt.Format(time.RFC3339),
		"merged_at":  mergedAt.Format(time.RFC3339),
	}
}

func TestOutsideQueuePRRecordHasNoModelAndKeepsAuthor(t *testing.T) {
	merged := time.Now().UTC().Truncate(time.Second)
	pr := &gh.PullRequest{
		Number:   gh.Ptr(11),
		Title:    gh.Ptr("contributor work"),
		Body:     gh.Ptr("plain body"),
		User:     &gh.User{Login: gh.Ptr("repires")},
		State:    gh.Ptr("closed"),
		MergedAt: &gh.Timestamp{Time: merged},
	}
	rec := outsideQueuePRRecord("o/r", pr)
	if !rec.OutsideQueue || rec.HiveAttributed {
		t.Fatalf("OutsideQueue=%v HiveAttributed=%v, want outside-queue and never hive-attributed", rec.OutsideQueue, rec.HiveAttributed)
	}
	if rec.Author != "repires" {
		t.Fatalf("Author = %q, want repires", rec.Author)
	}
	if rec.HiveModel != "" || rec.HiveBackend != "" || rec.HiveAgent != "" {
		t.Fatalf("outside-queue PR carried a model: %+v", rec)
	}

	// The persisted record round-trips without becoming hive-attributed.
	stored := attributedPRRecordFrom(rec).pullRequest()
	if !stored.OutsideQueue || stored.HiveAttributed || stored.Author != "repires" || stored.HiveModel != "" {
		t.Fatalf("round-tripped record = %+v", stored)
	}
}

// The issue's acceptance test: a closed, merged, trailer-less PR by a login
// the registered-contributor predicate accepts is returned by the closed
// scan and stored in the history with OutsideQueue set and an empty model;
// the same PR by an unregistered login is not.
func TestClosedScanAndHistoryKeepRegisteredContributorOutsideQueuePRs(t *testing.T) {
	useTempReworkCache(t)
	now := time.Now().UTC().Truncate(time.Second)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/pulls" || r.URL.Query().Get("state") != "closed" {
			t.Fatalf("unexpected request: %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		writeJSON(t, w, []map[string]any{
			outsideQueuePR(7, "repires", now.Add(-2*time.Hour)),
			outsideQueuePR(8, "stranger", now.Add(-3*time.Hour)),
		})
	}))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), AttributedPRHistoryFile)
	c := NewClientForTest(srv.URL, "o", []string{"r"}, historyTestLogger())
	useHistoryAt(c, path)
	c.SetRegisteredContributorFunc(func(login string) bool { return login == "repires" })

	prs, err := c.fetchAttributedClosedPRs(context.Background(), "o", "r", "r")
	if err != nil {
		t.Fatalf("closed scan: %v", err)
	}
	if len(prs) != 1 {
		t.Fatalf("closed scan returned %d PRs, want only the registered contributor's", len(prs))
	}
	pr := prs[0]
	if pr.Number != 7 || !pr.OutsideQueue || pr.HiveAttributed || pr.Author != "repires" {
		t.Fatalf("closed scan PR = %+v", pr)
	}
	if pr.HiveModel != "" || pr.HiveBackend != "" || pr.HiveAgent != "" {
		t.Fatalf("outside-queue PR carried a model: %+v", pr)
	}

	c.recordAttributedPRHistory("r", prs, nil)
	c.syncAttributedPRHistory(context.Background(), []string{"r"})
	stored, _ := c.AttributedPRHistory()
	if len(stored) != 1 {
		t.Fatalf("history = %+v, want one stored record", stored)
	}
	got := stored[0]
	if got.Number != 7 || !got.OutsideQueue || got.HiveAttributed {
		t.Fatalf("stored record = %+v", got)
	}
	if got.Author != "repires" || got.HiveModel != "" || !got.MergedAt.Equal(now.Add(-2*time.Hour)) {
		t.Fatalf("stored record = %+v, want author, empty model and merge time", got)
	}

	// A restart reads the same record back from disk.
	restarted := NewClientForTest(srv.URL, "o", []string{"r"}, historyTestLogger())
	useHistoryAt(restarted, path)
	stored, _ = restarted.AttributedPRHistory()
	if len(stored) != 1 || stored[0].Number != 7 || !stored[0].OutsideQueue || stored[0].HiveAttributed || stored[0].Author != "repires" {
		t.Fatalf("history after restart = %+v", stored)
	}
}

// The open-PR enumeration keeps the same two classes: a registered
// contributor's trailer-less PR is outside-queue, an unregistered one is
// dropped, and a trailer-attributed PR stays hive-attributed.
func TestOpenEnumerationKeepsOutsideQueuePRs(t *testing.T) {
	useTempReworkCache(t)
	now := time.Now().UTC().Truncate(time.Second)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("state") {
		case "open":
			writeJSON(t, w, []map[string]any{
				outsideQueuePR(1, "repires", now),
				outsideQueuePR(2, "stranger", now),
				attributedClosedPR(3, now),
			})
		case "closed":
			writeJSON(t, w, []map[string]any{})
		default:
			writeJSON(t, w, []map[string]any{})
		}
	}))
	defer srv.Close()

	c := newTestClient(t, srv, "o", []string{"r"})
	useHistoryAt(c, filepath.Join(t.TempDir(), AttributedPRHistoryFile))
	c.SetRegisteredContributorFunc(func(login string) bool { return login == "repires" })

	result, err := c.EnumerateActionable(context.Background())
	if err != nil {
		t.Fatalf("enumerate: %v", err)
	}
	got := map[int]PullRequest{}
	for _, pr := range result.PRs.Attributed {
		got[pr.Number] = pr
	}
	if len(got) != 2 {
		t.Fatalf("attributed = %+v, want #1 (outside queue) and #3 (trailer)", result.PRs.Attributed)
	}
	if pr := got[1]; !pr.OutsideQueue || pr.HiveAttributed || pr.Author != "repires" || pr.HiveModel != "" {
		t.Fatalf("registered contributor PR = %+v", pr)
	}
	if pr := got[3]; !pr.HiveAttributed || pr.OutsideQueue || pr.HiveModel == "" {
		t.Fatalf("trailer PR = %+v", pr)
	}
	if _, ok := got[2]; ok {
		t.Fatalf("unregistered contributor's trailer-less PR was kept: %+v", got[2])
	}
}
