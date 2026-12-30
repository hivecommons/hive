package stagelabels

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// Two Store instances over one file are the two pods of a hosted-spoke
// rolling update (maxSurge=1 on a ReadWriteMany /data,
// hivecommons/hive#25959): each holds an independent in-memory snapshot,
// and whichever saves last used to overwrite the whole file with its own
// map, silently dropping the other pod's records.

// xprocClock is a mutable clock so a test can order two instances'
// observations like two pods' sweeps.
type xprocClock struct{ at time.Time }

func (c *xprocClock) Now() time.Time { return c.at }

// A record only the other pod holds must survive our stale full-file save:
// pod B saves its record for #2, then pod A saves the older snapshot it
// loaded before B's write. Before #25959 A's save erased #2.
func TestSaveMergesPeerRecordMissingFromOurSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), StateFile)
	base := time.Unix(1_700_000_000, 0)
	ca, cb := &xprocClock{base}, &xprocClock{base}
	a, b := NewStore(path, ca.Now), NewStore(path, cb.Now)

	a.Observe("acme/widgets#1", ReviewPending, "ci")
	cb.at = base.Add(10 * time.Minute)
	b.Observe("acme/widgets#2", ReviewPending, "ci")
	if err := b.Save(); err != nil {
		t.Fatalf("pod B save: %v", err)
	}
	if err := a.Save(); err != nil {
		t.Fatalf("pod A save: %v", err)
	}

	reloaded := NewStore(path, nil)
	if err := reloaded.Load(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	for _, key := range []string{"acme/widgets#1", "acme/widgets#2"} {
		if _, ok := reloaded.Get(key); !ok {
			t.Errorf("%s lost from the store after both pods saved", key)
		}
	}
}

// Same key, stale-save order: pod A saves after pod B even though B observed
// the item later. The newer observation (B's) must win, exactly as it would
// with a single writer whose sweeps ran in that order.
func TestSaveStaleSnapshotKeepsNewerPeerRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), StateFile)
	base := time.Unix(1_700_000_000, 0)
	ca, cb := &xprocClock{base}, &xprocClock{base}
	a, b := NewStore(path, ca.Now), NewStore(path, cb.Now)

	a.Observe("acme/widgets#1", ReviewPending, "old reason")
	cb.at = base.Add(10 * time.Minute)
	b.Observe("acme/widgets#1", Fixing, "new reason")
	if err := b.Save(); err != nil {
		t.Fatalf("pod B save: %v", err)
	}
	if err := a.Save(); err != nil {
		t.Fatalf("pod A save: %v", err)
	}

	reloaded := NewStore(path, nil)
	if err := reloaded.Load(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	r, ok := reloaded.Get("acme/widgets#1")
	if !ok {
		t.Fatal("record lost")
	}
	if r.Stage != Fixing || r.Reason != "new reason" {
		t.Fatalf("record = %s/%q, want fixing/new reason (the newer observation)", r.Stage, r.Reason)
	}
}

// The mirror image: our own record is the newer one, and a peer's older
// copy already on disk must not replace it.
func TestSaveKeepsOurRecordOverOlderPeerRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), StateFile)
	base := time.Unix(1_700_000_000, 0)
	ca, cb := &xprocClock{base}, &xprocClock{base}
	a, b := NewStore(path, ca.Now), NewStore(path, cb.Now)

	b.Observe("acme/widgets#1", Fixing, "old reason")
	if err := b.Save(); err != nil {
		t.Fatalf("pod B save: %v", err)
	}
	ca.at = base.Add(10 * time.Minute)
	a.Observe("acme/widgets#1", ReviewPending, "new reason")
	if err := a.Save(); err != nil {
		t.Fatalf("pod A save: %v", err)
	}

	reloaded := NewStore(path, nil)
	if err := reloaded.Load(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	r, ok := reloaded.Get("acme/widgets#1")
	if !ok {
		t.Fatal("record lost")
	}
	if r.Stage != ReviewPending || r.Reason != "new reason" {
		t.Fatalf("record = %s/%q, want review-pending/new reason", r.Stage, r.Reason)
	}
}

// A record this pod dropped (closed item, prune) must not come back from a
// peer's stale copy: the tombstone seen at the drop is newer than anything
// the peer persisted before it. The peer keeps writing its live copy until
// its own sweep observes the close, so the assertion is on this pod's
// behaviour: its saves neither adopt the copy nor keep it in the file.
func TestSaveDoesNotResurrectDroppedRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), StateFile)
	base := time.Unix(1_700_000_000, 0)
	ca, cb := &xprocClock{base}, &xprocClock{base}
	a, b := NewStore(path, ca.Now), NewStore(path, cb.Now)

	a.Observe("acme/widgets#1", ReviewPending, "ci")
	if err := a.Save(); err != nil {
		t.Fatalf("pod A save: %v", err)
	}
	if err := b.Load(); err != nil {
		t.Fatalf("pod B load: %v", err)
	}

	ca.at = base.Add(5 * time.Minute)
	a.Forget("acme/widgets#1")
	if err := a.Save(); err != nil {
		t.Fatalf("pod A save after drop: %v", err)
	}
	if _, ok := a.Get("acme/widgets#1"); ok {
		t.Fatal("record still in memory after Forget")
	}

	// The peer's stale save puts its live copy back in the file.
	cb.at = base.Add(6 * time.Minute)
	b.Observe("acme/widgets#2", ReviewPending, "ci") // something to save
	if err := b.Save(); err != nil {
		t.Fatalf("pod B save: %v", err)
	}

	// Pod A's next save merges the file but must not adopt the copy: its
	// tombstone (5m) is newer than the copy's LastSeen (0m).
	ca.at = base.Add(7 * time.Minute)
	a.Observe("acme/widgets#3", ReviewPending, "ci")
	if err := a.Save(); err != nil {
		t.Fatalf("pod A save after peer's stale write: %v", err)
	}
	if _, ok := a.Get("acme/widgets#1"); ok {
		t.Fatal("dropped record resurrected into memory by the merge")
	}

	reloaded := NewStore(path, nil)
	if err := reloaded.Load(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if _, ok := reloaded.Get("acme/widgets#1"); ok {
		t.Fatal("dropped record resurrected in the file")
	}
	for _, key := range []string{"acme/widgets#2", "acme/widgets#3"} {
		if _, ok := reloaded.Get(key); !ok {
			t.Errorf("%s lost from the store", key)
		}
	}
}

// Concurrent saves from both pods must never publish a partial file or
// collide on a shared temp path: the write goes through pkg/atomicfile's
// unique temp names under the cross-process lock, and every save merges,
// so the file ends up holding both pods' records whatever the interleaving.
func TestConcurrentSavesPublishWholeFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), StateFile)
	base := time.Unix(1_700_000_000, 0)
	ca, cb := &xprocClock{base}, &xprocClock{base}
	a, b := NewStore(path, ca.Now), NewStore(path, cb.Now)

	const rounds = 25
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < rounds; i++ {
			ca.at = base.Add(time.Duration(i) * time.Minute)
			reason := "even"
			if i%2 == 1 {
				reason = "odd"
			}
			a.Observe("acme/widgets#1", ReviewPending, reason)
			if err := a.Save(); err != nil {
				t.Errorf("pod A save: %v", err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < rounds; i++ {
			cb.at = base.Add(time.Duration(i) * time.Minute)
			reason := "even"
			if i%2 == 1 {
				reason = "odd"
			}
			b.Observe("acme/gadgets#2", Fixing, reason)
			if err := b.Save(); err != nil {
				t.Errorf("pod B save: %v", err)
				return
			}
		}
	}()
	wg.Wait()

	// The file must be valid JSON with both pods' keys.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var items map[string]Record
	if err := json.Unmarshal(data, &items); err != nil {
		t.Fatalf("file is not valid JSON after concurrent saves: %v", err)
	}
	for _, key := range []string{"acme/widgets#1", "acme/gadgets#2"} {
		if _, ok := items[key]; !ok {
			t.Errorf("%s lost from the file after concurrent saves", key)
		}
	}
	// No temp files left behind.
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if name := e.Name(); name != StateFile && name != StateFile+".lock" && name != movesDir {
			t.Errorf("unexpected file %q left behind", name)
		}
	}
}

// A volume where the cross-process lock cannot be taken (NFSv3 flock is not
// dependable, #13046) must not stop the store persisting: the save degrades
// to an unserialized merged write, which still cannot drop a peer's records
// wholesale.
func TestSaveWithoutLockStillMergesAndWrites(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, StateFile)
	base := time.Unix(1_700_000_000, 0)
	ca, cb := &xprocClock{base}, &xprocClock{base}
	a, b := NewStore(path, ca.Now), NewStore(path, cb.Now)

	// Make the lock file's name unusable so Lock fails for every save.
	if err := os.Mkdir(path+".lock", 0o755); err != nil {
		t.Fatal(err)
	}

	// Pod B's record lands first.
	cb.at = base.Add(10 * time.Minute)
	b.Observe("acme/widgets#2", ReviewPending, "ci")
	if err := b.Save(); err != nil {
		t.Fatalf("pod B save: %v", err)
	}

	a.Observe("acme/widgets#1", ReviewPending, "ci")
	if err := a.Save(); err != nil {
		t.Fatalf("pod A save without a lock: %v", err)
	}

	reloaded := NewStore(path, nil)
	if err := reloaded.Load(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	for _, key := range []string{"acme/widgets#1", "acme/widgets#2"} {
		if _, ok := reloaded.Get(key); !ok {
			t.Errorf("%s lost from the store", key)
		}
	}
}
