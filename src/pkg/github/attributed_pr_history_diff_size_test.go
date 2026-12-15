package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// The diff size a single-PR fetch reported while the PR was open survives
// later passes whose list payload carries no size, including the close
// (hivecommons/hive#22314).
func TestAttributedPRHistoryKeepsDiffSize(t *testing.T) {
	now := time.Now().UTC()
	h := loadAttributedPRHistory(filepath.Join(t.TempDir(), AttributedPRHistoryFile), historyTestLogger())
	open := PullRequest{Repo: "r", Number: 1, HiveAttributed: true, State: "open", CreatedAt: now.Add(-time.Hour)}
	h.upsert([]PullRequest{open}, nil, now)
	if rec := h.file.Records["r#1"]; rec.SizeKnown {
		t.Fatalf("size known before any fetch: %+v", rec)
	}

	sized := open
	stampPRDiffSize(&sized, &gh.PullRequest{ChangedFiles: gh.Ptr(3), Additions: gh.Ptr(40), Deletions: gh.Ptr(5)})
	h.upsert([]PullRequest{sized}, nil, now)
	rec := h.file.Records["r#1"]
	if !rec.SizeKnown || rec.ChangedFiles != 3 || rec.Additions != 40 || rec.Deletions != 5 {
		t.Fatalf("open record size = %+v, want 3 files +40 -5", rec)
	}

	closed := open
	closed.State, closed.MergedAt = "closed", now
	h.upsert([]PullRequest{closed}, nil, now)
	got := h.file.Records["r#1"].pullRequest()
	if !got.DiffSizeKnown || got.DiffChangedFiles != 3 || got.DiffAdditions != 40 || got.DiffDeletions != 5 {
		t.Fatalf("closed record lost its size: %+v", got)
	}
}

func TestAttributedPRHistoryBackfillsDifficultyAfterHistoryCompleted(t *testing.T) {
	now := time.Now().UTC()
	resetRESTAccountingForTest(t, now)
	var detailCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/pulls/17" {
			t.Errorf("unexpected request: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if detailCalls.Add(1) == 1 {
			http.Error(w, `{"message":"unavailable"}`, http.StatusServiceUnavailable)
			return
		}
		writeJSON(t, w, map[string]any{
			"labels":    []map[string]string{{"name": "kind/feature"}},
			"additions": 500, "deletions": 100, "changed_files": 3,
		})
	}))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), AttributedPRHistoryFile)
	c := NewClientForTest(srv.URL, "o", []string{"r"}, historyTestLogger())
	h := useHistoryAt(c, path)
	h.repoLocked("r").Backfill.Done = true
	legacy := PullRequest{
		Repo: "r", Number: 17, HiveAttributed: true, State: "closed",
		CreatedAt: now.Add(-21 * 24 * time.Hour), MergedAt: now.Add(-20 * 24 * time.Hour),
	}
	h.upsert([]PullRequest{legacy}, nil, now)
	h.file.Records["r#17"].DifficultyTries = attributedPRDifficultyMaxTries - 1
	if err := h.flush(now, []string{"r"}); err != nil {
		t.Fatal(err)
	}
	useHistoryAt(c, path)
	c.syncAttributedPRHistory(context.Background(), []string{"r"})
	// The first pass got a 503; the next must still make the final attempt.
	c.syncAttributedPRHistory(context.Background(), []string{"r"})

	// A later thin list must not undo the persisted backfill.
	h = useHistoryAt(c, path)
	h.upsert([]PullRequest{legacy}, nil, now)
	prs, _ := c.AttributedPRHistory()
	if len(prs) != 1 {
		t.Fatalf("stored PRs = %v, want #17", historyNumbers(prs))
	}
	pr := prs[0]
	if !pr.DiffSizeKnown || pr.DiffAdditions != 500 || pr.DiffDeletions != 100 || pr.DiffChangedFiles != 3 ||
		len(pr.Labels) != 1 || pr.Labels[0] != "kind/feature" {
		t.Fatalf("stored PR lost difficulty inputs: %+v", pr)
	}
	c.syncAttributedPRHistory(context.Background(), []string{"r"})
	if got := detailCalls.Load(); got != 2 {
		t.Fatalf("GETs across the failed pass, successful pass and restart = %d, want 2", got)
	}
}

func TestStampPRDiffSizeNeedsAllCounts(t *testing.T) {
	var pr PullRequest
	stampPRDiffSize(&pr, &gh.PullRequest{ChangedFiles: gh.Ptr(2)})
	if pr.DiffSizeKnown {
		t.Fatalf("a list payload without additions/deletions marked the size known: %+v", pr)
	}
	stampPRDiffSize(&pr, &gh.PullRequest{ChangedFiles: gh.Ptr(0), Additions: gh.Ptr(0), Deletions: gh.Ptr(0)})
	if !pr.DiffSizeKnown || pr.DiffChangedFiles != 0 {
		t.Fatalf("an empty diff is still a known size: %+v", pr)
	}
}
