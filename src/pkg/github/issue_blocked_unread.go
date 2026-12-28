package github

import (
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// What a restart forgets about a blocked issue (hivecommons/hive#27354).
//
// When the blocked-on marker is in a comment, the enumeration knows what the
// issue waits for only from what the blocked sweep remembered in this process
// (blockedOnSeen, Client.blockedOwnerReasons, Client.blockedOutsideReasons).
// A restart empties those, and until the sweep has read the issue's comments
// again the enumeration's reason is the bare `blocked`. That is not "nobody
// recorded why": the hive has not looked yet. BlockedReasonUnread says so, for
// blockedReasonUnreadGrace after the process started, so a reader can wait
// instead of asking a person.

// blockedReasonUnreadGrace is how long after the process started an issue the
// sweep has not read counts as unread. The sweep runs every five minutes and
// reads up to blockedSweepCommentLookups issues a pass; past the grace an
// issue it still has not reached is reported as it was before.
const blockedReasonUnreadGrace = 30 * time.Minute

// blockedScanMemory records which blocked issues the sweep has read the
// comments of since the process started. The zero value is ready to use.
type blockedScanMemory struct {
	mu      sync.Mutex
	started time.Time
	scanned map[string]bool
}

// start is when this memory began: its first use, which the enumeration makes
// within moments of the process starting.
func (m *blockedScanMemory) start(now time.Time) time.Time {
	if m.started.IsZero() {
		m.started = now
	}
	return m.started
}

func (m *blockedScanMemory) note(key string, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.start(now)
	if m.scanned == nil {
		m.scanned = map[string]bool{}
	}
	m.scanned[key] = true
}

func (m *blockedScanMemory) unread(key string, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.scanned[key] && now.Sub(m.start(now)) < blockedReasonUnreadGrace
}

// blockedScanKey keys an issue by its repository's name without the owner, so
// the sweep's spelling ("repo") and a row's ("owner/repo") meet.
func blockedScanKey(repo string, number int) string {
	if i := strings.LastIndex(repo, "/"); i >= 0 {
		repo = repo[i+1:]
	}
	return blockedOwnerKey(repo, number)
}

// noteBlockedScanned records that the sweep read repo#number's comments.
func (c *Client) noteBlockedScanned(repo string, number int) {
	c.blockedScans.note(blockedScanKey(repo, number), time.Now())
}

// BlockedReasonUnread reports that the blocked sweep has not read
// repo#number's comments since this process started, and that the process is
// young enough for that to be the likely reason the issue's blocked reason is
// bare.
func (c *Client) BlockedReasonUnread(repo string, number int, now time.Time) bool {
	if c == nil {
		return false
	}
	return c.blockedScans.unread(blockedScanKey(repo, number), now)
}

// blockedScannedSinceStart reports that the sweep has read repo#number's comments in
// this process, however long ago it started.
func (c *Client) blockedScannedSinceStart(repo string, number int) bool {
	if c == nil {
		return false
	}
	c.blockedScans.mu.Lock()
	defer c.blockedScans.mu.Unlock()
	return c.blockedScans.scanned[blockedScanKey(repo, number)]
}

// keepRecordedBlockedReason returns the reason the stage record should carry
// for a blocked issue: reason, unless it is the bare `blocked` only because
// this process has not read the issue's comments yet, and the record on disk
// still names what the issue waits for. The stage record is the one place a
// comment-held reason survives a restart (stageTrackerBlockedReasonSource reads
// it back), and the first enumeration after a restart, which runs before the
// blocked sweep, used to overwrite it with the bare label: the row then read
// "Blocked, and nobody recorded why" for a reason that was on record
// (hivecommons/hive#27631). Once the sweep has read the comments, a bare reason
// is the truth (the marker is gone) and it is recorded. An issue the sweep
// never reaches keeps its recorded reason for as long as it stays blocked.
func (c *Client) keepRecordedBlockedReason(store *stagelabels.Store, key, repo string, number int, reason string) string {
	if store == nil || !IsBareBlockedReason(reason) || c.blockedScannedSinceStart(repo, number) {
		return reason
	}
	if rec, ok := store.Get(key); ok && IsBlockedIssueReason(rec.Reason) && !IsBareBlockedReason(strings.TrimSpace(rec.Reason)) {
		return rec.Reason
	}
	return reason
}

// IsBareBlockedReason reports a blocked reason that names nothing: the label
// alone.
func IsBareBlockedReason(reason string) bool {
	return reason == blockedFilterReasonPrefix
}
