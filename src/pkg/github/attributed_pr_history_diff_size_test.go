package github

import (
	"path/filepath"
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
