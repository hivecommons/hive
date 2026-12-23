package stagelabels

import (
	"encoding/json"
	"log/slog"
	"os"
	"time"

	"github.com/hivecommons/hive/pkg/atomicfile"
)

// storeLockWait bounds how long Save waits for the store's cross-process
// lock: a peer pod holding it while wedged must not stall this pod for long
// (Save holds the in-process mutex, so the wait also blocks every store
// reader in this process). A save takes milliseconds; anything longer is a
// wedged peer, and the caller degrades to an unserialized merged write
// rather than to no write at all.
var storeLockWait = 2 * time.Second

// mergeFromDiskLocked folds records another pod persisted since this
// process's last write into s.items (hivecommons/hive#25959). A hosted
// spoke rolls with maxSurge=1/maxUnavailable=0 on a ReadWriteMany volume,
// so for the length of a rollout two pods mount and write the same file;
// without this merge whichever pod saved last overwrote the whole file with
// its own snapshot and silently dropped the other pod's records. Callers
// hold s.mu, and the cross-process lock when it could be taken. Per key:
//
//   - A record we do not hold is adopted when it is newer than the LastSeen
//     this process last knew for that key. seenSaved doubles as the
//     tombstone: a copy at or below it is one we already dropped (a closed
//     item's forget, a prune), not one we missed, and adopting it back would
//     resurrect it.
//   - A record we both hold is replaced by the on-disk copy only when its
//     LastSeen is newer than ours. Both pods run the same reconciler over
//     the same items, so the newer observation is the one a single writer
//     would have applied last; same-key updates from both pods inside one
//     sweep interval resolve the same way.
//
// A missing file adds nothing. An unreadable or torn one adds nothing
// either — the write that follows replaces it — which is also how the store
// self-heals a file torn by pre-#25959 writers sharing one fixed temp path.
func (s *Store) mergeFromDiskLocked() {
	data, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var disk map[string]Record
	if err := json.Unmarshal(data, &disk); err != nil {
		slog.Warn("stage store file unreadable; rewriting it from memory", "path", s.path, "error", err)
		return
	}
	for k, r := range disk {
		cur, ok := s.items[k]
		if !ok {
			if r.LastSeen.After(s.seenSaved[k]) {
				s.items[k] = r
			}
			continue
		}
		if r.LastSeen.After(cur.LastSeen) {
			s.items[k] = r
		}
	}
}

// lockStore takes the store's cross-process lock, serializing this save's
// read-merge-write against every other pod writing the same file. Best
// effort: on a volume where the lock cannot be taken the caller still
// writes its merged state, because refusing to write would drop this pod's
// records during every roll. Callers hold s.mu.
func (s *Store) lockStore() func() {
	unlock := atomicfile.Lock(s.path+".lock", storeLockWait)
	if unlock == nil {
		slog.Warn("stage store lock unavailable; writing merged state unserialized", "path", s.path)
	}
	return unlock
}

// dropTombstone records that key left the store at now, so a peer pod's
// copy of the record — written before this process dropped it — is not
// merged back in by the next save. A copy the peer observed and persisted
// after now is still adopted: the item may genuinely have come back.
// Callers hold s.mu.
func (s *Store) dropTombstone(key string, now time.Time) {
	s.seenSaved[key] = now
}
