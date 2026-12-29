package automerge

import (
	"strings"
	"time"
)

// BasePreparationMember is a copied persisted ticket, not live merge readiness.
// HeadSHA is the admitted head; a refresh may have changed the live head.
type BasePreparationMember struct {
	Number  int
	HeadSHA string
	// RefreshedHead is the head the hive's own base update made, on the front
	// that holds the slot; "" until that update is seen on GitHub.
	RefreshedHead string
	Since         time.Time
	ExpiresAt     time.Time
}

// BasePreparationSnapshot is authoritative persisted lifecycle evidence.
// Consumers must distinguish stale/mismatched tickets from live eligibility.
type BasePreparationSnapshot struct {
	Enabled bool
	Present bool
	Repo    string
	BaseRef string
	Owner   *BasePreparationMember
	Waiting []BasePreparationMember
	// Refreshing are the pull requests holding a refresh slot, the first
	// front leading, and Slots how many may hold one side by side.
	Refreshing []int
	Slots      int
	ObservedAt time.Time
	// History is the train's length over time, oldest first
	// (automerge_train_length_history.go).
	History []TrainLengthSample
}

// BasePreparationSnapshot never mutates/adopts/expires state or calls GitHub.
// An error is unavailable state, not evidence that the queue is empty.
func (c *Engine) BasePreparationSnapshot(repo, base string) (BasePreparationSnapshot, error) {
	out := BasePreparationSnapshot{Repo: repo, BaseRef: base, ObservedAt: c.now()}
	if !c.requireCurrentBaseFor(repo) {
		return out, nil
	}
	out.Enabled = true
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return out, nil
	}
	snapshot, err := c.preparationStore().ownerSnapshot(preparationKey(owner, name, base))
	if err != nil {
		return out, err
	}
	out.Present = snapshot.Present
	out.History = c.preparationStore().trainLengths().samples(preparationKey(owner, name, base), out.ObservedAt)
	member := func(candidate preparationCandidate) BasePreparationMember {
		return BasePreparationMember{Number: candidate.Number, HeadSHA: candidate.Head,
			Since: candidate.Since, ExpiresAt: candidate.Since.Add(c.preparationWindow())}
	}
	out.Slots = c.mergeTrainMaxConcurrentRefreshes(repo)
	if snapshot.Owner.Number != 0 {
		out.Refreshing = append(out.Refreshing, snapshot.Owner.Number)
		for _, p := range snapshot.Parallel {
			out.Refreshing = append(out.Refreshing, p.Number)
		}
		current := member(snapshot.Owner)
		current.RefreshedHead = snapshot.Attempt.Landed
		out.Owner = &current
	}
	for _, waiting := range snapshot.Waiters {
		out.Waiting = append(out.Waiting, member(waiting))
	}
	return out, nil
}
