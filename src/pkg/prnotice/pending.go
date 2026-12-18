package prnotice

import (
	"time"
)

// Pending settle items (hivecommons/hive#25213).
//
// A stage-based event (sent back, stalled, needs-decision, ready for a
// person to merge) is not delivered when it is observed: it is parked
// here until the settle window closes, and only delivered if the PR is
// still where it was. Two identities are kept apart because they are
// re-checked differently:
//
//   - a stage visit is still valid only while the PR's current stage is
//     the same stage and its entered_at is the same instant. A PR that
//     left and came back has a newer entered_at, so the flap's item is
//     dropped instead of sending two notices;
//   - a health episode is still valid while the PR is still stalled. It
//     has no stage visit to compare, so the body's stages are carried on
//     the item for rendering.
//
// Merge and close never park: they are terminal and immediate.

// Key addresses one PR to a stage lookup.
type Key struct {
	Repo   string
	Number int
}

// StageVisit is what the stage store says about a PR right now. EnteredAt
// is the stage store's Record.EnteredAt: the instant the PR entered
// Stage. Stalled is the health label's state, independent of the stage.
type StageVisit struct {
	Stage     string
	EnteredAt time.Time
	Stalled   bool
}

// StageLookup reads the current stage visit of a PR; the bool is false
// when the PR is unknown to the store. #25215 supplies it from
// stagelabels' store plus its stalled check.
type StageLookup func(key Key) (StageVisit, bool)

// pendingIdentity is the (kind, stage) pair an observed transition parks
// as.
func pendingIdentity(n Notice) (PendingKind, bool) {
	switch n.Event {
	case EventStalled:
		return PendingHealth, true
	case EventSentBack, EventNeedsDecision, EventReadyToMerge:
		return PendingStage, true
	}
	return "", false
}

// newPending builds the item for a notice. entered is the instant the PR
// entered the stage (or became stalled); due is entered + settle.
func newPending(n Notice, entered time.Time, settle time.Duration) PendingItem {
	kind, _ := pendingIdentity(n)
	return PendingItem{
		Occurrence: n.Occurrence,
		Kind:       kind,
		Event:      n.Event,
		Repo:       n.Repo,
		Number:     n.Number,
		Title:      n.Title,
		URL:        n.URL,
		Author:     n.Author,
		AuthorKind: n.AuthorKind,
		Transition: n.Transition,
		FromStage:  n.FromStage,
		ToStage:    n.ToStage,
		EnteredAt:  entered,
		DueAt:      entered.Add(settle),
		MergedBy:   n.MergedBy,
		MergePath:  n.MergePath,
		ClosedBy:   n.ClosedBy,
		Channels:   append([]string(nil), n.Channels...),
	}
}

// noticeFromPending restores the renderable notice.
func noticeFromPending(p PendingItem) Notice {
	return Notice{
		Occurrence: p.Occurrence,
		Event:      p.Event,
		Repo:       p.Repo,
		Number:     p.Number,
		Title:      p.Title,
		URL:        p.URL,
		Author:     p.Author,
		AuthorKind: p.AuthorKind,
		Transition: p.Transition,
		FromStage:  p.FromStage,
		ToStage:    p.ToStage,
		EnteredAt:  p.EnteredAt,
		Stalled:    p.Kind == PendingHealth,
		MergedBy:   p.MergedBy,
		MergePath:  p.MergePath,
		ClosedBy:   p.ClosedBy,
		Channels:   append([]string(nil), p.Channels...),
	}
}

// settledAt reports whether p is still valid at now, given the PR's
// current visit. ok is false when the store does not know the PR, which
// is treated as "no longer settled" — a notice is never sent for a visit
// that cannot be confirmed.
func (p PendingItem) settledAt(visit StageVisit, ok bool) bool {
	if !ok {
		return false
	}
	switch p.Kind {
	case PendingHealth:
		return visit.Stalled
	default:
		if !stageSameVisit(p.ToStage, visit.Stage) {
			return false
		}
		if p.EnteredAt.IsZero() || visit.EnteredAt.IsZero() {
			// Without an entered_at on both sides there is nothing to
			// compare; the stage match above is the whole check.
			return true
		}
		return p.EnteredAt.Equal(visit.EnteredAt)
	}
}

// stageSameVisit compares a pending stage with the store's stage. The
// engine accepts either the display value ("085-needs-decision") or the
// bare slug ("needs-decision") from its emitters.
func stageSameVisit(pending, current string) bool {
	if pending == "" || current == "" {
		return pending == current
	}
	return stageMatches(pending, current)
}
