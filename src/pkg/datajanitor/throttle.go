package datajanitor

import (
	"context"
	"time"
)

// pacer spreads deletions out. CephFS serves every unlink from the MDS, which
// is shared with every other tenant; a burst of deletes from one hive must
// not become the load that starves the volume it is trying to protect.
type pacer struct {
	batch   int64
	pause   time.Duration
	sleep   func(ctx context.Context, d time.Duration)
	pending int64
}

func newPacer(s Settings, sleep func(context.Context, time.Duration)) *pacer {
	return &pacer{batch: int64(s.DeleteBatchFiles), pause: s.DeletePause, sleep: sleep}
}

// removed records n filesystem entries just deleted and sleeps one pause for
// each full batch accumulated. A large tree removed in one call is repaid
// afterwards, so the average rate holds.
func (p *pacer) removed(ctx context.Context, n int64) {
	if p.batch <= 0 || p.pause <= 0 {
		return
	}
	p.pending += n
	for p.pending >= p.batch && ctx.Err() == nil {
		p.pending -= p.batch
		p.sleep(ctx, p.pause)
	}
}

// sleepCtx waits d or until ctx is done.
func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
