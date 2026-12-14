package dashboard

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/forgestate"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Per-contributor capacity, in-flight items and new-vs-rework on the fleet
// snapshot (hivecommons/hive#12502).
//
// The operator asked to see, on each row of "Connected contributor agents":
// (a) the relay's parallel capacity, (b) every work item in flight when that
// capacity is above 1, and (c) whether each item is NEW work or REWORK of one
// of the contributor's own red PRs — "so I can see whether the clankers are
// getting the rework our labels claim they should get". Most state comes from
// what the hub already holds (connection tasks, the fix scheduler behind stage
// 072, the stage-label store, the open-PR index and forge cache); when neither
// the open-PR index nor the forge cache knows whether a candidate is still
// open, a bounded, cached GitHub check resolves it, and PRs whose state
// remains unknown are omitted rather than shown as awaiting rework (#23893).

const (
	// FleetWorkKindNew marks an in-flight item that is a fresh issue claim or
	// any other task that is not repair of the contributor's own PR.
	FleetWorkKindNew = "new"
	// FleetWorkKindRework marks an in-flight item that repairs one of the
	// contributor's own PRs: a `fix-pr` task, or a task whose target the stage
	// store has in a repair stage (fixing / needs-author / returned-to-contributor /
	// adopted-by-hive).
	FleetWorkKindRework = "rework"
)

// FleetInFlightItem is one work item a connected contributor is running.
type FleetInFlightItem struct {
	TaskID string `json:"task_id"`
	// Kind is "new" or "rework" (FleetWorkKind*).
	Kind string `json:"kind"`
	// TaskKind is the task_assign kind ("issue", "fix-pr", "pr-review", ...).
	TaskKind string `json:"task_kind,omitempty"`
	Repo     string `json:"repo,omitempty"`
	Number   int    `json:"number,omitempty"`
	Title    string `json:"title,omitempty"`
	URL      string `json:"url,omitempty"`
	// Stage is the item's stage label as the store last observed it (e.g.
	// "stage/072-returned-to-contributor"); empty when unknown.
	Stage string `json:"stage,omitempty"`
	// Mode is the fix-pr dispatch mode (spawn / preempt / boundary); empty
	// for a primary task.
	Mode      string `json:"mode,omitempty"`
	StartedAt string `json:"started_at,omitempty"`
}

// FleetReworkPR is one of the contributor's OPEN PRs waiting in stage 072
// that has not been dispatched to them.
type FleetReworkPR struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Title  string `json:"title,omitempty"`
	URL    string `json:"url,omitempty"`
	Stage  string `json:"stage,omitempty"`
	// Since is when the PR entered stage 072 (or was queued), RFC3339.
	Since string `json:"since,omitempty"`
	// Cause is the failing check / review ask, when the fix queue knows it.
	Cause string `json:"cause,omitempty"`
	// State is "adopting (contributor offline)" while the connection is
	// stale and the nudge went unanswered (hivecommons/hive#12436). A PR
	// stage 074 already took over is not the contributor's any more and is
	// not listed at all.
	State string `json:"state,omitempty"`
}

const (
	FleetReworkStateAdopting = "adopting (contributor offline)"
	// FleetReworkStateAdopted names the hand-off in logs and tests; such a
	// PR no longer appears on the contributor's card.
	FleetReworkStateAdopted = "adopted by hive"
)

// Why a queued fix is not on its way to the relay (FleetRework.PendingReworkBlocked).
const (
	FleetReworkBlockedOffline    = "relay offline: no heartbeat within the presence window; the hive adopts the PR if the nudge stays unanswered"
	FleetReworkBlockedNoFixPR    = "relay does not accept fix-pr tasks (no fix_pr_interrupt_v1 capability); the PR only gets a GitHub comment"
	FleetReworkBlockedScope      = "relay's repository scope is not acknowledged (%s); the task boundary serves nothing until it is"
	FleetReworkBlockedOrphan     = "earlier fix dispatch %s is still booked in flight on a dropped connection; released at the relay's next ready"
	FleetReworkBlockedBackoff    = "retry backoff until %s after %d failed dispatch(es)"
	FleetReworkBlockedFocus      = "primary task protected by the focus window until %s; served at the next task boundary"
	FleetReworkBlockedSlotsBusy  = "all %d fix slot(s) busy"
	FleetReworkBlockedAwaitReady = "waiting for the relay's next ready (fixes are served before new work)"
	FleetReworkBlockedNotQueued  = "not in this hub's fix queue; queued when the stage engine re-nudges"
	// FleetReworkBlockedLostDelivery: the PR lost its fix-queue delivery
	// (hub restart, revoked or dropped dispatch) and is requeued at the
	// relay's next ready (hivecommons/hive#21890).
	FleetReworkBlockedLostDelivery = "not in this hub's fix queue; requeued at the relay's next ready"
	// FleetReworkBlockedNotQueuedDue: the requeue budget is spent (or the
	// relay gave up), so the stage engine's re-nudge takes over.
	FleetReworkBlockedNotQueuedDue = "not in this hub's fix queue after repeated failed deliveries; queued when the stage engine re-nudges at %s, or sooner on a new push or an operator reroute"
	fleetReworkBlockedIdleReasonFm = "%s; relay last reported idle: %s"
)

// FleetRework is the per-contributor rework view spliced onto FleetClanker.
type FleetRework struct {
	// ParallelCapacity is the total number of sessions the relay may run
	// (primary + fix sub-sessions) once `parallel_sessions` is advertised and
	// clamped by contribute.max_parallel_fixes; 1 for a relay that understands
	// fix-pr but runs a single session (preempt). 0 = the relay advertised
	// neither, so the hub can only comment on GitHub.
	ParallelCapacity int `json:"parallel_capacity"`
	// FixMode is how a stage-072 fix reaches this relay: "spawn" or "preempt".
	FixMode string `json:"fix_mode,omitempty"`
	// InFlight lists every item this connection is working: the primary task
	// plus any fix-pr tasks running beside / instead of it.
	InFlight []FleetInFlightItem `json:"in_flight,omitempty"`
	// FixQueueDepth is how many open red PRs wait in the contributor's fix queue.
	FixQueueDepth int `json:"fix_queue_depth"`
	// PendingRework counts the contributor's OPEN PRs in
	// stage/072-returned-to-contributor that have NOT been dispatched to them
	// (fix queue ∪ stage store, minus in-flight, minus anything merged,
	// closed, adopted by the hive or no longer observed by the stage lane).
	// Non-zero while the relay is idle is the operator's tell that rework is
	// not reaching the agent.
	PendingRework    int             `json:"pending_rework"`
	PendingReworkPRs []FleetReworkPR `json:"pending_rework_prs,omitempty"`
	// PendingReworkBlocked says why the pending rework is not on its way to
	// the relay right now (FleetReworkBlocked*); empty when nothing pends.
	PendingReworkBlocked string `json:"pending_rework_blocked,omitempty"`
}

const (
	reworkPRCacheOpenTTL     = 5 * time.Minute
	reworkPRCacheClosedTTL   = 30 * time.Minute
	reworkPRCacheUnknownTTL  = time.Minute
	reworkPRCacheMaxEntries  = 1024
	reworkPRLookupMaxPerPass = 10
	reworkPRLookupTimeout    = 3 * time.Second
	reworkPRLookupRESTCaller = "hive:fleet_rework_state"
)

type reworkPRCacheEntry struct {
	open  bool
	known bool
	at    time.Time
}

// stageStoreOrShared returns the injected stage store or the process-wide one.
func (h *ContributeWSHub) stageStoreOrShared() *stagelabels.Store {
	if h != nil && h.stageStore != nil {
		return h.stageStore
	}
	return stagelabels.Shared()
}

// prOpenState answers whether repo#number is still open from the forge
// cache the hive already holds (never a GitHub call): known=false when the
// cache has no entry. prOpenFn is the test seam.
func (h *ContributeWSHub) prOpenState(repo string, number int) (open, known bool) {
	return h.prOpenStateFor(repo, number, stagelabels.Record{}, false, time.Time{})
}

func (h *ContributeWSHub) forgeStateRepoKey(fs *forgestate.Store, repo string) string {
	canon := h.canonicalRepoKey(repo)
	if canon == "" {
		canon = repo
	}
	if _, held := fs.Snapshot(canon); held {
		return canon
	}
	if _, short, ok := strings.Cut(canon, "/"); ok && short != "" {
		if _, held := fs.Snapshot(short); held {
			return short
		}
	}
	return canon
}

// prOpenStateFor checks the forge cache for repo#number, consulting open PRs,
// explicit removal tombstones, and complete non-stale repo snapshots whose
// last reconcile did not predate the rework evidence.
func (h *ContributeWSHub) prOpenStateFor(repo string, number int, rec stagelabels.Record, hasRec bool, enqueuedAt time.Time) (open, known bool) {
	if h.prOpenFn != nil {
		return h.prOpenFn(repo, number)
	}
	if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return false, false
	}
	fs := h.server.deps.GHClient.ForgeState()
	if fs == nil {
		return false, false
	}
	fsRepo := h.forgeStateRepoKey(fs, repo)
	if item, ok := fs.PR(fsRepo, number); ok {
		return item.Open(), true
	}
	if tombAt, tomb := fs.PRTombstone(fsRepo, number); tomb {
		if !predatesEvidence(tombAt, rec, hasRec, enqueuedAt) {
			return false, true
		}
		return false, false
	}
	if snap, held := fs.Snapshot(fsRepo); held && snap.Ready && !snap.Stale && !snap.LastGoodAt.IsZero() {
		if !predatesEvidence(snap.LastGoodAt, rec, hasRec, enqueuedAt) {
			return false, true
		}
	}
	return false, false
}

func (h *ContributeWSHub) canLookupPROpenState() bool {
	if h == nil {
		return false
	}
	if h.prLookupFn != nil {
		return true
	}
	return h.server != nil && h.server.deps != nil && h.server.deps.GHClient != nil && h.server.deps.GHClient.GoGitHub() != nil
}

func reworkPRCacheTTL(e reworkPRCacheEntry) time.Duration {
	if !e.known {
		return reworkPRCacheUnknownTTL
	}
	if e.open {
		return reworkPRCacheOpenTTL
	}
	return reworkPRCacheClosedTTL
}

func (h *ContributeWSHub) reworkPRCacheKey(repo string, number int) string {
	canon := h.canonicalRepoKey(repo)
	if canon == "" {
		canon = repo
	}
	return stagelabels.Key(canon, number)
}

func (h *ContributeWSHub) cachedPROpenState(repo string, number int, now time.Time) (open, known, cached bool) {
	if h == nil {
		return false, false, false
	}
	key := h.reworkPRCacheKey(repo, number)
	h.reworkPRCacheMu.Lock()
	defer h.reworkPRCacheMu.Unlock()
	e, ok := h.reworkPRCache[key]
	if !ok || now.Sub(e.at) > reworkPRCacheTTL(e) {
		return false, false, false
	}
	return e.open, e.known, true
}

func (h *ContributeWSHub) storeReworkPRCache(repo string, number int, open, known bool, now time.Time) {
	if h == nil {
		return
	}
	key := h.reworkPRCacheKey(repo, number)
	h.reworkPRCacheMu.Lock()
	defer h.reworkPRCacheMu.Unlock()
	if h.reworkPRCache == nil {
		h.reworkPRCache = map[string]reworkPRCacheEntry{}
	}
	if len(h.reworkPRCache) >= reworkPRCacheMaxEntries {
		for k, e := range h.reworkPRCache {
			if now.Sub(e.at) > reworkPRCacheTTL(e) {
				delete(h.reworkPRCache, k)
			}
		}
		if len(h.reworkPRCache) >= reworkPRCacheMaxEntries {
			var oldestKey string
			var oldestAt time.Time
			for k, e := range h.reworkPRCache {
				if oldestKey == "" || e.at.Before(oldestAt) {
					oldestKey, oldestAt = k, e.at
				}
			}
			if oldestKey != "" {
				delete(h.reworkPRCache, oldestKey)
			}
		}
	}
	h.reworkPRCache[key] = reworkPRCacheEntry{open: open, known: known, at: now}
}

func (h *ContributeWSHub) reworkCacheNoteClosed(repo string, number int) {
	if h == nil || number <= 0 || strings.TrimSpace(repo) == "" {
		return
	}
	h.storeReworkPRCache(repo, number, false, true, time.Now())
}

func (h *ContributeWSHub) forgetClosedStageRecord(repo string, number int) {
	if h == nil || number <= 0 || strings.TrimSpace(repo) == "" {
		return
	}
	canon := h.canonicalRepoKey(repo)
	if canon == "" {
		canon = repo
	}
	keys := []string{stagelabels.Key(canon, number)}
	if rawKey := stagelabels.Key(repo, number); rawKey != keys[0] {
		keys = append(keys, rawKey)
	}
	forgetIn := func(store *stagelabels.Store) {
		if store == nil {
			return
		}
		for _, key := range keys {
			if rec, ok := store.Get(key); ok && rec.Stage.WaitsOnPush() && !rec.SupersededClosedFirst {
				store.Forget(key)
			}
		}
	}
	hubStore := h.stageStoreOrShared()
	forgetIn(hubStore)
	if h.server != nil {
		if srvStore := h.server.stageStoreOrShared(); srvStore != hubStore {
			forgetIn(srvStore)
		}
	}
}

func (h *ContributeWSHub) forgetClosedQueuedFixes(repo string, number int) {
	if h == nil || number <= 0 || strings.TrimSpace(repo) == "" {
		return
	}
	canon := h.canonicalRepoKey(repo)
	if canon == "" {
		canon = repo
	}
	keys := []string{fixqueue.Key(canon, number)}
	if rawKey := fixqueue.Key(repo, number); rawKey != keys[0] {
		keys = append(keys, rawKey)
	}
	h.fixQueueMu.Lock()
	sched := h.fixSched
	owners := map[string]bool{}
	for user, owned := range h.fixOwners {
		for _, k := range keys {
			if owned[k] {
				owners[user] = true
			}
		}
	}
	for _, k := range keys {
		h.forgetFixRecoveryLocked(k)
	}
	h.fixQueueMu.Unlock()
	if sched == nil {
		return
	}
	for user := range owners {
		sched.RemoveFor(user, canon, number, fixRemovePRClosed)
		if canon != repo {
			sched.RemoveFor(user, repo, number, fixRemovePRClosed)
		}
		for _, k := range keys {
			h.forgetFixOwner(user, k)
		}
	}
}

type reworkLookupTarget struct {
	repo   string
	number int
}

// warmReworkPRStates resolves uncached open/closed state for connected
// contributors' rework candidates outside hub and connection locks.
func (h *ContributeWSHub) warmReworkPRStates(open openPRIndex) {
	if !h.canLookupPROpenState() {
		return
	}
	seenUsers := map[string]bool{}
	var users []string
	h.mu.RLock()
	for _, c := range h.connections {
		c.mu.Lock()
		user := ""
		if c.profile != nil {
			user = strings.TrimSpace(c.profile.GitHubUsername)
		}
		c.mu.Unlock()
		if user == "" {
			continue
		}
		lower := strings.ToLower(user)
		if !seenUsers[lower] {
			seenUsers[lower] = true
			users = append(users, user)
		}
	}
	h.mu.RUnlock()
	h.warmReworkPRStatesForUsers(users, open)
}

func (h *ContributeWSHub) warmReworkPRStatesForUsers(users []string, open openPRIndex) {
	if !h.canLookupPROpenState() || len(users) == 0 {
		return
	}
	store := h.stageStoreOrShared()
	sched := h.fixQueue()
	now := time.Now()
	seen := map[string]bool{}
	var targets []reworkLookupTarget
	consider := func(repo string, number int, rec stagelabels.Record, hasRec bool, enqueuedAt time.Time) {
		if len(targets) >= reworkPRLookupMaxPerPass || repo == "" || number <= 0 {
			return
		}
		if hasRec && (rec.Stage == stagelabels.AdoptedByHive || rec.Superseded()) {
			return
		}
		if open.vouches(repo) && (!open.closed(repo, number) || !open.predates(rec, hasRec, enqueuedAt)) {
			return
		}
		if _, known := h.prOpenStateFor(repo, number, rec, hasRec, enqueuedAt); known {
			return
		}
		if _, _, cached := h.cachedPROpenState(repo, number, now); cached {
			return
		}
		key := h.reworkPRCacheKey(repo, number)
		if seen[key] {
			return
		}
		seen[key] = true
		targets = append(targets, reworkLookupTarget{repo: repo, number: number})
	}
	for _, user := range users {
		if sched != nil {
			for _, it := range sched.Queued(user) {
				var rec stagelabels.Record
				var hasRec bool
				if store != nil {
					rec, hasRec = store.Get(stagelabels.Key(it.Repo, it.Number))
				}
				consider(it.Repo, it.Number, rec, hasRec, it.EnqueuedAt)
			}
		}
		if store != nil {
			for _, ai := range store.ByAuthor(user, stagelabels.ReturnedToContributor) {
				repo, number := splitStageKey(ai.Key)
				consider(repo, number, ai.Record, true, time.Time{})
			}
		}
	}
	if len(targets) == 0 {
		return
	}
	baseCtx := context.Background()
	if h.server != nil && h.server.deps != nil && h.server.deps.Ctx != nil {
		baseCtx = h.server.deps.Ctx
	}
	ctx, cancel := context.WithTimeout(github.WithRESTCaller(baseCtx, reworkPRLookupRESTCaller), reworkPRLookupTimeout)
	defer cancel()
	for _, tgt := range targets {
		if ctx.Err() != nil {
			break
		}
		isOpen, known := h.fetchPROpenState(ctx, tgt.repo, tgt.number)
		h.storeReworkPRCache(tgt.repo, tgt.number, isOpen, known, time.Now())
		if known && !isOpen {
			h.forgetClosedStageRecord(tgt.repo, tgt.number)
			h.forgetClosedQueuedFixes(tgt.repo, tgt.number)
		}
	}
}

func (h *ContributeWSHub) fetchPROpenState(ctx context.Context, repo string, number int) (open, known bool) {
	canon := h.canonicalRepoKey(repo)
	if canon == "" {
		canon = repo
	}
	if h.prLookupFn != nil {
		return h.prLookupFn(ctx, canon, number)
	}
	if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return false, false
	}
	client := h.server.deps.GHClient
	if mode, _ := client.APIBudgetMode(); mode == github.APIBudgetCritical {
		return false, false
	}
	gh := client.GoGitHub()
	if gh == nil {
		return false, false
	}
	owner, name, ok := strings.Cut(strings.TrimSpace(canon), "/")
	if !ok || owner == "" || name == "" || number <= 0 {
		return false, false
	}
	pr, resp, err := gh.PullRequests.Get(ctx, owner, name, number)
	if err != nil {
		if resp != nil && resp.Response != nil && (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone) {
			return false, true
		}
		return false, false
	}
	isOpen := !pr.GetMerged() && pr.GetMergedAt().Time.IsZero() && strings.EqualFold(pr.GetState(), "open")
	return isOpen, true
}

// reworkCandidateOpen reports whether a rework candidate is still an open
// PR of the contributor's (reworkCandidateGone says which check decided
// otherwise). enqueuedAt is when a queued fix entered the fix queue; zero
// for a stage-store candidate.
func (h *ContributeWSHub) reworkCandidateOpen(open openPRIndex, repo string, number int, rec stagelabels.Record, hasRec bool, enqueuedAt, now time.Time) bool {
	return h.reworkCandidateGone(open, repo, number, rec, hasRec, enqueuedAt, now) == ""
}

// reworkCandidateGone returns "" while a rework candidate is still an open
// PR of the contributor's, else the check that says it is not
// (fleetReworkGone*). A record stage 074 took over is the hive's now, not
// the contributor's. Where the open-PR index vouches for the repo it
// decides, unless the listing predates the evidence that the PR is open (a
// 071/072 record observed, or the fix enqueued, after the listing ran):
// then the index steps aside. Otherwise the forge cache decides when it
// knows the PR, then the bounded GitHub lookup cache; when live lookup is
// configured and open/closed remains unknown, it is omitted rather than
// shown as awaiting rework. When no GitHub lookup is configured, owedRework's
// unseen bound decides.
func (h *ContributeWSHub) reworkCandidateGone(open openPRIndex, repo string, number int, rec stagelabels.Record, hasRec bool, enqueuedAt, now time.Time) string {
	if hasRec && rec.Stage == stagelabels.AdoptedByHive {
		return fleetReworkGoneAdopted
	}
	if hasRec && rec.Superseded() {
		return fleetReworkGoneSuperseded
	}
	if open.vouches(repo) {
		if !open.closed(repo, number) {
			return ""
		}
		if !open.predates(rec, hasRec, enqueuedAt) {
			return fleetReworkGoneNotListed
		}
		open = openPRIndex{}
	}
	if isOpen, known := h.prOpenStateFor(repo, number, rec, hasRec, enqueuedAt); known {
		if isOpen {
			return ""
		}
		return fleetReworkGoneForgeClosed
	}
	if isOpen, known, cached := h.cachedPROpenState(repo, number, now); cached && known {
		if isOpen {
			return ""
		}
		return fleetReworkGoneLookupClosed
	}
	if h.canLookupPROpenState() {
		return fleetReworkGoneStateUnknown
	}
	if !hasRec {
		return ""
	}
	if !owedRework(open, repo, number, rec, now) {
		return fleetReworkGoneUnseen
	}
	return ""
}

// isReworkStage reports whether a stage means "this PR is being repaired".
func isReworkStage(st stagelabels.Stage) bool {
	switch st {
	case stagelabels.Fixing, stagelabels.NeedsAuthor, stagelabels.ReturnedToContributor, stagelabels.AdoptedByHive:
		return true
	}
	return false
}

// workKindFor classifies one task: fix-pr is always rework; otherwise the
// stage store decides by the target's current stage.
func workKindFor(store *stagelabels.Store, taskKind, repo string, number int) (kind, stage string) {
	if store != nil && repo != "" && number > 0 {
		if rec, ok := store.Get(stagelabels.Key(repo, number)); ok && rec.Stage != stagelabels.None {
			stage = rec.Stage.Label()
			if isReworkStage(rec.Stage) {
				kind = FleetWorkKindRework
			}
		}
	}
	if taskKind == taskKindFixPR {
		kind = FleetWorkKindRework
		if stage == "" {
			stage = stagelabels.ReturnedToContributor.Label()
		}
	}
	if kind == "" {
		kind = FleetWorkKindNew
	}
	return kind, stage
}

// openPRIndex is the status snapshot's canonical open-PR set (repoOpenItems:
// actionable, held, drafts and sidelined rows), keyed like the stage store.
// It answers "is this PR closed?" only for a repo whose PR list is complete;
// for any other repo, or with no snapshot yet, a PR counts as open.
type openPRIndex struct {
	repos map[string]bool // lower-cased owner/repo with a complete PR list
	prs   map[string]bool // stagelabels.Key of every listed open PR
	// listedAt is when the enumeration behind the listing ran
	// (StatusPayload.ListedAt); zero when the snapshot does not say.
	listedAt time.Time
}

// openPRIndex builds the index from the hub server's current status. A repo
// whose rows cannot vouch for a departure (ownershipRowsComplete: counts
// incomplete, paused, or never enumerated), or whose counts are stale or carry
// unlisted PRs, is left out: a PR missing from such a listing is not evidence
// that it closed.
func (h *ContributeWSHub) openPRIndex() openPRIndex {
	var idx openPRIndex
	if h == nil || h.server == nil {
		return idx
	}
	h.server.statusMu.RLock()
	status := h.server.status
	h.server.statusMu.RUnlock()
	if status == nil {
		return idx
	}
	idx.repos, idx.prs = map[string]bool{}, map[string]bool{}
	idx.listedAt = status.ListedAt
	for _, repo := range status.Repos {
		if !ownershipRowsComplete(repo) || repo.CountsStale || repo.UnlistedPRs > 0 {
			continue
		}
		full := nonEmpty(repo.Full, repo.Name)
		idx.repos[strings.ToLower(full)] = true
		for _, it := range repoOpenItems(repo) {
			if it.Kind == "pr" {
				idx.prs[stagelabels.Key(full, it.Number)] = true
			}
		}
	}
	return idx
}

// vouches reports whether the snapshot's PR list for repo is complete, so
// that a PR missing from it has left (closed answers for the repo).
func (idx openPRIndex) vouches(repo string) bool {
	return idx.repos[strings.ToLower(strings.TrimSpace(repo))]
}

// closed reports whether the snapshot shows repo#number as no longer open:
// the repo's PR list is complete and does not carry it
// (hivecommons/hive#14708).
func (idx openPRIndex) closed(repo string, number int) bool {
	if !idx.vouches(repo) {
		return false
	}
	return !idx.prs[stagelabels.Key(repo, number)]
}

// pendingReworkUnseenBound is how long a 072/074 stage record may go
// without a stage pass observing its PR and still count as owed rework,
// for a repo the open-PR index cannot vouch for (right after a hub
// restart, before the repo listings complete). The stage pass re-observes
// every listed open PR each sweep and persists LastSeen at least every
// stagelabels.LastSeenPersistEvery, so an open PR's record is minutes old
// even after a restart. A PR a person closed or merged leaves the listing
// and its record stops moving, but Prune keeps it for 14 days; without
// this bound every such record read as owed rework until the listings
// completed. The bound is stage 072's own stalled dwell (24h): a record
// no pass has touched for a whole 072 dwell is not evidence of an open PR,
// and an outage shorter than a day keeps an open PR on the card.
var pendingReworkUnseenBound = stagelabels.ReturnedToContributor.Dwell()

// owedRework reports whether a 072/074 stage record for repo#number still
// counts as rework the contributor owes. A record the store marks
// superseded is finished work (the stage tracker drops it the same way,
// hivecommons/hive#14471). Where the open-PR index vouches for the repo it
// decides (hivecommons/hive#14708); elsewhere a record no stage pass has
// seen for pendingReworkUnseenBound is left out.
func owedRework(open openPRIndex, repo string, number int, rec stagelabels.Record, now time.Time) bool {
	if rec.Superseded() {
		return false
	}
	if open.vouches(repo) {
		return !open.closed(repo, number)
	}
	return rec.LastSeen.IsZero() || now.Sub(rec.LastSeen) <= pendingReworkUnseenBound
}

// fleetReworkFor builds the rework view for one connection. Call with c.mu
// held; it takes only the fix scheduler's and stage store's own locks. open
// drops PRs that have merged or closed: stage records outlive a PR whose
// close the stage sweep never observed (hivecommons/hive#14708). Where open
// cannot vouch for a repo the forge cache decides, then owedRework drops
// stage records no pass has seen for pendingReworkUnseenBound.
// heldFixIDs are the fix-pr task IDs every live connection of this
// contributor holds (FleetSnapshot gathers them before locking c).
func (h *ContributeWSHub) fleetReworkFor(c *ContributorConnection, stale bool, open openPRIndex, heldFixIDs map[string]bool) FleetRework {
	var out FleetRework
	store := h.stageStoreOrShared()
	now := time.Now()
	cap := h.fixCapacity(c)
	switch {
	case cap.Parallel:
		out.ParallelCapacity = cap.Max
	case relaySupportsFixPR(c):
		// Understands fix-pr but runs one session: capacity 1, preempt.
		out.ParallelCapacity = 1
	}
	out.FixMode = string(cap.Mode())

	inFlightKeys := map[string]bool{}
	if !stale {
		if t := c.currentTask; t != nil {
			kind, stage := workKindFor(store, t.Kind, t.Repo, t.Number)
			item := FleetInFlightItem{TaskID: t.TaskID, Kind: kind, TaskKind: t.Kind, Repo: t.Repo, Number: t.Number, Title: t.Title, URL: t.URL, Stage: stage}
			if !c.taskAssignedAt.IsZero() {
				item.StartedAt = c.taskAssignedAt.UTC().Format(time.RFC3339)
			}
			out.InFlight = append(out.InFlight, item)
			inFlightKeys[fixqueue.Key(t.Repo, t.Number)] = true
		}
		fixIDs := make([]string, 0, len(c.fixTasks))
		for id := range c.fixTasks {
			fixIDs = append(fixIDs, id)
		}
		sort.Strings(fixIDs)
		for _, id := range fixIDs {
			t := c.fixTasks[id]
			if t == nil {
				continue
			}
			started := ""
			if at, ok := c.fixTasksAt[id]; ok && !at.IsZero() {
				started = at.UTC().Format(time.RFC3339)
			}
			prs := t.FixPRs
			if len(prs) == 0 {
				prs = []WSFixPR{{Repo: t.Repo, Number: t.Number, Title: t.Title, URL: t.URL}}
			}
			for _, pr := range prs {
				_, stage := workKindFor(store, taskKindFixPR, pr.Repo, pr.Number)
				out.InFlight = append(out.InFlight, FleetInFlightItem{
					TaskID: t.TaskID, Kind: FleetWorkKindRework, TaskKind: taskKindFixPR,
					Repo: pr.Repo, Number: pr.Number, Title: pr.Title, URL: pr.URL,
					Stage: stage, Mode: t.Mode, StartedAt: started,
				})
				inFlightKeys[fixqueue.Key(pr.Repo, pr.Number)] = true
			}
		}
	}

	user := ""
	if c.profile != nil {
		user = c.profile.GitHubUsername
	}
	if user == "" {
		return out
	}
	sched := h.fixQueue()
	// Dispatched on ANY of this contributor's connections counts as in flight.
	for _, d := range sched.InFlight(user) {
		for _, it := range d.Items {
			inFlightKeys[it.Key()] = true
		}
	}
	pending := map[string]FleetReworkPR{}
	for _, it := range sched.Queued(user) {
		rec, hasRec := store.Get(stagelabels.Key(it.Repo, it.Number))
		if gone := h.reworkCandidateGone(open, it.Repo, it.Number, rec, hasRec, it.EnqueuedAt, now); gone != "" {
			if gone == fleetReworkGoneStateUnknown {
				// Open/closed state could not be verified: keep the fix
				// queued for dispatch-time check, but do not show on card.
				continue
			}
			// Merged, closed or adopted while queued: nothing left for the
			// relay to fix, and handing it out would waste the agent's turn.
			sched.RemoveFor(user, it.Repo, it.Number, fixRemoveFleetCardPrefix+gone)
			h.forgetFixOwner(user, it.Key())
			if gone == fleetReworkGoneForgeClosed || gone == fleetReworkGoneLookupClosed {
				h.forgetClosedStageRecord(it.Repo, it.Number)
			}
			continue
		}
		out.FixQueueDepth++
		if inFlightKeys[it.Key()] {
			continue
		}
		cause := it.Cause.Check
		if cause == "" {
			cause = it.Summary
		}
		pr := FleetReworkPR{Repo: it.Repo, Number: it.Number, Title: it.Title, URL: it.URL, Stage: stagelabels.ReturnedToContributor.Label(), Cause: cause}
		if !it.OpenedAt.IsZero() {
			pr.Since = it.OpenedAt.UTC().Format(time.RFC3339)
		}
		pending[it.Key()] = pr
	}
	for _, ai := range store.ByAuthor(user, stagelabels.ReturnedToContributor) {
		if inFlightKeys[ai.Key] {
			continue
		}
		if _, dup := pending[ai.Key]; dup {
			continue
		}
		repo, number := splitStageKey(ai.Key)
		if repo == "" || number == 0 {
			continue
		}
		if gone := h.reworkCandidateGone(open, repo, number, ai.Record, true, time.Time{}, now); gone != "" {
			if gone == fleetReworkGoneForgeClosed || gone == fleetReworkGoneLookupClosed {
				h.forgetClosedStageRecord(repo, number)
			}
			continue
		}
		pr := FleetReworkPR{Repo: repo, Number: number, Stage: ai.Record.Stage.Label()}
		if !ai.Record.EnteredAt.IsZero() {
			pr.Since = ai.Record.EnteredAt.UTC().Format(time.RFC3339)
		}
		if stale && ai.Record.NudgeCount > 0 {
			pr.State = FleetReworkStateAdopting
		}
		pending[ai.Key] = pr
	}
	keys := make([]string, 0, len(pending))
	for k := range pending {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out.PendingReworkPRs = append(out.PendingReworkPRs, pending[k])
	}
	out.PendingRework = len(out.PendingReworkPRs)
	if out.PendingRework > 0 {
		out.PendingReworkBlocked = h.fleetReworkBlockReason(c, stale, user, cap, sched, heldFixIDs, out.PendingReworkPRs, now)
	}
	return out
}

// fleetReworkBlockReason explains why user's pending rework is not on its
// way to the relay, in the order the dispatcher itself refuses. Call with
// c.mu held.
func (h *ContributeWSHub) fleetReworkBlockReason(c *ContributorConnection, stale bool, user string, cap fixqueue.Capacity, sched *fixqueue.Scheduler, heldFixIDs map[string]bool, pending []FleetReworkPR, now time.Time) string {
	reason := func(r string) string {
		if c.currentTask == nil && c.lastIdleReason != "" {
			return fmt.Sprintf(fleetReworkBlockedIdleReasonFm, r, c.lastIdleReason)
		}
		return r
	}
	if stale {
		return FleetReworkBlockedOffline
	}
	if !relaySupportsFixPR(c) {
		return FleetReworkBlockedNoFixPR
	}
	if gate := repoScopeGateReasonLocked(c); gate != "" {
		return reason(fmt.Sprintf(FleetReworkBlockedScope, gate))
	}
	queued := sched.Queued(user)
	if len(queued) == 0 {
		return reason(h.fleetReworkNotQueuedReason(user, pending))
	}
	inflight := sched.InFlight(user)
	for _, d := range inflight {
		if !heldFixIDs[d.ID] {
			return reason(fmt.Sprintf(FleetReworkBlockedOrphan, d.ID))
		}
	}
	if head := queued[0]; now.Before(head.NotBefore) {
		return reason(fmt.Sprintf(FleetReworkBlockedBackoff, head.NotBefore.UTC().Format(time.RFC3339), head.Attempts))
	}
	st := sched.Status(user, cap)
	if c.currentTask != nil {
		if st.FocusUntil != nil && now.Before(*st.FocusUntil) {
			return fmt.Sprintf(FleetReworkBlockedFocus, st.FocusUntil.UTC().Format(time.RFC3339))
		}
		if len(inflight) >= cap.Slots() {
			return fmt.Sprintf(FleetReworkBlockedSlotsBusy, cap.Slots())
		}
	}
	if len(inflight) >= cap.BoundarySlots() {
		return reason(fmt.Sprintf(FleetReworkBlockedSlotsBusy, cap.BoundarySlots()))
	}
	return reason(FleetReworkBlockedAwaitReady)
}

// splitStageKey inverts stagelabels.Key ("owner/repo#N").
func splitStageKey(key string) (repo string, number int) {
	i := strings.LastIndex(key, "#")
	if i < 0 || i == len(key)-1 {
		return "", 0
	}
	for _, r := range key[i+1:] {
		if r < '0' || r > '9' {
			return "", 0
		}
		number = number*10 + int(r-'0')
	}
	return key[:i], number
}
