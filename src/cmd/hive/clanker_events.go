package main

import (
	"context"
	"sync"

	"github.com/hivecommons/hive/pkg/github"
)

// clankerEventQueue serializes the clanker-requested policy's webhook
// evaluations (hivecommons/hive#23935). The dashboard's webhook handler must
// answer GitHub quickly, so the hook only enqueues; one worker drains the
// queue, re-reads each PR and runs the same decision and executor the poll
// backstop uses. A PR already waiting is not queued twice, so a burst of
// deliveries for one PR costs one evaluation.
type clankerEventQueue struct {
	mu      sync.Mutex
	pending map[clankerEventKey]bool
	ch      chan clankerEvent
	run     func(ctx context.Context, repo string, number int, event github.ClankerEvent, sender string)
}

type clankerEventKey struct {
	repo   string
	number int
}

// clankerEvent is one queued evaluation: the PR and the delivery that named
// it, so a reopen is handled as a reopen rather than a fresh open.
type clankerEvent struct {
	key    clankerEventKey
	event  github.ClankerEvent
	sender string
}

// clankerEventQueueDepth bounds how many distinct PRs may wait; past it the
// hook drops the delivery and the governor poll's backstop picks the PR up
// within its 15-minute bound.
const clankerEventQueueDepth = 256

func newClankerEventQueue(run func(ctx context.Context, repo string, number int, event github.ClankerEvent, sender string)) *clankerEventQueue {
	return &clankerEventQueue{
		pending: map[clankerEventKey]bool{},
		ch:      make(chan clankerEvent, clankerEventQueueDepth),
		run:     run,
	}
}

// Enqueue is the dashboard.Dependencies.ClankerPREvent hook. It reports
// whether the PR was queued (false: already pending or queue full).
func (q *clankerEventQueue) Enqueue(repo string, number int, event, sender string) bool {
	if q == nil || repo == "" || number <= 0 {
		return false
	}
	key := clankerEventKey{repo: repo, number: number}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.pending[key] {
		return false
	}
	select {
	case q.ch <- clankerEvent{key: key, event: clankerEventOf(event), sender: sender}:
		q.pending[key] = true
		return true
	default:
		return false
	}
}

func clankerEventOf(action string) github.ClankerEvent {
	if action == "reopened" {
		return github.ClankerEventReopened
	}
	return github.ClankerEventOpened
}

// Run drains the queue until ctx ends.
func (q *clankerEventQueue) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-q.ch:
			q.mu.Lock()
			delete(q.pending, ev.key)
			q.mu.Unlock()
			if q.run != nil {
				q.run(ctx, ev.key.repo, ev.key.number, ev.event, ev.sender)
			}
		}
	}
}

// installClankerEvents builds the queue the dashboard webhook receiver feeds
// and starts its worker on the boot context. Idempotent, like
// installSentinelEvents.
func (b *boot) installClankerEvents() {
	if b.clankerEvents != nil {
		return
	}
	b.clankerEvents = newClankerEventQueue(func(ctx context.Context, repo string, number int, event github.ClankerEvent, sender string) {
		if b.ghClient != nil {
			b.ghClient.EvaluateClankerRequestedPR(ctx, repo, number, event, sender)
		}
	})
	ctx := b.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go runBackgroundLoop(b.logger, "clanker-events", func() { b.clankerEvents.Run(ctx) })
}

// clankerPREventFunc is the dashboard.Dependencies.ClankerPREvent hook.
func (b *boot) clankerPREventFunc() func(repo string, number int, event, sender string) bool {
	if b.clankerEvents == nil {
		return nil
	}
	return func(repo string, number int, event, sender string) bool {
		return b.clankerEvents.Enqueue(repo, number, event, sender)
	}
}
