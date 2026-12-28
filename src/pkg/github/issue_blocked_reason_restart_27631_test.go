package github

import (
	"path/filepath"
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#27631: a blocked issue whose reason was recorded read
// "Blocked, and nobody recorded why" after a restart. The reason of a block
// whose marker is in a comment lives in the process's memory and, across a
// restart, only in the stage record; the first enumeration after the restart
// runs before the blocked sweep, so its reason is the bare label, and it used
// to overwrite the record. The record now keeps the reason until the sweep has
// read the issue in the new process, however long that takes.
func TestRecordedBlockedReasonSurvivesARestart(t *testing.T) {
	const (
		repo   = "acme/widget"
		number = 153
		reason = "blocked owner-action: create the self-signed certificate"
	)
	path := filepath.Join(t.TempDir(), "stage-labels.json")
	key := stagelabels.Key(repo, number)
	stage := stagelabels.Excluded

	// Before the restart: the sweep had read the marker, so the enumeration
	// carried the reason and the stage sync recorded it.
	before := stagelabels.NewStore(path, nil)
	old := &Client{}
	old.noteBlockedScanned(repo, number)
	before.ObserveProgress(key, stage, old.keepRecordedBlockedReason(before, key, repo, number, reason), false)
	if err := before.Save(); err != nil {
		t.Fatal(err)
	}

	// The restart: a new process, an empty memory, the same file.
	restart := func() (*stagelabels.Store, *Client) {
		store := stagelabels.NewStore(path, nil)
		if err := store.Load(); err != nil {
			t.Fatal(err)
		}
		return store, &Client{}
	}
	store, client := restart()

	// Every enumeration before the sweep reaches the issue yields the bare
	// label; the record keeps the reason through each of them, and through
	// another restart.
	for pass := 1; pass <= 3; pass++ {
		got := client.keepRecordedBlockedReason(store, key, repo, number, blockedFilterReasonPrefix)
		if got != reason {
			t.Fatalf("pass %d after the restart: reason = %q, want the recorded %q", pass, got, reason)
		}
		store.ObserveProgress(key, stage, got, false)
		if err := store.Save(); err != nil {
			t.Fatal(err)
		}
		if rec, _ := store.Get(key); rec.Reason != reason {
			t.Fatalf("pass %d after the restart: record reason = %q, want %q", pass, rec.Reason, reason)
		}
		if pass == 2 {
			store, client = restart()
		}
	}

	// A new reason from the enumeration always wins.
	const moved = "blocked on acme/widget#9"
	if got := client.keepRecordedBlockedReason(store, key, repo, number, moved); got != moved {
		t.Fatalf("a named reason = %q, want %q", got, moved)
	}

	// Once the sweep has read the issue's comments in this process, a bare
	// reason is the truth: the marker is gone, and nobody recorded why.
	client.noteBlockedScanned("widget", number)
	if got := client.keepRecordedBlockedReason(store, key, repo, number, blockedFilterReasonPrefix); got != blockedFilterReasonPrefix {
		t.Fatalf("after the sweep read it: reason = %q, want the bare label", got)
	}

	// An issue that never had a reason has none to keep.
	other := stagelabels.Key(repo, number+1)
	store.ObserveProgress(other, stage, blockedFilterReasonPrefix, false)
	if got := (&Client{}).keepRecordedBlockedReason(store, other, repo, number+1, blockedFilterReasonPrefix); got != blockedFilterReasonPrefix {
		t.Fatalf("an issue with no recorded reason = %q, want the bare label", got)
	}
}
