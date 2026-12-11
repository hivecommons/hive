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
// move into the merge queue, a move away from a stage whose label means
// "the hive approved this head" (080/095/100), a PR with no stage label
// yet, and issues. A held pass keeps the labelled stage and still writes
// every non-stage label it would have written (role, author kind,
// `stage/stalled`, DCO, merge method, model labels).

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
	// cur must be a stage this kind can wear: keeping an issue-only stage
	// on a PR would be clamped to None by the writer and remove the label
	// during the hold instead of holding it.
	if cur == stagelabels.None || !cur.Applies(f.Ref.Kind) || d.Stage == stagelabels.None || d.Stage == cur || d.Stage == stagelabels.MergeQueue || approvalStage(cur) {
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

// approvalStage reports whether s is a stage whose label tells other
// readers (automerge's Prow self-satisfy pass, repository workflows) that
// the hive reviewed and approved the PR's current head: 080
// awaiting-merge-admission, 095 pre-merge-soak or 100 merge-queue. A move
// away from one is never held, so a new, unreviewed head cannot keep the
// approval label for the debounce window (the write-back side of the
// self-satisfy trust boundary).
func approvalStage(s stagelabels.Stage) bool {
	switch s {
	case stagelabels.AwaitingMergeAdmission, stagelabels.PreMergeSoak, stagelabels.MergeQueue:
		return true
	}
	return false
}

// keepStage returns want with only the stage held at the stage the item's
// labels carry (cur), keeping that label's model spelling. A debounced
// pass still writes every non-stage label it would have written, so role,
// author kind, stalled, DCO, merge-method, model and Clear changes land at
// once; only the stage label waits (hivecommons/hive#22942).
func keepStage(want stagelabels.Desired, cur stagelabels.Stage, labels []string) stagelabels.Desired {
	want.Stage = cur
	want.StageLabel = stageLabelOf(labels, cur)
	return want
}

// stageLabelOf is the label in labels that carries cur, in the spelling
// the item wears (a workflow model's own slug when it uses one). Empty
// when cur is None or labels carries no label for it.
func stageLabelOf(labels []string, cur stagelabels.Stage) string {
	if cur == stagelabels.None {
		return ""
	}
	for _, l := range labels {
		if s, ok := stagelabels.StageOfLabel(l); ok && s == cur {
			return l
		}
	}
	return ""
}
