package notify

import (
	"sort"
	"time"
)

// Per-channel delivery tallies for the dashboard's failure signal
// (hivecommons/hive#26056).
//
// A dead webhook used to be invisible end to end: the sender logs deduped
// Warns, and /api/health, /metrics and the dashboard stayed green while
// every alert silently stopped. Every channel funnels its Outcome through
// recordDelivery, so the cumulative counts and the per-channel failure
// streak are queryable without touching the log.

// ChannelDeliverySnapshot is a point-in-time copy of one notification
// channel's outcome tally.
type ChannelDeliverySnapshot struct {
	// Channel is the channel name: ntfy, slack or discord.
	Channel string `json:"channel"`
	// Sent / Failed / RateLimited are cumulative since process start.
	// RateLimited counts sends the channel's own cooldown held back (dropped
	// during a 429 cooldown, or answered with a 429): delivered to no one,
	// but not rejected either.
	Sent        int64 `json:"sent"`
	Failed      int64 `json:"failed"`
	RateLimited int64 `json:"rate_limited"`
	// ConsecutiveFailed is the failure streak: failed sends since the last
	// accepted one. Zero when the last send succeeded.
	ConsecutiveFailed int `json:"consecutive_failed"`
	// LastSent is zero when the channel never accepted a send.
	LastSent time.Time `json:"last_sent"`
}

// recordDelivery tallies one outcome for channel. Safe for concurrent use
// (senders run in their own goroutines).
func (n *Notifier) recordDelivery(channel string, out Outcome) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.channelDelivery == nil {
		n.channelDelivery = make(map[string]*channelDelivery)
	}
	c := n.channelDelivery[channel]
	if c == nil {
		c = &channelDelivery{}
		n.channelDelivery[channel] = c
	}
	switch out {
	case OutcomeSent:
		c.sent++
		c.consecutiveFailed = 0
		c.lastSent = time.Now()
	case OutcomeFailed:
		c.failed++
		c.consecutiveFailed++
	case OutcomeRateLimited:
		c.rateLimited++
	}
}

// DeliverySnapshots returns every channel's outcome tally, sorted by channel
// name. Empty when nothing has been sent yet.
func (n *Notifier) DeliverySnapshots() []ChannelDeliverySnapshot {
	n.mu.Lock()
	defer n.mu.Unlock()
	snaps := make([]ChannelDeliverySnapshot, 0, len(n.channelDelivery))
	for name, c := range n.channelDelivery {
		snaps = append(snaps, ChannelDeliverySnapshot{
			Channel:           name,
			Sent:              c.sent,
			Failed:            c.failed,
			RateLimited:       c.rateLimited,
			ConsecutiveFailed: c.consecutiveFailed,
			LastSent:          c.lastSent,
		})
	}
	sort.Slice(snaps, func(i, j int) bool { return snaps[i].Channel < snaps[j].Channel })
	return snaps
}
