package automerge

import (
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The Activity Monitor ages a pull request from its first commit: the oldest
// author date, which a rebase keeps, cached on the stage record.
func TestEarliestAuthoredAtIsCachedOnTheRecord(t *testing.T) {
	first := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	commit := func(at time.Time) *gh.RepositoryCommit {
		return &gh.RepositoryCommit{Commit: &gh.Commit{Author: &gh.CommitAuthor{Date: &gh.Timestamp{Time: at}}}}
	}
	got := earliestAuthoredAt([]*gh.RepositoryCommit{commit(first.Add(time.Hour)), {}, commit(first)})
	if !got.Equal(first) {
		t.Fatalf("earliest = %v, want %v", got, first)
	}
	if !earliestAuthoredAt(nil).IsZero() {
		t.Fatal("no commits must read as unknown")
	}

	store := stagelabels.NewStore("", func() time.Time { return first })
	key := stagelabels.Key("acme/api", 7)
	store.NoteFirstCommit(key, first)
	if _, ok := store.Get(key); ok {
		t.Fatal("a commit date must not create a record")
	}
	store.Observe(key, stagelabels.ReviewPending, "")
	store.NoteFirstCommit(key, first)
	store.NoteFirstCommit(key, time.Time{})
	if rec, _ := store.Get(key); !rec.FirstCommitAt.Equal(first) {
		t.Fatalf("cached = %v, want %v", rec.FirstCommitAt, first)
	}
}
