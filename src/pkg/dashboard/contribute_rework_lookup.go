package dashboard

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/forgestate"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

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

func (h *ContributeWSHub) canonRepoOrSelf(repo string) string {
	if canon := h.canonicalRepoKey(repo); canon != "" {
		return canon
	}
	return repo
}

func (h *ContributeWSHub) forgeStateRepoKey(fs *forgestate.Store, repo string) string {
	canon := h.canonRepoOrSelf(repo)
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
	return stagelabels.Key(h.canonRepoOrSelf(repo), number)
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

// forgetClosedStageRecordIn drops author-wait (071/072) stage-store records
// for canon/raw#number across each distinct non-nil store, preserving
// close-first supersession records and non-rework records (e.g. 090 admissions).
func forgetClosedStageRecordIn(canon, raw string, number int, stores ...*stagelabels.Store) {
	if number <= 0 {
		return
	}
	keys := []string{stagelabels.Key(canon, number)}
	if rawKey := stagelabels.Key(raw, number); rawKey != keys[0] {
		keys = append(keys, rawKey)
	}
	seen := make([]*stagelabels.Store, 0, len(stores))
	for _, store := range stores {
		if store == nil {
			continue
		}
		dup := false
		for _, prev := range seen {
			if prev == store {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		seen = append(seen, store)
		for _, key := range keys {
			if rec, ok := store.Get(key); ok && rec.Stage.WaitsOnPush() && !rec.SupersededClosedFirst {
				store.Forget(key)
			}
		}
	}
}

func (h *ContributeWSHub) forgetClosedStageRecord(repo string, number int) {
	if h == nil || number <= 0 || strings.TrimSpace(repo) == "" {
		return
	}
	var srvStore *stagelabels.Store
	if h.server != nil {
		srvStore = h.server.stageStoreOrShared()
	}
	forgetClosedStageRecordIn(h.canonRepoOrSelf(repo), repo, number, h.stageStoreOrShared(), srvStore)
}

func (h *ContributeWSHub) forgetClosedQueuedFixes(repo string, number int) {
	if h == nil || number <= 0 || strings.TrimSpace(repo) == "" {
		return
	}
	canon := h.canonRepoOrSelf(repo)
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
	canon := h.canonRepoOrSelf(repo)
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
		// Treat only 410 Gone as confirmed closed; GitHub also returns 404 on
		// token/permission regressions or renamed/private repos, so leave 404
		// as unknown (omitted from the card without deleting queued fixes).
		if resp != nil && resp.Response != nil && resp.StatusCode == http.StatusGone {
			return false, true
		}
		return false, false
	}
	isOpen := !pr.GetMerged() && pr.GetMergedAt().Time.IsZero() && strings.EqualFold(pr.GetState(), "open")
	return isOpen, true
}
