package dashboard

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// ── shared lane snapshot (hivecommons/hive#26060) ──────────────────────────
//
// GET /api/contribute/role-work built an issue lane from nothing on every
// request: the admission ladder over every actionable issue (with its
// forge-backed guards), the fix queue, the stage tracker's rework rows and
// two or three claim ledger reads per item. A worker fleet polls the lane
// together, so every worker paid for its own build at once, and the cost of
// one build grows with the number of open issues and pull requests. Measured
// on a hosted hive on 2026-12-22: the scanner lane stopped answering inside a
// worker's 15 second limit once the board passed about 240 open issues and
// 130 open pull requests.
//
// The lane is now built at most once per clankerLaneSnapshotTTL for a role,
// by one builder, and every caller of that role is served from the result:
//
//   - a snapshot younger than the TTL is served as it is;
//   - an older one starts ONE rebuild (callers that arrive meanwhile share
//     it) and is still served, up to clankerLaneSnapshotMaxStale old, so no
//     caller waits behind a slow build while an answer exists;
//   - with no snapshot, or only one past that bound, callers wait for the
//     build that is running.
//
// What the snapshot holds is the same for every caller of a role: the whole
// lane in offer order and its withheld rows. What depends on the caller or
// must be current is added per request, outside it: the page limit, the
// caller's capacity, and claimed_by / claim_expires_at, read from the claim
// store in one pass for every response. A claim never reads the snapshot: it
// checks its one item against current state (claimInLane) and the claim store
// decides the holder, so an item that left the lane after the snapshot was
// built is refused.

const (
	// clankerLaneSnapshotTTL is how long one build of a role's lane answers
	// its listings. It bounds how often the lane is built (at most one build
	// starts per TTL per role) and how old an offered item list normally is.
	clankerLaneSnapshotTTL = 5 * time.Second
	// clankerLaneSnapshotMaxStale is the oldest snapshot a listing is served
	// while a rebuild runs. A build that takes longer than this (a forge that
	// answers slowly) makes callers wait for it instead of reading a lane
	// that old.
	clankerLaneSnapshotMaxStale = 30 * time.Second
	// clankerLaneSnapshotRetryAfterS is the Retry-After a listing carries
	// when no snapshot could be served: the caller gave up waiting, or the
	// build failed.
	clankerLaneSnapshotRetryAfterS = 5
	// clankerLaneSnapshotBuildAttempts is how many times one build runs
	// when the lane is invalidated under it: the first pass and one more.
	clankerLaneSnapshotBuildAttempts = 2
)

// clankerLaneSnapshot is one build of a role's issue lane: every offerable
// item in offer order and every withheld row, before paging. It is shared by
// every caller and is never written after it is published.
type clankerLaneSnapshot struct {
	// builtAt is when the build STARTED: everything in the snapshot was read
	// at or after it, so an age measured from it never understates staleness.
	builtAt  time.Time
	items    []clankerRoleWorkItem
	withheld []clankerRoleWorkWithheld
	// actionableTotal is the board's own count of actionable rows the lane
	// accounts for (items + withheld, clankerIssueLaneItems).
	actionableTotal int
}

// clankerLaneSnapshotSlot is one role's snapshot and the build replacing it.
type clankerLaneSnapshotSlot struct {
	snap *clankerLaneSnapshot
	// building is non-nil while a build runs and is closed when it ends.
	building chan struct{}
	// gen counts invalidations, so a build can tell that the lane changed
	// under it and what it read may already be out of date.
	gen uint64
}

// clankerLaneSnapshotCache holds the shared lane snapshots of one server, by
// role. The zero value is ready to use.
type clankerLaneSnapshotCache struct {
	mu    sync.Mutex
	lanes map[string]*clankerLaneSnapshotSlot
	// ttl, maxStale and now are replaced in tests; zero means the constants
	// and the wall clock.
	ttl      time.Duration
	maxStale time.Duration
	now      func() time.Time
}

func (c *clankerLaneSnapshotCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *clankerLaneSnapshotCache) effectiveTTL() time.Duration {
	if c.ttl > 0 {
		return c.ttl
	}
	return clankerLaneSnapshotTTL
}

func (c *clankerLaneSnapshotCache) effectiveMaxStale() time.Duration {
	if c.maxStale > 0 {
		return c.maxStale
	}
	return clankerLaneSnapshotMaxStale
}

// get returns role's lane snapshot, building it with build when there is
// none young enough. build runs on its own goroutine, at most one at a time
// per role, and must not depend on the calling request: the callers that
// share its result outlive whichever one started it. ok is false when no
// snapshot can be served: ctx ended while waiting, or the build failed and
// left nothing young enough.
func (c *clankerLaneSnapshotCache) get(ctx context.Context, role string, build func() *clankerLaneSnapshot) (snap *clankerLaneSnapshot, ok bool) {
	c.mu.Lock()
	if c.lanes == nil {
		c.lanes = map[string]*clankerLaneSnapshotSlot{}
	}
	slot := c.lanes[role]
	if slot == nil {
		slot = &clankerLaneSnapshotSlot{}
		c.lanes[role] = slot
	}
	now := c.clock()
	have := slot.snap
	if have != nil && now.Sub(have.builtAt) < c.effectiveTTL() {
		c.mu.Unlock()
		return have, true
	}
	building := slot.building
	if building == nil {
		building = make(chan struct{})
		slot.building = building
		go c.run(role, slot, building, build)
	}
	maxStale := c.effectiveMaxStale()
	c.mu.Unlock()

	if have != nil && now.Sub(have.builtAt) < maxStale {
		return have, true
	}
	if ctx.Err() != nil {
		// The caller is already gone: the build it started still runs for
		// the callers behind it.
		return nil, false
	}
	select {
	case <-building:
	case <-ctx.Done():
		return nil, false
	}
	c.mu.Lock()
	built := slot.snap
	c.mu.Unlock()
	if built == nil || built == have {
		// The build failed: nothing new was published, and what was there
		// is past the bound a listing may be served.
		return nil, false
	}
	return built, true
}

// run is the one build of role in flight. A build that panics publishes
// nothing and is logged: it runs outside any request, where a panic would
// otherwise end the process instead of one request.
func (c *clankerLaneSnapshotCache) run(role string, slot *clankerLaneSnapshotSlot, building chan struct{}, build func() *clankerLaneSnapshot) {
	var built *clankerLaneSnapshot
	defer func() {
		if r := recover(); r != nil {
			built = nil
			slog.Error("role-work lane snapshot build panicked; the previous snapshot stays", "role", role, "panic", r)
		}
		c.mu.Lock()
		if built != nil {
			slot.snap = built
		}
		slot.building = nil
		close(building)
		c.mu.Unlock()
	}()
	// An invalidation that lands while the build runs means the build may
	// have read the lane from before it: build once more rather than publish
	// that. One retry bounds the work; a second invalidation is left to the
	// next listing.
	for attempt := 0; attempt < clankerLaneSnapshotBuildAttempts; attempt++ {
		c.mu.Lock()
		gen := slot.gen
		c.mu.Unlock()
		started := c.clock()
		built = build()
		if built != nil {
			built.builtAt = started
		}
		c.mu.Lock()
		current := slot.gen
		c.mu.Unlock()
		if current == gen {
			break
		}
	}
}

// invalidate drops every role's snapshot, so the next listing waits for a new
// build. Called when this process changes what a lane offers in a way a
// worker acts on at once (a release that settles an item or records that
// nothing was left to push), so the releasing worker's next poll does not
// read the item it just gave back.
func (c *clankerLaneSnapshotCache) invalidate() {
	if c == nil {
		return
	}
	c.mu.Lock()
	for _, slot := range c.lanes {
		slot.snap = nil
		slot.gen++
	}
	c.mu.Unlock()
}

// laneSnapshots returns the server's shared lane snapshots. They live on the
// claim store, which is already the one per-server home of role-work lane
// state and is built on first use.
func (s *Server) laneSnapshots() *clankerLaneSnapshotCache {
	return &s.clankerLaneClaims().laneSnapshots
}

// laneBuildContext is the context a shared lane build runs under: the
// server's own, never a request's, because the build outlives the request
// that started it.
func (s *Server) laneBuildContext() context.Context {
	if s != nil && s.deps != nil && s.deps.Ctx != nil {
		return s.deps.Ctx
	}
	return context.Background()
}

// issueLaneSnapshot returns the shared snapshot of role's issue lane.
func (s *Server) issueLaneSnapshot(ctx context.Context, role string) (*clankerLaneSnapshot, bool) {
	return s.laneSnapshots().get(ctx, role, func() *clankerLaneSnapshot {
		items, withheld, actionable := s.clankerUnclaimedLane(s.laneBuildContext(), role)
		return &clankerLaneSnapshot{items: items, withheld: withheld, actionableTotal: actionable}
	})
}

// issueLanePage cuts one caller's page out of a shared snapshot. The items
// are COPIED before the claim fields are written, so the snapshot other
// callers are reading is never touched; claimed_by and claim_expires_at are
// then read from the claim store in one pass (they are as current as the
// store, whatever the snapshot's age), and a rework row a relay is fixing
// from the fix queue names that relay, read live.
//
// A stage-070 fixing row is one pull request on every fixing role's lane and
// its claim is exclusive per PR (ClaimFixingExclusive), so its holder is
// whoever holds the PR in ANY role, read live here as the lane builder reads
// it (clankerFixingLaneItems), from one liveFixClaims read per page. Stamping the caller's own role alone listed a
// PR the scanner was fixing as free on the quality lane, where the claim then
// answered `held`: the listing and the claim must not disagree. With no live
// holder the row reports the role's own lapsed record, as every other row
// does.
func (s *Server) issueLanePage(snap *clankerLaneSnapshot, role string, limit int) (items []clankerRoleWorkItem, withheld []clankerRoleWorkWithheld) {
	page := snap.items
	if limit > 0 && len(page) > limit {
		page = page[:limit]
	}
	items = make([]clankerRoleWorkItem, len(page))
	copy(items, page)
	records := s.clankerLaneClaims().claimRecords(role)
	// Read once, and only for a page that carries a fixing row.
	var fixClaims []clankerLaneClaim
	fixClaimsRead := false
	for i := range items {
		items[i].ClaimedBy, items[i].ClaimExpiresAt, items[i].residentFixer = "", time.Time{}, false
		if claim, ok := records[items[i].ClaimKey]; ok {
			items[i].ClaimedBy = claim.Holder
			items[i].ClaimExpiresAt = claim.ExpiresAt
		}
		if items[i].fixingRow {
			if !fixClaimsRead {
				fixClaims, fixClaimsRead = s.clankerLaneClaims().liveFixClaims(), true
			}
			if claim, held := laneFixClaimOn(fixClaims, items[i].Repo, items[i].Number); held {
				items[i].ClaimedBy = claim.Holder
				items[i].ClaimExpiresAt = claim.ExpiresAt
			}
		}
		if items[i].Source == clankerLaneSourceRework {
			s.markFixQueueHolders(items[i : i+1])
		}
	}
	// A PR the hive's resident fixer is working names that fixer, read live
	// like the relay above: the snapshot is up to its TTL old, and the claim
	// on such a row is refused as held (hivecommons/hive#26253).
	s.markResidentFixerHolders(items)
	s.markFixers(items)
	withheld = snap.withheld
	if len(withheld) > clankerLaneWorkMaxLimit {
		withheld = withheld[:clankerLaneWorkMaxLimit]
	}
	// An issue a relay is working from task selection names that relay, read
	// live (hivecommons/hive#26157). The withheld rows are copied first: the
	// snapshot's own are shared and never written.
	withheld = append([]clankerRoleWorkWithheld(nil), withheld...)
	s.markRelayIssueHolders(items, withheld)
	return items, withheld
}

// claimRecords returns every claim record the ledger holds for role, live or
// lapsed, keyed by claim key: claimRecord for a whole lane page in one
// ledger read and one lock, instead of one of each per item.
func (st *clankerLaneClaimStore) claimRecords(role string) map[string]clankerLaneClaim {
	if st == nil {
		return nil
	}
	role = normalizeAgentRole(role)
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshIfChangedLocked()
	out := make(map[string]clankerLaneClaim, len(st.claims))
	for key, claim := range st.claims {
		if normalizeAgentRole(claim.Role) == role {
			out[key] = claim
		}
	}
	return out
}

// writeLaneSnapshotUnavailable answers a listing that has no snapshot to
// serve: 503 with Retry-After, so a worker polls again instead of reading an
// empty lane as "nothing to do".
func writeLaneSnapshotUnavailable(w http.ResponseWriter, role string) {
	w.Header().Set("Retry-After", strconv.Itoa(clankerLaneSnapshotRetryAfterS))
	jsonError(w, "the "+role+" lane is being rebuilt and no recent snapshot is available: retry shortly", http.StatusServiceUnavailable)
}
