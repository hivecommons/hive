package toolapprove

// Cross-process safety of the operator inbox (hivecommons/hive#28116).
//
// A hosted spoke rolls with maxSurge=1/maxUnavailable=0 over a ReadWriteMany
// /data (pkg/hub/saas_provision.go), so for the length of a rollout two hive
// processes run an Inbox each over the same file. Before this file existed,
// whichever process wrote last replaced the whole file with its own
// in-memory snapshot: an operator's decision recorded by one pod was put
// back to pending by the other pod's next write, and the journal entry —
// who decided, why, and whether the granted action ran — was dropped.
//
// The fix is the fleet's read-merge-replace idiom (pkg/stagelabels'
// store_xprocess.go, pkg/github's prclaims_xprocess.go): take a best-effort
// cross-process lock, fold in whatever the peer pod persisted, then replace
// the file. The crux module cannot import the root module's pkg/atomicfile,
// so the bounded flock helper lives here next to its only user; its shape
// and degradation rules mirror atomicfile.Lock. Readers merge too, without
// the lock: a decision recorded by one pod must be visible to the other
// pod's reads, not only to its writes.

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// inboxLockWait bounds how long a writer waits for the inbox's cross-process
// lock: a peer pod holding it while wedged must not stall this pod for long
// (the writer holds the in-process mutex, so the wait also blocks every
// inbox reader in this process). A merge-and-write takes milliseconds;
// anything longer is a wedged peer, and the caller degrades to an
// unserialized merged write rather than to no write at all — refusing to
// write would drop this pod's decisions during every pod roll.
var inboxLockWait = 2 * time.Second

// lockPath takes a best-effort advisory cross-process exclusive lock on a
// lock file at path (created if missing, with its directory). The lock is a
// separate file from the data it guards because the inbox is replaced by
// rename — a lock taken on the data file itself would be left attached to
// the orphaned inode. It is taken with flock(2) in non-blocking mode and
// retried until wait elapses, so a holder that never returns cannot wedge
// the caller longer than the caller's own budget, and it is released by
// process exit, so a crashed holder cannot wedge the store.
//
// It returns a func that releases the lock, or nil when the lock could not
// be taken within wait (or the lock file could not be created at all). nil
// does not mean the volume is single-writer — on NFSv3 flock is not
// dependable (hivecommons/hive#13046) — so a caller must decide how to
// degrade; the inbox proceeds with its merge and logs, like the hive's
// other merged stores.
func lockPath(path string, wait time.Duration) func() {
	if err := os.MkdirAll(filepath.Dir(path), inboxDirMode); err != nil {
		return nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil
	}
	deadline := time.Now().Add(wait)
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				_ = f.Close()
			}
		}
		if err != syscall.EWOULDBLOCK && err != syscall.EINTR {
			_ = f.Close()
			return nil
		}
		if wait <= 0 || !time.Now().Before(deadline) {
			_ = f.Close()
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// lockInbox takes the inbox file's cross-process lock, serializing this
// write's read-merge-replace cycle against every other pod writing the same
// file. Best effort, for the reasons on lockPath. Callers hold i.mu.
func (i *Inbox) lockInbox() func() {
	unlock := lockPath(i.path+".lock", inboxLockWait)
	if unlock == nil {
		slog.Warn("approval inbox lock unavailable; writing merged state unserialized", "path", i.path)
	}
	return unlock
}

// mergeFromDiskLocked folds the state another pod persisted since this
// process last read or wrote the file into i.state. Callers hold i.mu (and,
// on the write path, the cross-process lock when it could be taken). Per ID:
//
//   - A resolved record wins over a pending copy, in either direction: the
//     merge never adopts a disk pending row whose ID is resolved, and it
//     drops this process's own stale pending copy once a decision for it
//     exists anywhere. A decision, once recorded, survives whatever the
//     other pod writes.
//   - Of two resolved records for one ID — possible only when both pods
//     resolved without seeing each other, on a volume where the lock is not
//     dependable — the earlier ResolvedAt wins: the first operator decision.
//     Executed is ORed across both, so a grant either pod carried out is
//     never marked un-executed.
//   - A resolved record past journalRetention is not adopted: it was pruned
//     on purpose, and merging it back would resurrect it.
//   - A pending row this process does not hold is adopted only while it is
//     still live under this inbox's TTL; an expired row was dropped on
//     purpose. A row both pods hold is the same row (Enqueue is idempotent),
//     so ours stays.
//
// A missing file adds nothing. An unreadable or torn one adds nothing either
// — the write that follows replaces it — which is also how the inbox
// self-heals a file left corrupt by an older writer.
func (i *Inbox) mergeFromDiskLocked() {
	data, err := os.ReadFile(i.path)
	if err != nil {
		return
	}
	var disk inboxState
	if err := json.Unmarshal(data, &disk); err != nil {
		slog.Warn("approval inbox file unreadable; continuing from memory", "path", i.path, "error", err)
		return
	}
	i.mergeStateLocked(disk)
}

// mergeStateLocked merges another snapshot of the inbox state into i.state
// by the rules on mergeFromDiskLocked. Split out so a test can merge a
// hand-built snapshot without a file. Callers hold i.mu.
func (i *Inbox) mergeStateLocked(disk inboxState) {
	// Resolved records first, so the pending pass below can drop this
	// process's stale copies of decided items.
	resolved := make(map[string]int, len(i.state.Resolved)+len(disk.Resolved))
	for n, r := range i.state.Resolved {
		resolved[r.ID] = n
	}
	for _, d := range disk.Resolved {
		n, ours := resolved[d.ID]
		switch {
		case !ours:
			if !i.retainedLocked(d) {
				continue
			}
			resolved[d.ID] = len(i.state.Resolved)
			i.state.Resolved = append(i.state.Resolved, d)
		case d.ResolvedAt.Before(i.state.Resolved[n].ResolvedAt):
			d.Executed = d.Executed || i.state.Resolved[n].Executed
			i.state.Resolved[n] = d
		case d.Executed:
			i.state.Resolved[n].Executed = true
		}
	}

	kept := i.state.Pending[:0]
	for _, p := range i.state.Pending {
		if _, done := resolved[p.ID]; done {
			continue
		}
		kept = append(kept, p)
	}
	i.state.Pending = kept
	pending := make(map[string]struct{}, len(kept))
	for _, p := range i.state.Pending {
		pending[p.ID] = struct{}{}
	}
	for _, p := range disk.Pending {
		if _, done := resolved[p.ID]; done {
			continue
		}
		if _, mine := pending[p.ID]; mine {
			continue
		}
		if i.expiredLocked(p) {
			continue
		}
		pending[p.ID] = struct{}{}
		i.state.Pending = append(i.state.Pending, p)
	}
}

// retainedLocked reports whether r is inside the journal retention window,
// using the same cutoff pruneJournalLocked applies, so a record the pruning
// rule drops cannot come back through a merge either. Callers hold i.mu.
func (i *Inbox) retainedLocked(r ResolvedRecord) bool {
	return r.ResolvedAt.After(i.now().UTC().Add(-journalRetention))
}
