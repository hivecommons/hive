package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#24840: the fleet card shows "Not dispatched" only for a
// reason the contributor or an operator can act on, in plain words. Each
// FleetReworkBlocked* reason maps to its actionable flag here.

func assertReworkBlock(t *testing.T, fc FleetClanker, reasonPrefix string, actionable bool, notice string, at time.Time) {
	t.Helper()
	if !strings.HasPrefix(fc.PendingReworkBlocked, reasonPrefix) {
		t.Fatalf("reason = %q, want prefix %q", fc.PendingReworkBlocked, reasonPrefix)
	}
	if fc.PendingReworkBlockedActionable != actionable {
		t.Fatalf("actionable = %v, want %v (reason %q)", fc.PendingReworkBlockedActionable, actionable, fc.PendingReworkBlocked)
	}
	if fc.PendingReworkNotice != notice {
		t.Fatalf("notice = %q, want %q", fc.PendingReworkNotice, notice)
	}
	wantAt := ""
	if !at.IsZero() {
		wantAt = at.UTC().Format(time.RFC3339)
	}
	if fc.PendingReworkNoticeAt != wantAt {
		t.Fatalf("notice at = %q, want %q", fc.PendingReworkNoticeAt, wantAt)
	}
}

func TestFleetReworkBlockOfflineIsActionable(t *testing.T) {
	hub, _, store := reworkHub(t)
	gone := time.Now().Add(-2 * wsHeartbeatTimeout).Truncate(time.Second)
	fixConn(hub, "alice", fixCaps(capFixPRInterrupt), gone)
	noteRework(store, "org/r", 1, stagelabels.ReturnedToContributor, "alice")
	assertReworkBlock(t, snapshotFor(t, hub, "alice"), FleetReworkBlockedOffline, true, fleetReworkNoticeOffline, gone)
}

func TestFleetReworkBlockNoFixPRIsActionable(t *testing.T) {
	hub, _, store := reworkHub(t)
	fixConn(hub, "alice", fixCaps(), time.Now())
	noteRework(store, "org/r", 1, stagelabels.ReturnedToContributor, "alice")
	assertReworkBlock(t, snapshotFor(t, hub, "alice"), FleetReworkBlockedNoFixPR, true, fleetReworkNoticeNoFixPR, time.Time{})
}

// A relay that reported its own quota hold, and one the hub holds for
// quota, are both actionable, with the time the hold began.
func TestFleetReworkBlockQuotaHeldIsActionable(t *testing.T) {
	hub, _, store := reworkHub(t)
	now := time.Now()
	c := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), now)
	noteRework(store, "org/r", 1, stagelabels.ReturnedToContributor, "alice")
	hub.fixQueue().Enqueue("alice", fixqueue.Item{Repo: "org/r", Number: 1, Title: "fix"})
	hub.rememberFixOwner("alice", "org/r#1")

	relaySince := now.Add(-10 * time.Minute).Truncate(time.Second)
	c.mu.Lock()
	c.quotaHeld, c.quotaHeldAt = true, relaySince
	c.mu.Unlock()
	assertReworkBlock(t, snapshotFor(t, hub, "alice"), FleetReworkBlockedQuota, true, fleetReworkNoticeQuota, relaySince)

	c.mu.Lock()
	c.quotaHeld, c.quotaHeldAt = false, time.Time{}
	c.mu.Unlock()
	hubSince := now.Add(-5 * time.Minute).Truncate(time.Second)
	hub.quotaHoldMu.Lock()
	if hub.quotaHolds == nil {
		hub.quotaHolds = make(map[string]contributorQuotaHold)
	}
	hub.quotaHolds[identityOf(c)] = contributorQuotaHold{Identity: identityOf(c), Count: 1, HeldAt: hubSince, Until: now.Add(time.Hour)}
	hub.quotaHoldMu.Unlock()
	assertReworkBlock(t, snapshotFor(t, hub, "alice"), FleetReworkBlockedQuota, true, fleetReworkNoticeQuota, hubSince)
}

// Reasons that clear themselves are not actionable and carry no notice.
func TestFleetReworkBlockTransientReasonsAreNotActionable(t *testing.T) {
	t.Run("await ready", func(t *testing.T) {
		hub, _, store := reworkHub(t)
		fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
		noteRework(store, "org/r", 1, stagelabels.ReturnedToContributor, "alice")
		hub.fixQueue().Enqueue("alice", fixqueue.Item{Repo: "org/r", Number: 1, Title: "fix"})
		hub.rememberFixOwner("alice", "org/r#1")
		assertReworkBlock(t, snapshotFor(t, hub, "alice"), FleetReworkBlockedAwaitReady, false, "", time.Time{})
	})
	t.Run("lost delivery", func(t *testing.T) {
		hub, _, store := reworkHub(t)
		fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
		noteRework(store, "org/r", 1, stagelabels.ReturnedToContributor, "alice")
		assertReworkBlock(t, snapshotFor(t, hub, "alice"), FleetReworkBlockedLostDelivery, false, "", time.Time{})
	})
}
