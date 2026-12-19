package main

import (
	"sync"

	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// reviewKickDisplacementLimit is how many eval cycles an agent's planned
// review kick may be deferred behind that agent's own queue kick before the
// review kick goes first for one cycle. It mirrors
// governorKickDisplacementLimit, which bounds the opposite starvation.
const reviewKickDisplacementLimit = 2

// reviewKickFairness remembers, per agent, how many cycles a review-plan
// "review" kick was assembled but not delivered because another kick for the
// same agent was delivered first. An agent takes one kick per cycle, and a
// cadence reviewer has a queue kick due every cycle, so without this bound its
// review kicks are planned and deferred forever.
type reviewKickFairness struct {
	mu        sync.Mutex
	displaced map[string]int
}

func newReviewKickFairness() *reviewKickFairness {
	return &reviewKickFairness{displaced: map[string]int{}}
}

// reviewLaneFairness is package-level for the same reason as
// governorKickFairness: runEvalCycle has no state of its own.
var reviewLaneFairness = newReviewKickFairness()

// observeKickLanes feeds one dispatch pass to both fairness trackers.
func observeKickLanes(assembled, delivered []scheduler.KickMessage, reviewKickByMessage map[string]review.DispatchKick) {
	governorKickFairness.ObserveCycle(assembled, delivered, reviewKickByMessage)
	reviewLaneFairness.ObserveCycle(assembled, delivered, reviewKickByMessage)
}

// ReviewFirst reports whether this agent's review kick has been displaced
// reviewKickDisplacementLimit times and must go first this cycle.
func (f *reviewKickFairness) ReviewFirst(agent string) bool {
	if f == nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.displaced[agent] >= reviewKickDisplacementLimit
}

// ObserveCycle updates the counters from one dispatch pass. A delivered review
// kick resets its agent's count. A review kick left undelivered while a kick
// that is not from the review plan was delivered to the same agent counts one
// displacement. Anything else (no review kick this cycle, a failed send, a fix
// kick delivered first) leaves the count alone.
func (f *reviewKickFairness) ObserveCycle(assembled, delivered []scheduler.KickMessage, reviewKickByMessage map[string]review.DispatchKick) {
	if f == nil {
		return
	}
	hadReview := map[string]bool{}
	for _, msg := range assembled {
		if k, ok := reviewKickByMessage[reviewKickKey(msg)]; ok && k.Kind == "review" {
			hadReview[msg.Agent] = true
		}
	}
	reviewDelivered, otherDelivered := map[string]bool{}, map[string]bool{}
	for _, msg := range delivered {
		k, ok := reviewKickByMessage[reviewKickKey(msg)]
		switch {
		case !ok:
			otherDelivered[msg.Agent] = true
		case k.Kind == "review":
			reviewDelivered[msg.Agent] = true
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for agent := range hadReview {
		switch {
		case reviewDelivered[agent]:
			delete(f.displaced, agent)
		case otherDelivered[agent]:
			f.displaced[agent]++
		}
	}
}

// orderStarvedReviewKicksFirst moves the review kicks of each agent for which
// reviewFirst is true ahead of that agent's first message that is not from the
// review plan. Every other message keeps its place, so a fix kick that
// orderReviewFixKicksFirst already put first stays first.
func orderStarvedReviewKicksFirst(messages []scheduler.KickMessage, reviewKickByMessage map[string]review.DispatchKick, reviewFirst func(agent string) bool) []scheduler.KickMessage {
	starved := map[string][]scheduler.KickMessage{}
	for _, msg := range messages {
		if k, ok := reviewKickByMessage[reviewKickKey(msg)]; ok && k.Kind == "review" && reviewFirst(msg.Agent) {
			starved[msg.Agent] = append(starved[msg.Agent], msg)
		}
	}
	if len(starved) == 0 {
		return messages
	}
	out := make([]scheduler.KickMessage, 0, len(messages))
	placed := map[string]bool{}
	for _, msg := range messages {
		k, isPlan := reviewKickByMessage[reviewKickKey(msg)]
		isReview := isPlan && k.Kind == "review"
		if len(starved[msg.Agent]) > 0 && !placed[msg.Agent] && (isReview || !isPlan) {
			placed[msg.Agent] = true
			out = append(out, starved[msg.Agent]...)
		}
		if isReview && len(starved[msg.Agent]) > 0 {
			continue
		}
		out = append(out, msg)
	}
	return out
}
