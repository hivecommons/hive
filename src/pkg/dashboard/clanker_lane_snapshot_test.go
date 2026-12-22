package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
)

// The shared lane snapshot suite (hivecommons/hive#26060). Measured on a
// hosted hive on 2026-12-22: every listing of the scanner lane built the
// whole lane for itself, a pool of workers listed it together, and past about
// 240 open issues and 130 open pull requests the listing no longer answered
// inside a worker's 15 second limit.

// laneSnapshotTestWait bounds every wait on a goroutine in this file, so a
// broken cache fails the test instead of hanging it.
const laneSnapshotTestWait = 10 * time.Second

// laneSnapshotTestClock is a clock a test moves by hand.
type laneSnapshotTestClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *laneSnapshotTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *laneSnapshotTestClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// laneSnapshotTestBuilder counts builds and labels each snapshot with its
// build number (one withheld row whose Number is the build's ordinal). While
// gate is non-nil a build blocks until it is closed.
type laneSnapshotTestBuilder struct {
	builds  atomic.Int64
	started chan struct{}
	gate    chan struct{}
}

func (b *laneSnapshotTestBuilder) build() *clankerLaneSnapshot {
	n := int(b.builds.Add(1))
	if b.started != nil {
		b.started <- struct{}{}
	}
	if b.gate != nil {
		<-b.gate
	}
	return &clankerLaneSnapshot{withheld: []clankerRoleWorkWithheld{{Number: n}}}
}

// laneSnapshotBuildNumber reads the ordinal a test builder stamped.
func laneSnapshotBuildNumber(t *testing.T, snap *clankerLaneSnapshot) int {
	t.Helper()
	if snap == nil || len(snap.withheld) != 1 {
		t.Fatalf("snapshot is not a test builder's: %+v", snap)
	}
	return snap.withheld[0].Number
}

// laneSnapshotWaitIdle waits until the build of role that is running, if
// any, has ended: it waits on the build's own channel.
func laneSnapshotWaitIdle(t *testing.T, c *clankerLaneSnapshotCache, role string) {
	t.Helper()
	c.mu.Lock()
	var building chan struct{}
	if slot := c.lanes[role]; slot != nil {
		building = slot.building
	}
	c.mu.Unlock()
	if building == nil {
		return
	}
	select {
	case <-building:
	case <-time.After(laneSnapshotTestWait):
		t.Fatal("lane snapshot build did not finish")
	}
}

// TestLaneSnapshotConcurrentCallersShareOneBuild: callers that arrive while
// the first build runs all get that build's snapshot. Before the fix each of
// them built the lane for itself.
func TestLaneSnapshotConcurrentCallersShareOneBuild(t *testing.T) {
	const callers = 32
	cache := &clankerLaneSnapshotCache{}
	builder := &laneSnapshotTestBuilder{started: make(chan struct{}, callers), gate: make(chan struct{})}

	results := make(chan *clankerLaneSnapshot, callers)
	for i := 0; i < callers; i++ {
		go func() {
			snap, ok := cache.get(context.Background(), "scanner", builder.build)
			if !ok {
				snap = nil
			}
			results <- snap
		}()
	}
	select {
	case <-builder.started:
	case <-time.After(laneSnapshotTestWait):
		t.Fatal("no build started")
	}
	// Every caller is now either waiting on the one build or about to be.
	close(builder.gate)
	var first *clankerLaneSnapshot
	for i := 0; i < callers; i++ {
		select {
		case snap := <-results:
			if snap == nil {
				t.Fatal("a caller was refused while a build was running")
			}
			if first == nil {
				first = snap
			}
			if snap != first {
				t.Fatal("two callers were served different snapshots of one build")
			}
		case <-time.After(laneSnapshotTestWait):
			t.Fatal("a caller never returned")
		}
	}
	if got := builder.builds.Load(); got != 1 {
		t.Fatalf("%d concurrent callers ran %d builds, want exactly 1", callers, got)
	}
	// A second role has its own lane and its own build.
	if _, ok := cache.get(context.Background(), "strategist", builder.build); !ok {
		t.Fatal("second role refused")
	}
	if got := builder.builds.Load(); got != 2 {
		t.Fatalf("a second role's lane must be built separately: %d builds, want 2", got)
	}
}

// TestLaneSnapshotStalenessBound pins how old a served snapshot can be:
// inside the TTL it is served with no build; past the TTL it is served once
// more while exactly one rebuild runs; past the stale bound it is never
// served, and the caller waits for the build instead.
func TestLaneSnapshotStalenessBound(t *testing.T) {
	const (
		ttl      = 5 * time.Second
		maxStale = 30 * time.Second
	)
	clock := &laneSnapshotTestClock{now: time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)}
	cache := &clankerLaneSnapshotCache{ttl: ttl, maxStale: maxStale, now: clock.Now}
	builder := &laneSnapshotTestBuilder{}
	get := func() *clankerLaneSnapshot {
		t.Helper()
		snap, ok := cache.get(context.Background(), "scanner", builder.build)
		if !ok {
			t.Fatal("no snapshot served")
		}
		return snap
	}

	start := clock.Now()
	first := get()
	if n := laneSnapshotBuildNumber(t, first); n != 1 {
		t.Fatalf("first call served build %d, want 1", n)
	}
	if !first.builtAt.Equal(start) {
		t.Fatalf("builtAt = %v, want the build's start %v", first.builtAt, start)
	}

	// Just inside the TTL: the same snapshot, and no build.
	clock.Advance(ttl - time.Nanosecond)
	if snap := get(); snap != first || builder.builds.Load() != 1 {
		t.Fatalf("inside the TTL the snapshot must be reused: builds=%d", builder.builds.Load())
	}

	// At the TTL: the old snapshot answers this caller at once, and one
	// rebuild starts behind it. A second caller in the same instant does not
	// start another.
	clock.Advance(time.Nanosecond)
	builder.started = make(chan struct{}, 4)
	builder.gate = make(chan struct{})
	if snap := get(); snap != first {
		t.Fatal("a snapshot younger than the stale bound must be served while its rebuild runs")
	}
	select {
	case <-builder.started:
	case <-time.After(laneSnapshotTestWait):
		t.Fatal("an expired snapshot did not start a rebuild")
	}
	if snap := get(); snap != first {
		t.Fatal("a second caller during the rebuild must be served the same snapshot")
	}
	if got := builder.builds.Load(); got != 2 {
		t.Fatalf("one rebuild must be in flight, not %d builds", got-1)
	}

	// Past the stale bound with the rebuild still running: the old snapshot
	// must NOT be served. The caller waits and gets the new one.
	clock.Advance(maxStale)
	waited := make(chan *clankerLaneSnapshot, 1)
	go func() {
		snap, _ := cache.get(context.Background(), "scanner", builder.build)
		waited <- snap
	}()
	select {
	case snap := <-waited:
		t.Fatalf("a snapshot past the stale bound was served (build %d) instead of waiting", laneSnapshotBuildNumber(t, snap))
	case <-time.After(50 * time.Millisecond):
	}
	close(builder.gate)
	select {
	case snap := <-waited:
		if n := laneSnapshotBuildNumber(t, snap); n != 2 {
			t.Fatalf("the waiting caller got build %d, want the rebuild (2)", n)
		}
	case <-time.After(laneSnapshotTestWait):
		t.Fatal("the waiting caller never returned")
	}
	if got := builder.builds.Load(); got != 2 {
		t.Fatalf("builds = %d, want 2: at most one build per TTL", got)
	}
}

// TestLaneSnapshotWaiterGivesUpWithItsContext: a caller with nothing to be
// served does not outwait its own request, and the build it started still
// completes for the callers behind it.
func TestLaneSnapshotWaiterGivesUpWithItsContext(t *testing.T) {
	cache := &clankerLaneSnapshotCache{}
	builder := &laneSnapshotTestBuilder{started: make(chan struct{}, 2), gate: make(chan struct{})}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool, 1)
	go func() {
		_, ok := cache.get(ctx, "scanner", builder.build)
		done <- ok
	}()
	select {
	case <-builder.started:
	case <-time.After(laneSnapshotTestWait):
		t.Fatal("no build started")
	}
	cancel()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("a cancelled caller was served a snapshot that does not exist")
		}
	case <-time.After(laneSnapshotTestWait):
		t.Fatal("a cancelled caller kept waiting for the build")
	}
	// A caller that arrives already cancelled is refused without waiting.
	if _, ok := cache.get(ctx, "scanner", builder.build); ok {
		t.Fatal("an already cancelled caller was served")
	}
	close(builder.gate)
	laneSnapshotWaitIdle(t, cache, "scanner")
	snap, ok := cache.get(context.Background(), "scanner", builder.build)
	if !ok || laneSnapshotBuildNumber(t, snap) != 1 || builder.builds.Load() != 1 {
		t.Fatalf("the abandoned build must still publish: ok=%v builds=%d", ok, builder.builds.Load())
	}
}

// TestLaneSnapshotBuildPanicIsContained: a build that panics ends no process
// and publishes nothing. A caller with no snapshot is refused; a caller with
// a recent one keeps it; the next build is free to run.
func TestLaneSnapshotBuildPanicIsContained(t *testing.T) {
	const ttl = 5 * time.Second
	clock := &laneSnapshotTestClock{now: time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)}
	cache := &clankerLaneSnapshotCache{ttl: ttl, now: clock.Now}
	panics := func() *clankerLaneSnapshot { panic("lane build failed") }

	if _, ok := cache.get(context.Background(), "scanner", panics); ok {
		t.Fatal("a failed first build was served as a snapshot")
	}
	builder := &laneSnapshotTestBuilder{}
	good, ok := cache.get(context.Background(), "scanner", builder.build)
	if !ok {
		t.Fatal("the build after a panic did not run: the failed build left the lane locked")
	}

	clock.Advance(ttl)
	if snap, ok := cache.get(context.Background(), "scanner", panics); !ok || snap != good {
		t.Fatal("a recent snapshot must still be served when its rebuild fails")
	}
	laneSnapshotWaitIdle(t, cache, "scanner")
	if snap, ok := cache.get(context.Background(), "scanner", builder.build); !ok || snap != good {
		t.Fatal("a failed rebuild must leave the previous snapshot in place")
	}
	laneSnapshotWaitIdle(t, cache, "scanner")

	// Past the stale bound a failed rebuild leaves nothing to serve.
	clock.Advance(clankerLaneSnapshotMaxStale)
	if _, ok := cache.get(context.Background(), "scanner", panics); ok {
		t.Fatal("a snapshot past the stale bound was served after its rebuild failed")
	}
}

// TestLaneSnapshotInvalidationDuringBuild: a build the lane changed under
// does not publish what it read; it builds once more. A lane that keeps
// changing is bounded at clankerLaneSnapshotBuildAttempts passes.
func TestLaneSnapshotInvalidationDuringBuild(t *testing.T) {
	cache := &clankerLaneSnapshotCache{}
	var builds atomic.Int64
	invalidateFirst := func() *clankerLaneSnapshot {
		n := int(builds.Add(1))
		if n == 1 {
			cache.invalidate()
		}
		return &clankerLaneSnapshot{withheld: []clankerRoleWorkWithheld{{Number: n}}}
	}
	snap, ok := cache.get(context.Background(), "scanner", invalidateFirst)
	if !ok || laneSnapshotBuildNumber(t, snap) != 2 {
		t.Fatalf("a build invalidated while it ran must be rebuilt before it is served: ok=%v builds=%d", ok, builds.Load())
	}

	cache = &clankerLaneSnapshotCache{}
	builds.Store(0)
	invalidateAlways := func() *clankerLaneSnapshot {
		n := int(builds.Add(1))
		cache.invalidate()
		return &clankerLaneSnapshot{withheld: []clankerRoleWorkWithheld{{Number: n}}}
	}
	if _, ok := cache.get(context.Background(), "scanner", invalidateAlways); !ok {
		t.Fatal("a lane that keeps changing must still be served")
	}
	if got := builds.Load(); got != clankerLaneSnapshotBuildAttempts {
		t.Fatalf("builds = %d, want the bound %d", got, clankerLaneSnapshotBuildAttempts)
	}

	// invalidate on a nil cache is a no-op, not a crash.
	(*clankerLaneSnapshotCache)(nil).invalidate()
}

// TestRoleWorkConcurrentListingsBuildTheLaneOnce is the fleet's polling round
// through the real handler at the measured size: 32 workers list the scanner
// lane together and the admission ladder's forge reads are those of ONE
// build, not 32.
func TestRoleWorkConcurrentListingsBuildTheLaneOnce(t *testing.T) {
	s, forge := laneBenchServer(t, 0)
	// What one build reads, measured on the unshared builder.
	s.clankerUnclaimedItems(context.Background(), "scanner", 0)
	perBuild := forge.Load()
	if perBuild == 0 {
		t.Fatal("fixture has no issue inside the owner grace: the test would prove nothing")
	}
	forge.Store(0)

	responses := make(chan clankerRoleWorkResponse, laneBenchWorkers)
	laneBenchRound(func() { responses <- laneBenchList(t, s, laneBenchLogin, "scanner") })
	close(responses)
	if got := forge.Load(); got != perBuild {
		t.Fatalf("%d concurrent listings made %d forge reads, want one build's %d", laneBenchWorkers, got, perBuild)
	}
	var builtAt time.Time
	for resp := range responses {
		if resp.LaneSnapshotAt.IsZero() {
			t.Fatal("an issue lane page must say when its snapshot was built (lane_snapshot_at)")
		}
		if builtAt.IsZero() {
			builtAt = resp.LaneSnapshotAt
		}
		if !resp.LaneSnapshotAt.Equal(builtAt) {
			t.Fatalf("two listings of one round came from different snapshots: %v and %v", builtAt, resp.LaneSnapshotAt)
		}
		if resp.OfferableTotal == 0 || len(resp.Items) == 0 {
			t.Fatalf("empty page from a full lane: %+v", resp)
		}
	}
	// A listing inside the TTL reads nothing more.
	laneBenchList(t, s, laneBenchLogin, "scanner")
	if got := forge.Load(); got != perBuild {
		t.Fatalf("a listing inside the TTL rebuilt the lane: %d forge reads, want %d", got, perBuild)
	}
}

// laneSnapshotTestIssues are three scanner-band issues.
func laneSnapshotTestIssues() []map[string]any {
	issues := make([]map[string]any, 0, 3)
	for n := 1; n <= 3; n++ {
		issues = append(issues, map[string]any{
			"number": float64(n), "title": "bug " + strconv.Itoa(n), "age_minutes": float64(100 - n),
			"labels": []any{"stage/010-actionable"},
		})
	}
	return issues
}

func laneSnapshotTestNumbers(resp clankerRoleWorkResponse) map[int]clankerRoleWorkItem {
	out := map[int]clankerRoleWorkItem{}
	for _, it := range resp.Items {
		out[it.Number] = it
	}
	return out
}

// TestRoleWorkClaimRefusedForItemThatLeftTheLane: the listing may be served
// from a snapshot that still shows an item; the claim is decided against
// current state and refuses it.
func TestRoleWorkClaimRefusedForItemThatLeftTheLane(t *testing.T) {
	s := roleWorkTestServer(t, laneSnapshotTestIssues()...)
	before := readLane(t, s, "alice")
	if _, listed := laneSnapshotTestNumbers(before)[2]; !listed {
		t.Fatalf("issue 2 not listed: %+v", before.Items)
	}

	// Issue 2 leaves the lane (closed, or claimed elsewhere): the next status
	// snapshot no longer carries it.
	issues := laneSnapshotTestIssues()
	setStatusIssues(s, issues[0], issues[2])

	// The snapshot is younger than its TTL, so the listing still shows it.
	stale := readLane(t, s, "alice")
	if !stale.LaneSnapshotAt.Equal(before.LaneSnapshotAt) {
		t.Fatalf("the listing was rebuilt inside the TTL: %v then %v", before.LaneSnapshotAt, stale.LaneSnapshotAt)
	}
	if _, listed := laneSnapshotTestNumbers(stale)[2]; !listed {
		t.Fatal("precondition: the shared snapshot should still list issue 2")
	}

	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 2})
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode claim: %v", err)
	}
	if rec.Code != http.StatusConflict || out["status"] != "not_in_lane" {
		t.Fatalf("claim of an item that left the lane = %d %v, want 409 not_in_lane", rec.Code, out)
	}
	if _, held := s.clankerLaneClaims().liveClaim("scanner", "myorg/repo1", 2); held {
		t.Fatal("a refused claim left a claim record")
	}

	// An item still in the lane is claimable, and the listing names its
	// holder at once: claimed_by is read per request, not from the snapshot.
	rec = roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 1, "instance": "worker-1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("claim of a lane item = %d: %s", rec.Code, rec.Body.String())
	}
	after := readLane(t, s, "alice")
	if !after.LaneSnapshotAt.Equal(before.LaneSnapshotAt) {
		t.Fatal("a claim must not rebuild the lane")
	}
	item := laneSnapshotTestNumbers(after)[1]
	if item.ClaimedBy != "alice#worker-1" || !item.ClaimExpiresAt.After(time.Now()) {
		t.Fatalf("claimed_by = %q expires %v, want the live holder from a snapshot built before the claim", item.ClaimedBy, item.ClaimExpiresAt)
	}
	if other := laneSnapshotTestNumbers(after)[3]; other.ClaimedBy != "" {
		t.Fatalf("an unclaimed item names a holder: %q", other.ClaimedBy)
	}

	// The release frees the row on the next listing, again with no rebuild.
	rec = roleWorkPost(t, s, "/api/contribute/role-work/release", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 1, "instance": "worker-1", "reason": "no_head"})
	if rec.Code != http.StatusOK {
		t.Fatalf("release = %d: %s", rec.Code, rec.Body.String())
	}
	freed := readLane(t, s, "alice")
	if item := laneSnapshotTestNumbers(freed)[1]; item.ClaimedBy != "" || !item.ClaimExpiresAt.IsZero() {
		t.Fatalf("a released item still names its holder: %q %v", item.ClaimedBy, item.ClaimExpiresAt)
	}
	if !freed.LaneSnapshotAt.Equal(before.LaneSnapshotAt) {
		t.Fatal("a release with no pushed head must not rebuild the lane")
	}
}

// TestRoleWorkSettlingReleaseRebuildsTheLane: a release that pushed a head
// takes the item out of the lane, and the releasing worker's next listing
// must not read it back from the snapshot built before the push.
func TestRoleWorkSettlingReleaseRebuildsTheLane(t *testing.T) {
	s := roleWorkTestServer(t, laneSnapshotTestIssues()...)
	before := readLane(t, s, "alice")
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 3})
	if rec.Code != http.StatusOK {
		t.Fatalf("claim = %d: %s", rec.Code, rec.Body.String())
	}
	rec = roleWorkPost(t, s, "/api/contribute/role-work/release", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 3, "reason": "head_pushed", "head_sha": "abc123"})
	if rec.Code != http.StatusOK {
		t.Fatalf("release = %d: %s", rec.Code, rec.Body.String())
	}
	after := readLane(t, s, "alice")
	if _, listed := laneSnapshotTestNumbers(after)[3]; listed {
		t.Fatal("an item released after a push was offered again from the old snapshot")
	}
	if !after.LaneSnapshotAt.After(before.LaneSnapshotAt) {
		t.Fatalf("the settling release did not rebuild the lane: %v then %v", before.LaneSnapshotAt, after.LaneSnapshotAt)
	}
}

// TestRoleWorkPerCallerAnswerIsNotShared: the snapshot is the same for every
// caller of a role, and nothing a caller is owed or refused individually
// rides in it. A caller with no grant is refused while a snapshot is warm, a
// caller's page limit and capacity are its own, and building one caller's
// page never writes the snapshot another caller reads.
func TestRoleWorkPerCallerAnswerIsNotShared(t *testing.T) {
	s := roleWorkTestServer(t, laneSnapshotTestIssues()...)
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "mallory", ContributorID: "c-mallory", TrustTier: "trusted",
	})
	// alice's relay advertises fan-out; nobody else's does.
	hub := s.contributeHub
	hub.mu.Lock()
	hub.connections["test-alice-fanout"] = &ContributorConnection{
		profile:      &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"},
		capabilities: &ContributorCapabilities{ParallelSessions: 3},
	}
	hub.mu.Unlock()
	cfg := s.deps.Config
	cfg.Hub.ClankerAgentGrants = append(cfg.Hub.ClankerAgentGrants, config.ClankerAgentGrant{Login: "bob", Role: "scanner"})
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "bob", ContributorID: "c-bob", TrustTier: "trusted",
	})

	alice := readLane(t, s, "alice")
	if alice.Capacity != 3 || len(alice.Items) != 3 {
		t.Fatalf("alice: capacity %d items %d, want 3 and 3", alice.Capacity, len(alice.Items))
	}

	// mallory holds no grant: the warm snapshot must not answer for her.
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", "mallory")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("an ungranted caller got %d from a warm snapshot, want 403: %s", rec.Code, rec.Body.String())
	}
	// And an unidentified caller gets nothing at all.
	if rec := roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("an unidentified caller got %d, want 401", rec.Code)
	}

	// bob reads the SAME snapshot with his own limit and his own capacity.
	rec = roleWorkGet(t, s, "/api/contribute/role-work?role=scanner&limit=1", "bob")
	if rec.Code != http.StatusOK {
		t.Fatalf("bob = %d: %s", rec.Code, rec.Body.String())
	}
	var bob clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &bob); err != nil {
		t.Fatalf("decode bob: %v", err)
	}
	if !bob.LaneSnapshotAt.Equal(alice.LaneSnapshotAt) {
		t.Fatal("precondition: bob should be served alice's snapshot")
	}
	if bob.Capacity != 1 {
		t.Fatalf("bob's capacity = %d, want his own 1, not alice's 3", bob.Capacity)
	}
	if len(bob.Items) != 1 || bob.Limit != 1 || bob.OfferableTotal != 3 {
		t.Fatalf("bob: items %d limit %d offerable %d, want a page of 1 out of 3", len(bob.Items), bob.Limit, bob.OfferableTotal)
	}

	// A page built with a live claim on it leaves the shared snapshot
	// untouched: the holder is written to the caller's copy.
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "bob",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 1}); rec.Code != http.StatusOK {
		t.Fatalf("bob's claim = %d: %s", rec.Code, rec.Body.String())
	}
	held := readLane(t, s, "alice")
	if laneSnapshotTestNumbers(held)[1].ClaimedBy != "bob" {
		t.Fatalf("alice does not see bob's claim: %+v", laneSnapshotTestNumbers(held)[1])
	}
	snap, ok := s.issueLaneSnapshot(context.Background(), "scanner")
	if !ok {
		t.Fatal("no snapshot")
	}
	for _, it := range snap.items {
		if it.ClaimedBy != "" || !it.ClaimExpiresAt.IsZero() {
			t.Fatalf("building a page wrote the shared snapshot: item %d claimed_by %q", it.Number, it.ClaimedBy)
		}
	}
}

// TestRoleWorkListingWithoutSnapshotAnswers503: a caller that cannot be
// served (it gave up before the first build finished) is told to retry, with
// Retry-After, rather than handed an empty lane that reads as "no work".
func TestRoleWorkListingWithoutSnapshotAnswers503(t *testing.T) {
	s := roleWorkTestServer(t, laneSnapshotTestIssues()...)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodGet, "/api/contribute/role-work?role=scanner", nil).WithContext(ctx)
	req.Header.Set("X-Hive-User", "alice")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Retry-After"); got != strconv.Itoa(clankerLaneSnapshotRetryAfterS) {
		t.Fatalf("Retry-After = %q, want %d", got, clankerLaneSnapshotRetryAfterS)
	}
	// The build the refused caller started still serves the next one.
	laneSnapshotWaitIdle(t, s.laneSnapshots(), "scanner")
	if resp := readLane(t, s, "alice"); len(resp.Items) != 3 {
		t.Fatalf("the next caller got %d items, want 3", len(resp.Items))
	}
}

// TestClaimRecordsReadsOneRoleInOnePass: claimRecords is claimRecord for a
// whole page, live and lapsed records alike, and only the asked role's.
func TestClaimRecordsReadsOneRoleInOnePass(t *testing.T) {
	st := newClankerLaneClaimStore()
	base := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	st.now = func() time.Time { return base }
	st.Claim("scanner", "myorg/repo1", 1, string(clankerLaneIssues), "alice#w1")
	st.Claim("scanner", "MyOrg/Repo1", 2, string(clankerLaneIssues), "alice#w2")
	st.Claim("reviewer", "myorg/repo1", 1, string(clankerLaneReviewQueue), "bob")

	got := st.claimRecords(" Scanner ")
	if len(got) != 2 {
		t.Fatalf("scanner records = %d, want 2: %+v", len(got), got)
	}
	for number, holder := range map[int]string{1: "alice#w1", 2: "alice#w2"} {
		want, _ := st.claimRecord("scanner", "myorg/repo1", number)
		rec, ok := got[clankerLaneClaimKey("scanner", "myorg/repo1", number)]
		if !ok || rec != want || rec.Holder != holder {
			t.Fatalf("record %d = %+v (ok=%v), want claimRecord's %+v", number, rec, ok, want)
		}
	}
	// A lapsed record is still a record: the row shows its past expiry.
	base = base.Add(st.claimTTL() + time.Minute)
	if lapsed := st.claimRecords("scanner"); len(lapsed) != 2 {
		t.Fatalf("lapsed records must still be reported, got %d", len(lapsed))
	}
	if (*clankerLaneClaimStore)(nil).claimRecords("scanner") != nil {
		t.Fatal("a nil store has no records")
	}
}

// TestLaneBuildContextIsTheServersNotTheRequests: a shared build outlives the
// request that started it, so it runs under the server's context.
func TestLaneBuildContextIsTheServersNotTheRequests(t *testing.T) {
	s := roleWorkTestServer(t, laneSnapshotTestIssues()...)
	type ctxKey struct{}
	serverCtx := context.WithValue(context.Background(), ctxKey{}, "server")
	s.deps.Ctx = serverCtx
	if got := s.laneBuildContext(); got != serverCtx {
		t.Fatalf("laneBuildContext = %v, want the server's context", got)
	}
	s.deps.Ctx = nil
	if got := s.laneBuildContext(); got != context.Background() {
		t.Fatalf("laneBuildContext with no server context = %v, want context.Background()", got)
	}
}

// TestIssueLanePageReadsHoldersLive: the holder on a page comes from the
// claim ledger and the fix queue at the time of the request, never from the
// snapshot: a holder the snapshot's build recorded is dropped, a rework row a
// relay is fixing from the fix queue names that relay, an issue row is not
// asked about the fix queue, and the shared snapshot is not written.
func TestIssueLanePageReadsHoldersLive(t *testing.T) {
	s, hub := oneFixerTestServer(t)
	c := fixConn(hub, oneFixerRelay, fixCaps(capFixPRInterrupt), time.Now())
	oneFixerEnqueue(t, hub, oneFixerPR)
	if msg := hub.dispatchFixes([]*ContributorConnection{c}, false); msg == nil {
		t.Fatal("relay dispatch refused")
	}
	relay := oneFixerRelay + "#" + c.connID
	key := func(n int) string { return clankerLaneClaimKey("scanner", oneFixerRepo, n) }
	snap := &clankerLaneSnapshot{items: []clankerRoleWorkItem{
		// An ISSUE row that shares the dispatched pull request's number: the
		// fix queue's holder belongs to rework rows only.
		{Source: clankerLaneSourceIssue, Role: "scanner", Repo: oneFixerRepo, Number: oneFixerPR, ClaimKey: "issue-row"},
		{Source: clankerLaneSourceRework, Role: "scanner", Repo: oneFixerRepo, Number: oneFixerPR, ClaimKey: key(oneFixerPR)},
		// A holder left in the snapshot by its build must not reach a page.
		{Source: clankerLaneSourceRework, Role: "scanner", Repo: oneFixerRepo, Number: oneFixerOther, ClaimKey: key(oneFixerOther),
			ClaimedBy: "snapshot-holder", ClaimExpiresAt: time.Now().Add(time.Hour)},
	}}
	items, withheld := s.issueLanePage(snap, "scanner", 0)
	if len(items) != 3 || len(withheld) != 0 {
		t.Fatalf("page = %d items %d withheld, want 3 and 0", len(items), len(withheld))
	}
	if items[0].ClaimedBy != "" {
		t.Fatalf("an issue row names the fix queue's holder %q", items[0].ClaimedBy)
	}
	if items[1].ClaimedBy != relay || !items[1].ClaimExpiresAt.After(time.Now()) {
		t.Fatalf("rework row = %q until %v, want the relay %q", items[1].ClaimedBy, items[1].ClaimExpiresAt, relay)
	}
	if items[2].ClaimedBy != "" || !items[2].ClaimExpiresAt.IsZero() {
		t.Fatalf("a holder the ledger does not record was served from the snapshot: %q", items[2].ClaimedBy)
	}
	if snap.items[1].ClaimedBy != "" || snap.items[2].ClaimedBy != "snapshot-holder" {
		t.Fatalf("building a page wrote the shared snapshot: %+v", snap.items)
	}
	// A page limit cuts the items, not the snapshot.
	if one, _ := s.issueLanePage(snap, "scanner", 1); len(one) != 1 || len(snap.items) != 3 {
		t.Fatalf("limit 1 gave %d items and left %d in the snapshot", len(one), len(snap.items))
	}
}

// TestRoleWorkNoWorkOutcomeRebuildsTheLane: a worker that reports nothing to
// push on a head must not be offered that head again from the snapshot built
// before its report.
func TestRoleWorkNoWorkOutcomeRebuildsTheLane(t *testing.T) {
	s := noWorkLaneTestServer(t)
	s.contributeHub.fixQueue().Enqueue("", fixqueue.Item{
		Repo: "hivecommons/hive", Number: 25813, HeadSHA: "bbb", Title: "conflicting",
		Cause: fixqueue.Cause{Signature: "check-failing:b"},
	})
	list := func() clankerRoleWorkResponse {
		t.Helper()
		rec := roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", "alice")
		if rec.Code != http.StatusOK {
			t.Fatalf("role-work = %d: %s", rec.Code, rec.Body.String())
		}
		var resp clankerRoleWorkResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode lane: %v", err)
		}
		return resp
	}
	before := list()
	if _, offered := laneSnapshotTestNumbers(before)[25813]; !offered {
		t.Fatalf("precondition: #25813 should be offered: %+v", before.Items)
	}
	if !s.clankerLaneClaims().recordNoWork("hivecommons/hive", 25813, clankerLaneNoWork{HeadSHA: "bbb", Outcome: clankerLaneOutcomeNoWorkNeeded}) {
		t.Fatal("outcome not recorded")
	}
	after := list()
	if _, offered := laneSnapshotTestNumbers(after)[25813]; offered {
		t.Fatal("a head with a recorded nothing-to-push outcome was offered again from the old snapshot")
	}
	found := false
	for _, w := range after.Withheld {
		found = found || (w.Number == 25813 && w.Reason == withheldReasonPRNoWorkNeeded)
	}
	if !found {
		t.Fatalf("#25813 is not withheld as %s: %+v", withheldReasonPRNoWorkNeeded, after.Withheld)
	}
}
