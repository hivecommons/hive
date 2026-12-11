package stageengine

import (
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Stage-label debounce (hivecommons/hive#22942).
//
// Every labeled/unlabeled event restarts the workflows a repository runs on
// `pull_request: types: [labeled, unlabeled]`, and a PR that bounces between
// two stages (070-fixing -> 050-review-pending on a push, back to 070 when
// CI is red again minutes later) moves its label each time. With
// governor.labels.stage.debounce set, a PR's stage-label move is written
// only once the desired stage has held for the window (trailing edge): a
// bounce that returns to the labelled stage inside the window writes
// nothing at all. The stage record moves at once, so lanes, dwell and
// stall timing never wait on the label. Never held: a terminal decision, a
// move into the merge queue, a PR with no stage label yet, and issues.
// Role, author-kind and stalled changes on an unchanged stage are written
// as before.

// pendingStageMove is the move a debounce is holding.
type pendingStageMove struct {
	stage stagelabels.Stage
	since time.Time
}

// holdStageMove reports whether the label write for d on f is held this
// pass. It runs under the per-Ref lock.
func (r *reconciler) holdStageMove(f Facts, d Decision) bool {
	key := f.Ref.Key()
	window := time.Duration(0)
	if r.opts.StageLabelDebounce != nil {
		window = r.opts.StageLabelDebounce()
	}
	if window <= 0 || f.Ref.Kind != stagelabels.PRItem || d.Terminal {
		r.pendingMoves.Delete(key)
		return false
	}
	cur := stagelabels.Current(f.Labels)
	if cur == stagelabels.None || d.Stage == stagelabels.None || d.Stage == cur || d.Stage == stagelabels.MergeQueue {
		r.pendingMoves.Delete(key)
		return false
	}
	now := r.opts.Now()
	if v, ok := r.pendingMoves.Load(key); ok {
		p := v.(pendingStageMove)
		if p.stage == d.Stage {
			if now.Sub(p.since) >= window {
				r.pendingMoves.Delete(key)
				return false
			}
			return true
		}
	}
	r.pendingMoves.Store(key, pendingStageMove{stage: d.Stage, since: now})
	r.opts.Logger.Debug("stage engine: holding the stage-label move until it is stable",
		"ref", f.Ref.String(), "from", cur.String(), "to", d.Stage.String(), "debounce", window.String())
	return true
}
