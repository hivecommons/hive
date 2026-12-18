package dashboard

import (
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/governor"
)

func TestPaceOffloadRosterOneEntryPerLogin(t *testing.T) {
	hub := NewContributeWSHub(slog.Default(), nil)
	t.Cleanup(hub.Close)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	trusted := func(login, role string, pong time.Time) *ContributorConnection {
		c := coverageConn(login, role, pong)
		c.profile.TrustTier = "trusted"
		return c
	}
	held := trusted("bob", "", now)
	held.modelHold = &modelHold{}
	quota := trusted("carol", "", now)
	quota.quotaHeld = true

	hub.mu.Lock()
	hub.connections["alice-1"] = trusted("alice", "Reviewer", now)
	hub.connections["alice-2"] = trusted("alice", "scanner", now.Add(-wsHeartbeatTimeout-time.Second)) // stale, still busy
	hub.connections["bob"] = held
	hub.connections["carol"] = quota
	hub.connections["ghost"] = &ContributorConnection{role: "reviewer", lastPong: now} // no login
	hub.mu.Unlock()

	got := hub.PaceOffloadRoster(now)
	want := []governor.PaceContributor{
		{ID: "alice", Online: true, Tier: "trusted", ModelAccepted: true, BusyRoles: []string{"reviewer", "scanner"}},
		{ID: "bob", Online: true, Tier: "trusted"},
		{ID: "carol", Tier: "trusted"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("roster\n got %+v\nwant %+v", got, want)
	}
}

func TestPaceOffloadRosterNilHub(t *testing.T) {
	var hub *ContributeWSHub
	if got := hub.PaceOffloadRoster(time.Now()); got != nil {
		t.Fatalf("nil hub roster = %+v, want nil", got)
	}
}
