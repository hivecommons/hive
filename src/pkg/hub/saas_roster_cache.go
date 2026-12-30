package hub

import (
	"sync"
	"time"
)

// saasRosterCacheTTL bounds how long a roster snapshot is served without a
// re-read. Every user-record write and delete in this process invalidates the
// snapshot immediately (invalidateSaaSUserRoster), so the TTL only bounds the
// staleness the hub cannot observe: the read-time normalisation that depends
// on the wall clock (pruneExpiredHiveGrants in parseSaaSUserRecord) and any
// change made to the directory outside the store's write path. 30s matches the
// customer-match index TTL (customer_match.go) — the same order of freshness
// the hub already serves there. A var, not a const, so tests can shorten it.
var saasRosterCacheTTL = 30 * time.Second

// saasRosterCache is the in-memory snapshot behind listAllSaaSUsersCached:
// one listAllSaaSUsers pass, served to request paths until it is invalidated
// by a write or ages out (hivecommons/hive#28396). Before it existed, every
// roster question — GitHub-OAuth login uniqueness, access lists, owner counts
// on every grant and revoke, provisioning, the admin users table — paid the
// full O(users) directory walk plus one file read and JSON unmarshal per
// user, per request.
type saasRosterCacheState struct {
	mu sync.Mutex
	// dir is the saasUsersDir the snapshot was read from. A snapshot from a
	// different directory is never served: tests (and the colony-only boot
	// migration) repoint saasUsersDir, and a stale snapshot keyed only by
	// time would cross the swap.
	dir string
	// users is the master copy; callers receive clones (see
	// cloneSaaSUserRoster). nil means no snapshot is held.
	users []SaaSUser
	// loadedAt is when the snapshot was read; the cache is dropped once
	// now.Sub(loadedAt) >= saasRosterCacheTTL.
	loadedAt time.Time
	// generation counts invalidations. A fill captures it before its
	// directory walk and re-checks it before committing, so an invalidation
	// that fires while the unlocked walk is still running is never
	// overwritten with a pre-write snapshot (which would then serve for a
	// full TTL).
	generation uint64
}

var saasRosterCache saasRosterCacheState

// saasRosterScan is the uncached directory walk that fills the snapshot
// (listAllSaaSUsers). A var, not a direct call, so tests can interleave a
// write's invalidation with the in-flight walk and pin the generation guard.
var saasRosterScan = listAllSaaSUsers

// invalidateSaaSUserRoster drops the cached roster snapshot so the next
// listAllSaaSUsersCached re-reads the store. Every save funnels through
// writeSaaSUserFile and the admin delete removes the files directly, so those
// two call this — one invalidation point per write path, not one per caller.
func invalidateSaaSUserRoster() {
	saasRosterCache.mu.Lock()
	saasRosterCache.generation++
	saasRosterCache.users = nil
	saasRosterCache.dir = ""
	saasRosterCache.mu.Unlock()
}

// cloneSaaSUserRoster returns a copy of the roster the caller may freely
// mutate: a value copy of every record plus fresh Hives and HiveExpiry maps.
// Both are needed — the admin users table blanks EncryptedToken in place, and
// the deprovision sweep deletes hive entries from Hives before saving — and a
// shared map would corrupt the snapshot those mutations ran against.
func cloneSaaSUserRoster(users []SaaSUser) []SaaSUser {
	out := make([]SaaSUser, len(users))
	for i := range users {
		out[i] = users[i]
		if users[i].Hives != nil {
			out[i].Hives = make(map[string]string, len(users[i].Hives))
			for k, v := range users[i].Hives {
				out[i].Hives[k] = v
			}
		}
		if users[i].HiveExpiry != nil {
			out[i].HiveExpiry = make(map[string]string, len(users[i].HiveExpiry))
			for k, v := range users[i].HiveExpiry {
				out[i].HiveExpiry[k] = v
			}
		}
	}
	return out
}

// listAllSaaSUsersCached is listAllSaaSUsers behind the roster snapshot: the
// first call in a TTL window (or after any user-record write) scans the store
// exactly like listAllSaaSUsers; the rest serve the in-memory copy. Request
// paths that span users — login uniqueness, access management, provisioning,
// admin tables — read through here so their cost stops growing with the user
// count (hivecommons/hive#28396).
//
// Semantics carried over from listAllSaaSUsers: a read error or an empty
// store returns nil (never cached — the next call retries, matching the
// uncached behaviour), and the returned records carry the same read-time
// normalisation (expired-grant prune, CRM overlay) as of the snapshot's load
// time. The heartbeat's authorized-users delivery deliberately does NOT read
// through here: it uses scanSaaSUserStore, whose completeness reporting backs
// the access-list hold (hivecommons/hive#25018/#25035).
func listAllSaaSUsersCached() []SaaSUser {
	now := time.Now()
	saasRosterCache.mu.Lock()
	if saasRosterCache.users != nil && saasRosterCache.dir == saasUsersDir &&
		now.Sub(saasRosterCache.loadedAt) < saasRosterCacheTTL && !now.Before(saasRosterCache.loadedAt) {
		users := cloneSaaSUserRoster(saasRosterCache.users)
		saasRosterCache.mu.Unlock()
		return users
	}
	// Capture the invalidation generation and directory before dropping the
	// lock for the walk. A write that lands while the walk runs bumps the
	// generation, and the commit below must not then pin the walk's pre-write
	// result as the snapshot — that would undo the invalidation and serve it
	// for a full TTL.
	gen := saasRosterCache.generation
	dir := saasUsersDir
	saasRosterCache.mu.Unlock()

	users := saasRosterScan()
	if len(users) == 0 {
		// Nothing to cache: an empty roster is one cheap ReadDir away, and an
		// unreadable directory must not be served as "no users" for a TTL.
		return users
	}

	saasRosterCache.mu.Lock()
	if saasRosterCache.generation == gen {
		saasRosterCache.users = users
		saasRosterCache.dir = dir
		saasRosterCache.loadedAt = time.Now()
	}
	saasRosterCache.mu.Unlock()
	// A racing caller still gets this walk's result — the same pre-write view
	// an uncached read racing the write would have returned — but it is not
	// cached, so no later reader is served it.
	return cloneSaaSUserRoster(users)
}
