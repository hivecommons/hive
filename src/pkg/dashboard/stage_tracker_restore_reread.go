package dashboard

import (
	"context"
	"slices"
	"sync"

	"github.com/hivecommons/hive/pkg/github"
)

// The post-restart re-read of the rows the restored board shows past their
// freshness limit (hivecommons/hive#28006).
//
// A restart used to leave most rows without a status for minutes: the board
// was restored from disk within seconds, but no row was current until this
// process had read it again, and the first full enumeration — paced, because
// the App's API budget is shared — reached the board several minutes after
// the start. Now a restored row keeps its true age
// (stage_tracker_freshness.go), so only the rows past their named limits
// wait, and those do not wait for the enumeration: each is re-read on its
// own, one GET per item through the same paced transport and apply path a
// webhook re-read uses, a few at a time in parallel, the rows in Review, in
// the merge queue and waiting for a person before the others. A re-read
// patches the status snapshot and the governor's stored copy (which
// persists beside the listing), drops the tracker cache and nudges the
// page, so the row's status comes back as each read lands.
//
// The re-read refreshes the row's own state — open, labels, title, draft,
// head. A CI reading past its limit is refreshed by the head relist the
// build already asks for (stageTrackerRelistStaleCI); a review or claim
// reading is re-derived from the durable evidence the build reads anyway.
// A read GitHub refuses (budget critical, caution window) leaves the row as
// it was: the first enumeration covers it, as before.

// restoreRereadDeliveryID tags the post-restart re-reads in ItemPatches and
// the logs, in place of a webhook delivery id.
const restoreRereadDeliveryID = "self:restore"

// restoreRereadBatch is how many rows are re-read at once, in parallel.
const restoreRereadBatch = 4

// stageTrackerRestoreRereads is the scheduler's state: one round of
// re-reads per restored window. Zero value is ready to use.
type stageTrackerRestoreRereads struct {
	mu sync.Mutex
	// armed is set once the current restored window's re-reads are
	// scheduled; cleared when a build from a fresh enumeration ends the
	// window, so a later restore schedules again.
	armed bool
}

// stageTrackerScheduleRestoreRereads is called at the end of every tracker
// build. While the board shows the snapshot restored from disk it hands the
// rows past their freshness limit to the re-read worker, once per restored
// window; a build from a fresh enumeration re-arms the scheduler.
func (s *Server) stageTrackerScheduleRestoreRereads(resp *StageTrackerResponse) {
	if s == nil {
		return
	}
	s.restoreRereads.mu.Lock()
	defer s.restoreRereads.mu.Unlock()
	if resp.freshness.restoredAt.IsZero() {
		s.restoreRereads.armed = false
		return
	}
	if s.restoreRereads.armed {
		return
	}
	// The same switch that governs the webhook-driven re-read
	// (dashboard.stage_tracker.webhook_refresh): an operator who refused
	// the targeted reads keeps today's behaviour, the first enumeration.
	if !s.webhookTrackerRefreshEnabled() {
		return
	}
	rows := stageTrackerRestoreRereadKeys(resp)
	if len(rows) == 0 {
		return
	}
	s.restoreRereads.armed = true
	go s.stageTrackerRestoreReread(rows)
}

// stageTrackerRestoreRereadKeys is the rows the restored board shows past
// their freshness limit, re-read first things first: those in Review, then
// those in the merge queue, then those waiting for a person, then the rest.
func stageTrackerRestoreRereadKeys(resp *StageTrackerResponse) []trackerRefreshKey {
	if resp == nil {
		return nil
	}
	type queued struct {
		key  trackerRefreshKey
		rank int
	}
	var out []queued
	for i := range resp.Items {
		it := &resp.Items[i]
		if it.Simple == nil || !it.Simple.Unread || it.Number <= 0 || it.Repo == "" {
			continue
		}
		out = append(out, queued{
			key:  trackerRefreshKey{repo: it.Repo, number: it.Number, pr: it.Kind == "pr"},
			rank: stageTrackerRestoreRereadRank(*it),
		})
	}
	slices.SortStableFunc(out, func(a, b queued) int { return a.rank - b.rank })
	keys := make([]trackerRefreshKey, 0, len(out))
	for _, q := range out {
		keys = append(keys, q.key)
	}
	return keys
}

// stageTrackerRestoreRereadRank is one row's re-read priority: 0 a row in
// Review, 1 one in the merge queue, 2 one waiting for a person, 3 the rest.
func stageTrackerRestoreRereadRank(it StageTrackerItem) int {
	switch {
	case it.Simple != nil && it.Simple.Stage == simpleStageReview:
		return 0
	case it.Simple != nil && it.Simple.Stage == simpleStageMerge:
		return 1
	case it.NeedsHuman || it.WaitingOnYou || (it.Simple != nil && it.Simple.NeedsDecision):
		return 2
	default:
		return 3
	}
}

// stageTrackerRestoreReread re-reads rows a few at a time in parallel
// through the same fetch and apply hooks a webhook re-read uses, and stops
// once a fresh enumeration has replaced the restored snapshot.
func (s *Server) stageTrackerRestoreReread(rows []trackerRefreshKey) {
	if s == nil || len(rows) == 0 {
		return
	}
	r := s.trackerRefresher()
	ctx := context.Background()
	if r.ctx != nil {
		if c := r.ctx(); c != nil {
			ctx = c
		}
	}
	for start := 0; start < len(rows); start += restoreRereadBatch {
		if ctx.Err() != nil || !s.stageTrackerRestoredWindow() {
			return
		}
		end := min(start+restoreRereadBatch, len(rows))
		batch := rows[start:end]
		fetched := make([]github.WebhookItemSnapshot, len(batch))
		var wg sync.WaitGroup
		for i, key := range batch {
			wg.Add(1)
			go func(i int, key trackerRefreshKey) {
				defer wg.Done()
				snap, err := r.fetch(github.WithWebhookDelivery(ctx, restoreRereadDeliveryID), key.repo, key.number, key.pr)
				if err != nil {
					return
				}
				snap.DeliveryID = restoreRereadDeliveryID
				fetched[i] = snap
			}(i, key)
		}
		wg.Wait()
		snaps := make([]github.WebhookItemSnapshot, 0, len(batch))
		for _, snap := range fetched {
			if snap.Number > 0 {
				snaps = append(snaps, snap)
			}
		}
		if len(snaps) > 0 && r.apply != nil {
			r.apply(snaps)
			// A re-read that changed no listed field still renewed the
			// row's facts: drop the memoised board so the row stops
			// reading as unread on the next request.
			s.invalidateStageTrackerForWebhook()
		}
	}
}

// stageTrackerRestoredWindow reports whether the served status is still the
// snapshot restored from disk. A nil status cannot say otherwise, so it
// counts as restored: the worker stops only on positive knowledge that a
// fresh enumeration has published.
func (s *Server) stageTrackerRestoredWindow() bool {
	if s == nil {
		return false
	}
	s.statusMu.RLock()
	defer s.statusMu.RUnlock()
	return s.status == nil || s.status.RestartRefresh != nil
}
