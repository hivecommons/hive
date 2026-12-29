package dashboard

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// After a restart the first listing reaches the board minutes later. The rows
// no saved board could fill are read before that, one GET each, as a webhook
// delivery naming the item would have it read: a few at a time, those a person
// is most likely to look for first (hivecommons/hive#28006).

const (
	// restartRefreshDeliveryID tags these reads in the item patches and logs.
	restartRefreshDeliveryID = "self:restart"
	// restartRefreshPoll is how often the board is looked at again for rows
	// that have since passed a limit.
	restartRefreshPoll = 5 * time.Second
	// restartRefreshTries is how often one item is asked for; after that it
	// waits for the listing.
	restartRefreshTries = 2
)

// The order rows are read in, and kept in when a saved board is full.
const (
	readFirstAsks = iota
	readFirstReview
	readFirstChecks
	readFirstOther
)

// stageTrackerReadFirst ranks a row, lowest first: one that waits for a person
// or stands in the merge queue, then Review, then CI and other pull requests,
// then the rest.
func stageTrackerReadFirst(it StageTrackerItem) int {
	stage := ""
	if it.Simple != nil {
		if it.Simple.NeedsDecision {
			return readFirstAsks
		}
		stage = it.Simple.Stage
	}
	switch {
	case stage == simpleStageMerge:
		return readFirstAsks
	case stage == simpleStageReview:
		return readFirstReview
	case it.Kind == "pr" || stage == simpleStageCI || stage == simpleStagePR:
		return readFirstChecks
	}
	return readFirstOther
}

// stillUnread records the rows this process has yet to read, in order.
func (b *stageTrackerBoardStore) stillUnread(items []StageTrackerItem) {
	slices.SortStableFunc(items, func(a, b StageTrackerItem) int {
		return cmp.Compare(stageTrackerReadFirst(a), stageTrackerReadFirst(b))
	})
	keys := make([]trackerRefreshKey, 0, len(items))
	for _, it := range items {
		keys = append(keys, trackerRefreshKey{repo: it.Repo, number: it.Number, pr: it.Kind == "pr"})
	}
	b.mu.Lock()
	b.unread, b.window = keys, true
	b.mu.Unlock()
}

// done ends the window: a listing of this process is on the board.
func (b *stageTrackerBoardStore) done() {
	b.mu.Lock()
	b.loaded, b.window, b.rows, b.unread = true, false, nil, nil
	b.mu.Unlock()
}

func (b *stageTrackerBoardStore) toRead() (keys []trackerRefreshKey, window bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.unread), b.window
}

// RunStageTrackerRestartRefresh reads the rows the board cannot show after a
// restart, until the first listing is on it or ctx ends. It returns at once
// when dashboard.stage_tracker.restart_refresh_parallel or
// dashboard.stage_tracker.webhook_refresh turns it off.
func (s *Server) RunStageTrackerRestartRefresh(ctx context.Context) {
	if s == nil {
		return
	}
	var cfg *config.Config
	if s.deps != nil {
		cfg = s.deps.Config
	}
	parallel := cfg.StageTrackerRestartRefreshParallel()
	if parallel <= 0 || !s.webhookTrackerRefreshEnabled() {
		return
	}
	tick := time.NewTicker(restartRefreshPoll)
	defer tick.Stop()
	tried := map[trackerRefreshKey]int{}
	for ctx.Err() == nil && s.restartRefreshPass(ctx, parallel, tried) {
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
}

// restartRefreshPass looks at the board once and reads what it lacks. It
// reports whether to look again.
func (s *Server) restartRefreshPass(ctx context.Context, parallel int, tried map[trackerRefreshKey]int) bool {
	status := s.currentTrackerStatus()
	if status == nil || status.RestartRefresh == nil {
		return false
	}
	s.stageTrackerPayloadFrom(ctx, status, time.Now().UTC(), false, false)
	keys, window := s.savedBoard.toRead()
	if !window {
		return false
	}
	keys = slices.DeleteFunc(keys, func(k trackerRefreshKey) bool { return tried[k] >= restartRefreshTries })
	if len(keys) == 0 {
		return true
	}
	fetch, onFetch := s.trackerRefresher().fetch, s.trackerRefresher().onFetch
	queue := make(chan trackerRefreshKey)
	snaps := make(chan github.WebhookItemSnapshot)
	var workers sync.WaitGroup
	var refused sync.Map
	for range min(parallel, len(keys)) {
		workers.Go(func() {
			for k := range queue {
				snap, err := fetch(github.WithWebhookDelivery(ctx, restartRefreshDeliveryID), k.repo, k.number, k.pr)
				if err != nil {
					if readNotSent(err) {
						refused.Store(k, true)
					}
					continue
				}
				snap.DeliveryID = restartRefreshDeliveryID
				snaps <- snap
			}
		})
	}
	go func() {
		defer func() {
			close(queue)
			workers.Wait()
			close(snaps)
		}()
		for _, k := range keys {
			select {
			case queue <- k:
			case <-ctx.Done():
				return
			}
		}
	}()
	// Each row is shown as soon as it is read.
	read := 0
	for snap := range snaps {
		read++
		s.applyWebhookItemSnapshots([]github.WebhookItemSnapshot{snap})
	}
	for _, k := range keys {
		// A read the budget guards held back was no try: the row is asked for
		// again when they let it through (hivecommons/hive#28250).
		if _, held := refused.Load(k); !held {
			tried[k]++
		}
	}
	if onFetch != nil {
		onFetch(len(keys))
	}
	if s.deps != nil && s.deps.Logger != nil {
		s.deps.Logger.Info("activity monitor rows read again after the restart", "asked", len(keys), "read", read)
	}
	return true
}

// readNotSent reports whether the hive itself held the read back, so GitHub
// was not asked.
func readNotSent(err error) bool {
	return errors.Is(err, github.ErrRateLimitCaution) || errors.Is(err, github.ErrAPIBudgetCritical) || errors.Is(err, github.ErrPacingShed)
}
