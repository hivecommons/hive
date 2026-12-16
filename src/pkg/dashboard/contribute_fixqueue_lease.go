package dashboard

import (
	"context"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/github/automerge"
)

// Bounded lease on a dispatched fix-pr task (hivecommons/hive#24607).
//
// A fix handed to a contributor's relay used to wait on that relay for good:
// offline, busy with another hive, or out of capacity, the dispatch stayed
// booked and its PR with it, and only that relay's next `ready` could free
// it. The scheduler now leases every dispatch to the relay instance that took
// it. The hub renews the lease on each lifecycle tick while the holder is
// live, and settles it on completion, failure or decline as before. A lease
// that runs out is released in a fixed order: to another live relay of the
// same identity first, and when there is none, to the hive lane (stage 074
// adoption) with the release recorded: who released it and why.

const (
	// fixLeaseReleasedBy is who a hive-lane release names: this hub's own
	// lease sweep, not an operator.
	fixLeaseReleasedBy = "hive:fix-lease-sweep"

	// Why the holder stopped renewing, read at expiry.
	fixLeaseHolderGone      = "relay-disconnected"
	fixLeaseHolderStale     = "relay-heartbeat-stale"
	fixLeaseHolderElsewhere = "relay-busy-elsewhere"
	fixLeaseHolderSilent    = "relay-not-renewing"
)

var _ automerge.ContributorLeaseReleaseSource = (*ContributeWSHub)(nil)

// fixLeaseRelay names the relay instance a lease is bound to: the
// contributor identity (session-scoped) and the connection carrying it.
func fixLeaseRelay(c *ContributorConnection) string {
	if c == nil {
		return ""
	}
	id := identityOf(c)
	if c.connID == "" {
		return id
	}
	return id + "@" + c.connID
}

// bindFixLease binds dispatch id's lease to c, renewing it.
func (h *ContributeWSHub) bindFixLease(c *ContributorConnection, user, id string) {
	h.fixQueue().BindLease(user, id, fixLeaseRelay(c))
}

// fixLeaseHolderLive reports whether c counts as a live holder: a fresh
// heartbeat within the presence window and not working another hive's task.
// c.mu must be held.
func fixLeaseHolderLiveLocked(c *ContributorConnection, now time.Time, window time.Duration) bool {
	return c.profile != nil && !c.lastPong.IsZero() && now.Sub(c.lastPong) <= window && !c.busyElsewhere
}

// renewFixLeases renews the lease of every fix-pr task a live connection
// holds. A connection that is not live renews nothing, so its leases run
// down.
func (h *ContributeWSHub) renewFixLeases(sched *fixqueue.Scheduler, now time.Time) {
	type held struct {
		user, relay string
		ids         []string
	}
	window := h.presenceWindow()
	var all []held
	h.mu.RLock()
	for _, c := range h.connections {
		c.mu.Lock()
		if len(c.fixTasks) > 0 && fixLeaseHolderLiveLocked(c, now, window) {
			hd := held{user: c.profile.GitHubUsername, relay: fixLeaseRelay(c)}
			for id := range c.fixTasks {
				hd.ids = append(hd.ids, id)
			}
			all = append(all, hd)
		}
		c.mu.Unlock()
	}
	h.mu.RUnlock()
	for _, hd := range all {
		for _, id := range hd.ids {
			sched.RenewLease(hd.user, id, hd.relay)
		}
	}
}

// fixLeaseHolderState says why relay stopped renewing user's lease.
func (h *ContributeWSHub) fixLeaseHolderState(user, relay string, now time.Time) string {
	window := h.presenceWindow()
	conns, _ := h.liveConnectionsFor(user, now)
	for _, c := range conns {
		c.mu.Lock()
		match := fixLeaseRelay(c) == relay
		stale := c.lastPong.IsZero() || now.Sub(c.lastPong) > window
		elsewhere := c.busyElsewhere
		c.mu.Unlock()
		if !match {
			continue
		}
		switch {
		case stale:
			return fixLeaseHolderStale
		case elsewhere:
			return fixLeaseHolderElsewhere
		}
		return fixLeaseHolderSilent
	}
	return fixLeaseHolderGone
}

// dropExpiredFixTask forgets dispatch id on every connection of user that
// still holds it, so a late report from the old holder settles nothing.
func (h *ContributeWSHub) dropExpiredFixTask(user, id string) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, c := range h.connections {
		c.mu.Lock()
		if c.profile != nil && strings.EqualFold(c.profile.GitHubUsername, user) {
			if _, ok := c.fixTasks[id]; ok {
				c.dropFixTaskLocked(id)
			}
		}
		c.mu.Unlock()
	}
}

// otherLiveFixRelays returns user's live, fix-pr-capable connections that
// held none of the expired leases in holders.
func (h *ContributeWSHub) otherLiveFixRelays(user string, holders map[string]bool, now time.Time) []*ContributorConnection {
	window := h.presenceWindow()
	conns, online := h.liveConnectionsFor(user, now)
	if !online {
		return nil
	}
	var out []*ContributorConnection
	for _, c := range conns {
		if !relaySupportsFixPR(c) {
			continue
		}
		c.mu.Lock()
		ok := fixLeaseHolderLiveLocked(c, now, window) && !holders[fixLeaseRelay(c)]
		c.mu.Unlock()
		if ok {
			out = append(out, c)
		}
	}
	return out
}

// sweepFixLeases renews live holders' leases, then releases every expired
// one: back to user's queue and on to another live relay of the same
// identity when there is one, otherwise to the hive lane with the release
// recorded. It returns how many dispatches expired.
func (h *ContributeWSHub) sweepFixLeases(now time.Time) int {
	h.fixQueueMu.Lock()
	sched := h.fixSched
	h.fixQueueMu.Unlock()
	if sched == nil {
		return 0
	}
	h.renewFixLeases(sched, now)
	expired := sched.ExpireLeases()
	n := 0
	for user, ds := range expired {
		holders := map[string]bool{}
		why := map[string]string{}
		for _, d := range ds {
			n++
			holders[d.Lease.Relay] = true
			why[d.ID] = h.fixLeaseHolderState(user, d.Lease.Relay, now)
			h.dropExpiredFixTask(user, d.ID)
		}
		if others := h.otherLiveFixRelays(user, holders, now); len(others) > 0 {
			for _, d := range ds {
				h.logger.Info("[contribute-ws] fix-pr lease expired; offered to another relay of the same identity",
					"username", user, "task", d.ID, "relay", d.Lease.Relay, "reason", why[d.ID], "prs", len(d.Items))
			}
			h.dispatchFixes(user, others, false)
			continue
		}
		for _, d := range ds {
			reason := fixqueue.ReasonLeaseExpired + ": " + why[d.ID]
			for _, r := range sched.ReleaseToHive(user, d, fixLeaseReleasedBy, reason) {
				h.forgetFixOwner(user, fixqueue.Key(r.Repo, r.Number))
				h.logger.Warn("[contribute-ws] fix-pr lease expired with no live relay of the identity; released to the hive lane",
					"username", user, "task", d.ID, "pr", fixqueue.Key(r.Repo, r.Number),
					"relay", r.Relay, "released_by", r.By, "reason", r.Reason)
			}
		}
	}
	return n
}

// FixLeaseRelease returns the hive-lane release recorded for repo#number
// ("owner/name"), if its lease expired with no live relay to take it.
func (h *ContributeWSHub) FixLeaseRelease(repo string, number int) (fixqueue.Release, bool) {
	h.fixQueueMu.Lock()
	sched := h.fixSched
	h.fixQueueMu.Unlock()
	if sched == nil {
		return fixqueue.Release{}, false
	}
	return sched.Released(repo, number)
}

// LeaseReleased implements automerge.ContributorLeaseReleaseSource: login's
// lease on repo#number expired with no live relay of theirs to take it, so
// the hive lane may adopt the PR now rather than wait out the grace.
func (h *ContributeWSHub) LeaseReleased(_ context.Context, login, repo string, number int) bool {
	r, ok := h.FixLeaseRelease(repo, number)
	return ok && strings.EqualFold(r.Owner, strings.TrimSpace(login))
}
