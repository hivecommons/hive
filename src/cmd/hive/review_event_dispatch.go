package main

import (
	"fmt"
	"sort"
	"sync/atomic"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/review/eventdispatch"
)

// reviewFixerAvailability adds runtime liveness only for opted-in hives.
func reviewFixerAvailability(cfg *config.Config, mgr crux.Runtime) func(string) bool {
	if cfg.Review.EffectiveFixerFallbackAfterUndeliverable() == 0 {
		return nil
	}
	return agentAvailability(cfg, mgr)
}

func reviewDispatchAgentBlocked(mgr crux.Runtime) func(string) bool {
	if mgr == nil {
		return nil
	}
	return func(name string) bool {
		proc, err := mgr.GetStatusFast(name)
		return err == nil && proc != nil &&
			(proc.Paused || proc.State == crux.StatePaused ||
				proc.QuotaExhausted || proc.NeedsLogin)
	}
}

// activeReviewEvents is the boot's webhook review dispatcher, read by
// planReviewDispatch, which runs inside runEvalCycle with no *boot of its own.
var activeReviewEvents atomic.Pointer[eventdispatch.Dispatcher]

// installReviewEvents builds the webhook review dispatcher and its wake
// channel (hivecommons/hive#11091). The dashboard webhook receiver enqueues
// into it; runLoop drains its wakes.
func (b *boot) installReviewEvents() {
	if b.reviewEvents == nil {
		b.reviewEvents = eventdispatch.New(eventdispatch.Options{})
	}
	if b.reviewWake == nil {
		b.reviewWake = make(chan struct{}, 1)
	}
	if b.verdictWaker == nil {
		b.verdictWaker = newWebhookWaker(
			func() time.Duration { return 0 },
			func() time.Duration { return b.cfg.WebhookWakeMinGap() },
		)
	}
	if b.verdictTrigger == nil {
		b.verdictTrigger = automerge.NewSweepTrigger(nil)
	}
	activeReviewEvents.Store(b.reviewEvents)
}

// startReviewEvents runs the dispatcher until the boot context ends.
func (b *boot) startReviewEvents() {
	if b.reviewEvents == nil || b.reviewWake == nil || b.ctx == nil {
		return
	}
	go b.reviewEvents.Run(b.ctx, b.wakeForReviewEvents)
}

// wakeForReviewEvents asks the governor loop for an early eval cycle. The
// send never blocks: a wake already pending covers this batch too.
func (b *boot) wakeForReviewEvents(batch []eventdispatch.Entry) {
	if b.logger != nil {
		for _, e := range batch {
			b.logger.Info("review webhook dispatch due", "repo", e.Repo, "pr", e.Number,
				"head_sha", e.HeadSHA, "action", e.Action, "coalesced", e.Coalesced)
		}
	}
	select {
	case b.reviewWake <- struct{}{}:
	default:
	}
}

// wakeForReviewVerdict is the github.ReviewVerdictHook: the relay recorded a
// verdict bound to a review dispatch, so the head that wrote it is free and
// the PR may be ready for its next head or its decision kick. Without this
// the next kick waited for an unrelated webhook or the eval cadence
// (hivecommons/hive#14705). The first verdict wakes the loop at once; later
// ones inside governor.webhook_wake_min_gap_s fold into one wake at the end
// of the gap, so a burst of verdicts costs one cycle.
func (b *boot) wakeForReviewVerdict(repo string, number int) {
	if b == nil || b.verdictWaker == nil {
		return
	}
	b.verdictWaker.Request(fmt.Sprintf("%s#%d", repo, number))
}

// sweepSettledReview hands a pull request whose review just finished to the
// merge lanes' verdict pass.
func (b *boot) sweepSettledReview(repo string, number int) {
	if b == nil {
		return
	}
	b.verdictTrigger.NotifyPullRequests(repo, number)
}

// verdictWakeChan is the loop's receive side; nil when the waker is not
// installed so the select case never fires.
func (b *boot) verdictWakeChan() <-chan webhookWakeBatch {
	if b.verdictWaker == nil {
		return nil
	}
	return b.verdictWaker.out
}

// prioritizeEventPRs moves PRs whose current head a review webhook fired for
// to the front, keeping order otherwise. PlanDispatch walks the list in order
// and still applies every gate, so this changes who is first, not who is
// eligible.
func prioritizeEventPRs(prs []review.PullRequest, d *eventdispatch.Dispatcher) []review.PullRequest {
	if d == nil || len(prs) < 2 {
		return prs
	}
	event := make([]bool, len(prs))
	found := false
	for i, pr := range prs {
		event[i] = d.Trigger(pr.Repo, pr.Number, pr.HeadSHA) == eventdispatch.TriggerEvent
		found = found || event[i]
	}
	if !found {
		return prs
	}
	idx := make([]int, len(prs))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(i, j int) bool { return event[idx[i]] && !event[idx[j]] })
	out := make([]review.PullRequest, len(prs))
	for i, k := range idx {
		out[i] = prs[k]
	}
	return out
}
