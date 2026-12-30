package automerge

import (
	"strings"
	"sync"
	"time"
)

// nativeQueueVouchTTL bounds how long a lane's vouch stands without that
// lane evaluating the PR again. Every lane re-evaluates its PRs within a few
// minutes; a lane that stops (turned off, out of merge budget) stops
// vouching after this long.
const nativeQueueVouchTTL = 30 * time.Minute

// nativeQueueVouches remembers, per PR, which lanes last passed every merge
// gate and found the head in the base's native merge queue, or enqueued it
// there (hivecommons/hive#22294). Every lane enqueues as the App, so the
// queue entry itself cannot say which lane holds it: without this the lgtm
// queued lane withdrew the contributor lane's entry for lacking a Hive queue
// approval, and the contributor lane enqueued it again on its next pass.
//
// One set is shared process-wide (sharedNativeQueueVouches) because each
// sweep builds a fresh engine per lane. It is held in memory only: after a
// restart no lane vouches until it evaluates the PR again, so the queued
// lane withdraws exactly as it did before (fail closed).
type nativeQueueVouches struct {
	mu   sync.Mutex
	byPR map[string]map[string]nativeQueueVouch // stageKey → lane → vouch
}

type nativeQueueVouch struct {
	head string
	at   time.Time
}

var sharedNativeQueueVouches = &nativeQueueVouches{}

func (c *Engine) nativeQueueVouchesOrShared() *nativeQueueVouches {
	if c != nil && c.nativeQueueVouches != nil {
		return c.nativeQueueVouches
	}
	return sharedNativeQueueVouches
}

// nativeQueueVouchReason reports whether reason is tryNativeQueue's success:
// the lane passed every gate and the head is in the queue.
func nativeQueueVouchReason(reason string) bool {
	return reason == nativeQueueReason || strings.HasPrefix(reason, nativeQueueReason+":")
}

// note records lane's latest outcome for the PR at key: a queued outcome
// vouches for head; an outcome that loses merge eligibility
// (nativeQueueWithdrawReason) or names no reason or head drops that lane's
// vouch. A transient or no-op outcome — an API error, pending checks, a
// merge-train hold — leaves the vouch as it was, so one failed read during a
// long merge group does not let the queued lane withdraw the entry; the TTL
// still bounds a vouch the lane never renews.
func (v *nativeQueueVouches) note(key, lane, head, reason string, now time.Time) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for k, lanes := range v.byPR {
		for l, vouch := range lanes {
			if now.Sub(vouch.at) >= nativeQueueVouchTTL {
				delete(lanes, l)
			}
		}
		if len(lanes) == 0 {
			delete(v.byPR, k)
		}
	}
	if !nativeQueueVouchReason(reason) && head != "" && reason != "" && !nativeQueueWithdrawReason(reason) {
		return
	}
	if head == "" || !nativeQueueVouchReason(reason) {
		if lanes := v.byPR[key]; lanes != nil {
			delete(lanes, lane)
			if len(lanes) == 0 {
				delete(v.byPR, key)
			}
		}
		return
	}
	if v.byPR == nil {
		v.byPR = map[string]map[string]nativeQueueVouch{}
	}
	lanes := v.byPR[key]
	if lanes == nil {
		lanes = map[string]nativeQueueVouch{}
		v.byPR[key] = lanes
	}
	lanes[lane] = nativeQueueVouch{head: head, at: now}
}

// laneVouches reports whether lane itself vouches for head on the PR at key.
func (v *nativeQueueVouches) laneVouches(key, lane, head string, now time.Time) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	vouch, ok := v.byPR[key][lane]
	return ok && head != "" && vouch.head == head && now.Sub(vouch.at) < nativeQueueVouchTTL
}

// otherLane returns a lane other than lane that vouches for head on the PR
// at key, or "" when none does.
func (v *nativeQueueVouches) otherLane(key, lane, head string, now time.Time) string {
	if head == "" {
		return ""
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	for l, vouch := range v.byPR[key] {
		if l != lane && vouch.head == head && now.Sub(vouch.at) < nativeQueueVouchTTL {
			return l
		}
	}
	return ""
}

// queuedLaneAuthorityReason reports whether a queued-lane rejection speaks
// only to that lane's own authority — the lgtm label and the Hive queue
// approval a trusted merger left — rather than to the PR's merge
// eligibility. Such a reason withdraws an entry only when no other lane
// vouches for it; a hold, a change request, a draft or a closed PR withdraws
// whichever lane holds the entry.
func queuedLaneAuthorityReason(reason string) bool {
	switch reason {
	case "label-removed", autoMergeReasonNoHiveQueueApproval, autoMergeReasonUntrustedQueueApproval,
		"queue-approval-missing-head", "queue-approval-head-changed", "self-merge-ban", autoMergeReasonUntrustedMerger:
		return true
	}
	return false
}
