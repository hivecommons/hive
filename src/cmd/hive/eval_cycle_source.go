package main

import (
	"encoding/json"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// evalCycleSource says where an eval cycle gets its actionable snapshot.
//
// The model (docs/operator-reference.md, "Polling cadence, webhook patch,
// reconcile"): the cadence tick re-lists every tracked repository and is
// authoritative; webhook-driven wakes plan from the cached snapshot, which
// the delivery's targeted re-read has already patched for the item it
// named, so inbound webhooks replace outbound API calls instead of
// multiplying them.
type evalCycleSource int

const (
	// evalSourceEnumerate re-lists every repository (the reconcile pass).
	evalSourceEnumerate evalCycleSource = iota
	// evalSourceCached plans from the last stored snapshot, patched by any
	// webhook re-reads since, without listing. Falls back to enumerate when
	// no snapshot exists yet.
	evalSourceCached
)

func (s evalCycleSource) String() string {
	if s == evalSourceCached {
		return "cached"
	}
	return "enumerate"
}

// cachedSnapshotFor returns the snapshot a cycle of the given source plans
// from (a copy, so webhook patches landing meanwhile are not lost), or nil
// when the cycle must enumerate: an enumerate source, no snapshot, or a wholly stale snapshot.
func cachedSnapshotFor(source evalCycleSource, last *atomic.Pointer[github.ActionableResult]) *github.ActionableResult {
	if source != evalSourceCached || last == nil {
		return nil
	}
	snapshot := last.Load()
	if snapshot.AllStale() {
		return nil
	}
	return snapshot.Clone()
}

// keepLastGoodAfterFailedEnumerate is the reconcile pass's failure rule:
// the snapshot the governor already holds (including any webhook patches)
// stays published, marked stale for every repo, until a later pass
// succeeds. Returns the kept snapshot, nil when there was none.
//
// attemptStarted is when the failed enumeration began. A snapshot generated
// after it was published by a concurrent pass that succeeded while this one
// was failing; that newer copy is returned untouched rather than being
// overwritten with a stale-marked older view.
func keepLastGoodAfterFailedEnumerate(last *atomic.Pointer[github.ActionableResult], logger *slog.Logger, attemptStarted time.Time) *github.ActionableResult {
	if last == nil {
		return nil
	}
	for {
		prev := last.Load()
		if prev == nil || prev.GeneratedAt.After(attemptStarted) {
			return prev
		}
		if prev.AllStale() {
			return prev
		}
		next := prev.Clone()
		next.MarkAllStale()
		if !last.CompareAndSwap(prev, next) {
			continue
		}
		if logger != nil {
			logger.Warn("GitHub enumeration failed; keeping last-good snapshot (marked stale) until the next reconcile pass",
				"snapshot_age", time.Since(next.GeneratedAt).Round(time.Second).String(),
				"issues", next.Issues.Count, "prs", next.PRs.Count, "repos", len(next.StaleRepos))
		}
		return next
	}
}

// cachedSnapshotSkippedStep is reported alongside the API-budget step names
// when a cached cycle sheds the enumeration-class work.
const cachedSnapshotSkippedStep = "cached-snapshot"

// snapshotPatcher applies webhook re-reads to the governor's stored
// actionable snapshot copy-on-write, serialising concurrent flushes.
//
// A patch changes only the in-memory snapshot, and the reconcile pass is the
// one writer of last-actionable.json, so before persist existed a restart
// restored the listing as of the last reconcile: every PR that merged and
// every issue that closed since came back as an open row until the first
// enumeration of the new process finished (hivecommons/hive#26000). With
// persist set, a patched snapshot is written back within persistDelay.
type snapshotPatcher struct {
	mu      sync.Mutex
	target  *atomic.Pointer[github.ActionableResult]
	logger  *slog.Logger
	onPatch func(applied int)
	// persist writes the stored snapshot to disk; nil keeps patches in
	// memory only. It is called off the patch path, at most once per
	// persistDelay, and reads the stored pointer itself so it always writes
	// the newest snapshot (a reconcile pass may have published meanwhile).
	persist func()
	// persistDelay is how long a patch waits to be written, so a burst of
	// deliveries costs one write; 0 means snapshotPatchPersistDelay.
	persistDelay time.Duration
	// schedule runs f once after d; nil means time.AfterFunc. A test
	// supplies its own to fire the write deterministically.
	schedule func(d time.Duration, f func())
	// persistPending is true from the first unwritten patch until its
	// write starts (mu held).
	persistPending bool
}

// snapshotPatchPersistDelay bounds how far last-actionable.json may trail
// the patched in-memory snapshot: the most a restart can roll the board
// back. One write per window, however many deliveries land in it.
const snapshotPatchPersistDelay = 15 * time.Second

// schedulePersistLocked arranges one write of the patched snapshot
// persistDelay from now unless one is already pending (mu held).
func (p *snapshotPatcher) schedulePersistLocked() {
	if p.persist == nil || p.persistPending {
		return
	}
	p.persistPending = true
	delay := p.persistDelay
	if delay <= 0 {
		delay = snapshotPatchPersistDelay
	}
	schedule := p.schedule
	if schedule == nil {
		schedule = func(d time.Duration, f func()) { time.AfterFunc(d, f) }
	}
	schedule(delay, p.flushPersist)
}

// flushPersist writes the stored snapshot. The pending mark is cleared
// before the write, so a patch landing during it schedules the next one.
func (p *snapshotPatcher) flushPersist() {
	p.mu.Lock()
	p.persistPending = false
	persist := p.persist
	p.mu.Unlock()
	if persist != nil {
		persist()
	}
}

// lastActionableWriteMu serialises the writers of last-actionable.json (the
// reconcile pass and the patch write-back) so the file never ends on an
// older snapshot than the one stored when the last writer took the lock.
var lastActionableWriteMu sync.Mutex

// writeLastActionable writes a reconcile pass's result to path.
func writeLastActionable(path string, actionable *github.ActionableResult) {
	if actionable == nil {
		return
	}
	data, err := json.Marshal(actionable)
	if err != nil {
		return
	}
	lastActionableWriteMu.Lock()
	defer lastActionableWriteMu.Unlock()
	atomicWrite(path, data)
}

// writeStoredActionable writes the snapshot last holds to path. The pointer
// is read under the write lock: a reconcile pass that published before this
// call is what gets written, and one that publishes after it writes later.
func writeStoredActionable(path string, last *atomic.Pointer[github.ActionableResult]) {
	if last == nil {
		return
	}
	lastActionableWriteMu.Lock()
	defer lastActionableWriteMu.Unlock()
	cur := last.Load()
	if cur == nil {
		return
	}
	data, err := json.Marshal(cur)
	if err != nil {
		return
	}
	atomicWrite(path, data)
}

// apply upserts each snapshot into the stored result and returns how many
// changed it. No stored result (before the first enumeration) is a no-op:
// the first cycle lists everything anyway.
func (p *snapshotPatcher) apply(snaps []github.WebhookItemSnapshot) int {
	if p == nil || p.target == nil || len(snaps) == 0 {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var next *github.ActionableResult
	applied := 0
	// Compare-and-swap, not Store: a reconcile pass publishing between the
	// load and the store (publishEnumeratedSnapshot) must not be overwritten
	// by a patch of the snapshot it replaced.
	for {
		cur := p.target.Load()
		if cur == nil {
			return 0
		}
		next = cur.Clone()
		applied = 0
		for _, snap := range snaps {
			if next.ApplyWebhookItem(snap) {
				applied++
			}
		}
		if applied == 0 {
			return 0
		}
		if p.target.CompareAndSwap(cur, next) {
			break
		}
	}
	if p.logger != nil {
		p.logger.Info("webhook re-read patched the cached actionable snapshot",
			"items", applied, "issues", next.Issues.Count, "prs", next.PRs.Count, "hold", next.Hold.Total,
			"snapshot_age", time.Since(next.GeneratedAt).Round(time.Second).String())
	}
	if p.onPatch != nil {
		p.onPatch(applied)
	}
	p.schedulePersistLocked()
	return applied
}

// applyWebhookItemsFunc is the dashboard.Dependencies.ApplyWebhookItems hook.
func (b *boot) applyWebhookItemsFunc() func([]github.WebhookItemSnapshot) {
	if b.snapshotPatch == nil {
		b.snapshotPatch = &snapshotPatcher{target: &b.lastActionable, logger: b.logger,
			persist: func() { writeStoredActionable(lastActionablePath, &b.lastActionable) }}
		if b.evalLoop != nil {
			b.snapshotPatch.onPatch = b.evalLoop.notePatch
		}
		// A `pull_request` delivery's issue claims land in the ledger and
		// drop out of this snapshot on the event (hivecommons/hive#14814).
		claimsHook := prClaimsHookFor(func() *github.ClaimLedger { return getClaimLedger(b.logger) }, b.snapshotPatch, b.logger, b.closeOnMergeForDelivery, b.preemptCoveredIssueTasks)
		github.SetPRClaimsHook(func(d github.PRClaimDelivery) {
			claimsHook(d)
			b.liftBlockedForDelivery(d)
		})
		// A post-merge issue reopen (webhook or polling) voids the merged PR
		// claim and must also clear the contributor hub's completion cooldown
		// (hivecommons/hive#24084).
		github.SetIssueReopenCooldownHook(b.clearReopenedIssueCooldown)
		// A maintainer's answer to a parked issue ends the cooldown the
		// parked task booked (hivecommons/hive#25536), and a command read
		// off the forge counts as that person's decision in the
		// adjudicator's track record (hivecommons/hive#28820).
		github.SetIssueUnparkedHook(func(event github.IssueUnparkEvent, at time.Time) {
			b.clearDecidedIssueCooldown(event, at)
			if b.dashSrv != nil {
				b.dashSrv.AdjudicatorNoteForgeCommand(event, at)
			}
		})
		// A maintainer's answer recorded against a pull request head — a
		// trusted review, a `/hive decision`, a `/hive approve` that
		// released a hold — counts the same way (hivecommons/hive#28820).
		// Every lane records those answers in the process-wide store.
		review.DefaultHumanChangeRequests().SetObserver(func(req review.HumanChangeRequest) {
			if b.dashSrv != nil {
				b.dashSrv.AdjudicatorNoteForgeChangeRequest(req)
			}
		})
	}
	return func(snaps []github.WebhookItemSnapshot) { b.snapshotPatch.apply(snaps) }
}

// withNewerPRsFunc is the dashboard.Dependencies.WithNewerPRs hook. Items the
// workflow model owns are withheld again, as the cycle withholds them from the
// listing it hands over: a re-read does not know about that.
func (b *boot) withNewerPRsFunc() func(*github.ActionableResult) *github.ActionableResult {
	return func(last *github.ActionableResult) *github.ActionableResult {
		newer := github.WithNewerPRs(last, b.lastActionable.Load())
		if newer == last {
			return last
		}
		return withholdWorkflowOwnedForKicks(b.cfg, b.ghClient, newer, nil)
	}
}

// publishEnumeratedSnapshot makes a reconcile pass's result the governor's
// stored snapshot. Webhook re-reads that patched the previous snapshot after
// this enumeration started are replayed onto the result first
// (ActionableResult.ReplayWebhookPatches): the enumeration's copy of such an
// item predates the read, so storing it unpatched would roll the item back
// — the hive's own `blocked` removal, re-read within seconds, showed as
// still blocked until the next pass (hivecommons/hive#14952). Published by
// compare-and-swap so a patch landing meanwhile is retried on top.
func publishEnumeratedSnapshot(last *atomic.Pointer[github.ActionableResult], next *github.ActionableResult, logger *slog.Logger) {
	if last == nil || next == nil {
		return
	}
	for {
		prev := last.Load()
		replayed := next.ReplayWebhookPatches(prev)
		if !last.CompareAndSwap(prev, next) {
			continue
		}
		if replayed > 0 && logger != nil {
			logger.Info("reconcile pass replayed webhook re-reads newer than its listing onto the published snapshot",
				"items", replayed, "issues", next.Issues.Count, "prs", next.PRs.Count,
				"snapshot_age", time.Since(next.GeneratedAt).Round(time.Second).String())
		}
		return
	}
}
