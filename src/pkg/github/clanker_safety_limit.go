package github

import (
	"sort"
	"sync"
	"time"
)

// The per-repository hourly safety limit for automatic clanker-requested
// closes (hivecommons/hive#23935). A flood of PRs must not turn into a flood
// of closes: beyond the limit, further PRs that would be closed are parked
// instead. Operator-confirmed backlog closes and silent re-closes of an
// author's reopen do not count toward it.

// ClankerRequestedHourlyCloseLimit is the maximum number of automatic closes
// per repository per hour.
const ClankerRequestedHourlyCloseLimit = 60

// clankerSafetyWindow is the rolling window the limit counts over.
const clankerSafetyWindow = time.Hour

// clankerSafetyLimit is the per-repository rolling window of automatic close
// timestamps. It is seeded at boot from the last hour's audit rows so the
// count survives a restart.
type clankerSafetyLimit struct {
	mu     sync.Mutex
	closes map[string][]time.Time
}

func (l *clankerSafetyLimit) record(repo string, now time.Time) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closes == nil {
		l.closes = map[string][]time.Time{}
	}
	l.closes[repo] = append(l.pruneLocked(l.closes[repo], now), now)
}

func (l *clankerSafetyLimit) countLocked(repo string, now time.Time) int {
	cutoff := now.Add(-clankerSafetyWindow)
	n := 0
	for _, at := range l.closes[repo] {
		if !at.Before(cutoff) {
			n++
		}
	}
	return n
}

func (l *clankerSafetyLimit) pruneLocked(times []time.Time, now time.Time) []time.Time {
	cutoff := now.Add(-clankerSafetyWindow)
	kept := times[:0]
	for _, at := range times {
		if !at.Before(cutoff) {
			kept = append(kept, at)
		}
	}
	return kept
}

// allows reports whether one more automatic close in repo fits the limit.
func (l *clankerSafetyLimit) allows(repo string, now time.Time) bool {
	if l == nil {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.countLocked(repo, now) < ClankerRequestedHourlyCloseLimit
}

// reachedUntil returns, for every repository whose limit is reached now,
// when it stops being reached: the moment the window's oldest close ages
// out.
func (l *clankerSafetyLimit) reachedUntil(now time.Time) map[string]time.Time {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := now.Add(-clankerSafetyWindow)
	out := map[string]time.Time{}
	for repo, times := range l.closes {
		var inWindow []time.Time
		for _, at := range times {
			if !at.Before(cutoff) {
				inWindow = append(inWindow, at)
			}
		}
		if len(inWindow) < ClankerRequestedHourlyCloseLimit {
			continue
		}
		sort.Slice(inWindow, func(i, j int) bool { return inWindow[i].Before(inWindow[j]) })
		// The limit lifts once fewer than the limit remain in the window.
		out[repo] = inWindow[len(inWindow)-ClankerRequestedHourlyCloseLimit].Add(clankerSafetyWindow)
	}
	return out
}

// seed replays close timestamps recorded before a restart. Older entries
// fall outside the window and are dropped on the next prune.
func (l *clankerSafetyLimit) seed(repo string, at []time.Time) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closes == nil {
		l.closes = map[string][]time.Time{}
	}
	l.closes[repo] = append(l.closes[repo], at...)
}

// SeedClankerRequestedCloses replays a repository's recorded automatic-close
// timestamps into the safety limit, for boot-time seeding from the audit log.
func (c *Client) SeedClankerRequestedCloses(repo string, at []time.Time) {
	if c == nil {
		return
	}
	c.reporterTrustMu.Lock()
	lim := c.clankerSafety
	if lim == nil {
		lim = &clankerSafetyLimit{}
		c.clankerSafety = lim
	}
	c.reporterTrustMu.Unlock()
	lim.seed(repo, at)
}

// clankerSafetyLimitAllows reports whether repo may take one more automatic
// close this hour. The limit is keyed by the qualified repository name, the
// same key the boot-time seed uses, so a bare or qualified spelling of one
// repository shares one count.
func (c *Client) clankerSafetyLimitAllows(repo string, now time.Time) bool {
	c.reporterTrustMu.RLock()
	lim := c.clankerSafety
	c.reporterTrustMu.RUnlock()
	return lim.allows(c.clankerRepoKey(repo), now)
}

// clankerRecordSafetyClose counts one automatic close against the limit.
// Re-closes and backlog closes never call this.
func (c *Client) clankerRecordSafetyClose(repo string, now time.Time) {
	c.reporterTrustMu.Lock()
	lim := c.clankerSafety
	if lim == nil {
		lim = &clankerSafetyLimit{}
		c.clankerSafety = lim
	}
	c.reporterTrustMu.Unlock()
	lim.record(c.clankerRepoKey(repo), now)
}
