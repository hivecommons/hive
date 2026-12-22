package proverlap

import "time"

// Hand-out order around merge trains (hivecommons/hive#26263).
//
// Every merge into a base can make the members of a merge train stale
// again, so work spent on a waiting member is the work most likely to be
// redone. A pull request in no train has no such risk: once it is fixed,
// reviewed and merged it is gone. The hand-out rule therefore is:
//
//  1. a priority item first, in a train or not;
//  2. then pull requests outside every train;
//  3. then train members, and of a train only the front is offered for
//     rework whose only cause is its base (behind, or in conflict with a
//     member ahead of it): a waiting member is rebased when it reaches the
//     front, because any rebase before that is undone by the next merge
//     ahead of it.
//
// Train members come after the others only while more than
// HandoutPolicy.OutsideThreshold pull requests outside trains are waiting in
// the same repository, and never for longer than HandoutPolicy.MaxWait.
//
// Decide and ArrangeHandout are the one implementation. Every hand-out
// point calls them with its own items, so the role-work lanes, the relay's
// fix selection and any later caller cannot disagree. They decide order and
// the base-only withhold. They never make an item offerable that a lane's
// own admission refused.

// Defaults of the hand-out mode.
const (
	// DefaultHandoutOutsideThreshold is how many pull requests outside
	// trains may wait in a repository before train members are put after
	// them: none, so trains are worked as soon as nothing else is waiting.
	DefaultHandoutOutsideThreshold = 0
	// DefaultHandoutMaxWait bounds how long a train member is put after the
	// others or withheld for its turn.
	DefaultHandoutMaxWait = 4 * time.Hour
)

// Why a train member is not handed out now.
const (
	// HandoutWaitsForFront: the member is not the front of its train and its
	// only problem is its base.
	HandoutWaitsForFront = "merge_train_waits_for_front"
	// HandoutAfterOutside: the member is offered after the pull requests
	// outside trains.
	HandoutAfterOutside = "merge_train_after_outside"
)

// HandoutPolicy is the resolved hand-out mode.
type HandoutPolicy struct {
	// Enabled turns the rule on. Off, Decide changes nothing.
	Enabled bool
	// OutsideThreshold: train members are put after the others only while
	// more than this many pull requests outside trains are waiting in the
	// repository. Negative reads as zero.
	OutsideThreshold int
	// MaxWait: a train member that has waited this long is treated as a pull
	// request outside trains. Zero or less means DefaultHandoutMaxWait.
	MaxWait time.Duration
}

// HandoutFacts is what a hand-out point knows about one item.
type HandoutFacts struct {
	// Priority marks a priority item (github.PriorityItemClassifier).
	Priority bool
	// InTrain is true for a member of a merge train of two or more; Front
	// for the member at position 1.
	InTrain bool
	Front   bool
	// Position and Size are the member's seat, for the reason shown.
	Position int
	Size     int
	// BaseOnly is true when the work on offer exists only because of the
	// pull request's base: it is behind or conflicting and has no failing
	// check of its own and no changes requested.
	BaseOnly bool
	// WaitingSince is when the item began waiting for this hand-out; zero
	// means unknown, which never counts as starved.
	WaitingSince time.Time
	// OutsideWaiting is how many pull requests outside trains are ready or
	// reworkable in the item's repository right now.
	OutsideWaiting int
}

// HandoutDecision is Decide's answer for one item.
type HandoutDecision struct {
	// Withhold: do not offer the item now. Deferred: offer it after every
	// item that is not deferred. At most one is true.
	Withhold bool
	Deferred bool
	// NoRebase: the item may be worked on, but its branch must not be
	// rebased or updated, because it is a train member that is not the
	// front.
	NoRebase bool
	// Reason is HandoutWaitsForFront or HandoutAfterOutside, "" when the
	// item is handed out as usual.
	Reason string
	// Starved is true when MaxWait lifted a withhold or a deferral.
	Starved bool
}

// Decide applies the rule to one item.
func Decide(f HandoutFacts, policy HandoutPolicy, now time.Time) HandoutDecision {
	if !policy.Enabled || !f.InTrain {
		return HandoutDecision{}
	}
	waiting := !f.Front
	if f.Priority {
		// A priority item goes first wherever it is; a waiting member is
		// still not rebased before its turn unless the base is its only
		// problem, in which case the rebase is the work.
		return HandoutDecision{NoRebase: waiting && !f.BaseOnly}
	}
	maxWait := policy.MaxWait
	if maxWait <= 0 {
		maxWait = DefaultHandoutMaxWait
	}
	if !f.WaitingSince.IsZero() && now.Sub(f.WaitingSince) >= maxWait {
		return HandoutDecision{Starved: true, NoRebase: waiting && !f.BaseOnly}
	}
	if waiting && f.BaseOnly {
		return HandoutDecision{Withhold: true, Reason: HandoutWaitsForFront}
	}
	threshold := policy.OutsideThreshold
	if threshold < 0 {
		threshold = 0
	}
	if f.OutsideWaiting > threshold {
		return HandoutDecision{Deferred: true, NoRebase: waiting, Reason: HandoutAfterOutside}
	}
	return HandoutDecision{NoRebase: waiting}
}

// ArrangeHandout splits items into those offered and those withheld, and
// moves the deferred ones behind the rest. Both lists keep the order the
// items came in, so a caller's own order (operator pins, priority items
// with their starvation guard, oldest first) stands inside each group.
func ArrangeHandout[T any](items []T, decide func(T) HandoutDecision) (offered, withheld []T) {
	var deferred []T
	for _, item := range items {
		switch d := decide(item); {
		case d.Withhold:
			withheld = append(withheld, item)
		case d.Deferred:
			deferred = append(deferred, item)
		default:
			offered = append(offered, item)
		}
	}
	return append(offered, deferred...), withheld
}
