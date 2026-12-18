package main

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	spoke "github.com/hivecommons/hive/pkg/hub/spoke"
)

// withFreshOwnerGrace swaps in a fresh grace state and a controllable clock
// (the function returned moves the clock), restored on cleanup.
func withFreshOwnerGrace(t *testing.T) (*ownerGrace, func(time.Time)) {
	t.Helper()
	prevGrace, prevClock := hiveOwnerGrace, ownerGraceClock
	grace := &ownerGrace{}
	now := time.Now()
	hiveOwnerGrace = grace
	ownerGraceClock = func() time.Time { return now }
	t.Cleanup(func() { hiveOwnerGrace, ownerGraceClock = prevGrace, prevClock })
	return grace, func(at time.Time) { now = at }
}

// TestOwnerGraceWindow pins hivecommons/hive#25018: a login the hub's list
// dropped keeps owner protection for ownerGraceWindow and loses it after;
// a login that returns to the list has its grace entry forgotten.
func TestOwnerGraceWindow(t *testing.T) {
	grace, setNow := withFreshOwnerGrace(t)
	start := time.Now()
	setNow(start)

	grace.noteChange([]string{"alice", "bob"}, []string{"bob"}, start)

	if !grace.recent("alice", start.Add(29*time.Minute)) {
		t.Error("a login dropped this heartbeat must still be in grace at 29 minutes")
	}
	if grace.recent("alice", start.Add(31*time.Minute)) {
		t.Error("a login dropped this heartbeat must be out of grace at 31 minutes")
	}
	if grace.recent("bob", start) {
		t.Error("a login that never left the list must not be in grace")
	}
	if grace.recent("carol", start) {
		t.Error("a login that was never on the list must not be in grace")
	}

	// Back on the list: the grace entry is gone.
	grace.noteChange([]string{"bob"}, []string{"alice", "bob"}, start.Add(32*time.Minute))
	if grace.recent("alice", start.Add(32*time.Minute)) {
		t.Error("a login back on the list must have its grace entry forgotten")
	}

	// The map is keyed lower-case: a differently-cased drop still matches.
	grace.noteChange([]string{"Dave"}, []string{}, start.Add(33*time.Minute))
	if !grace.recent("dave", start.Add(34*time.Minute)) {
		t.Error("grace must match a login case-insensitively")
	}

	// A long-quiet map does not grow: entries older than the window are
	// dropped on the next change.
	grace.noteChange([]string{}, []string{"erin"}, start.Add(90*time.Minute))
	grace.mu.Lock()
	if len(grace.removed) != 0 {
		t.Errorf("stale grace entries were not dropped: %v", grace.removed)
	}
	grace.mu.Unlock()
}

// TestDashboardOwnerLoginGraceAcrossShortHeartbeat: the PR owner check
// (StageLabelPolicy.OwnerAuthor, merge_eligibility.go) keeps protecting a
// login the hub's list dropped for one heartbeat, inside the grace window —
// the list itself (sign-in, chat) still reads as delivered.
func TestDashboardOwnerLoginGraceAcrossShortHeartbeat(t *testing.T) {
	_, setNow := withFreshOwnerGrace(t)
	start := time.Now()
	setNow(start)

	cfg := &config.Config{}
	cfg.Dashboard.AuthorizedUsers = []string{"alice:owner", "bob:read-write"}
	isOwner := dashboardOwnerLogin(cfg)

	if !isOwner("alice") || !isOwner("Alice") {
		t.Fatal("a login on the list must be an owner")
	}
	if isOwner("carol") {
		t.Fatal("a login never on the list must not be an owner")
	}

	// One short heartbeat drops alice; the delivered list no longer names her.
	cfg.Dashboard.AuthorizedUsers = []string{"bob:read-write"}
	hiveOwnerGrace.noteChange([]string{"alice", "bob"}, []string{"bob"}, start)

	setNow(start.Add(29 * time.Minute))
	if !isOwner("alice") {
		t.Error("a login dropped for one heartbeat must stay an owner inside the grace window")
	}
	setNow(start.Add(31 * time.Minute))
	if isOwner("alice") {
		t.Error("a login dropped for longer than the grace window must not be an owner")
	}
}

// TestBootHeartbeatWith_AuthorizedUsersUpdateNamesLogins: the "authorized
// users updated" line must name the logins added and removed
// (hivecommons/hive#25018) — counts alone cannot say who changed — and the
// dropped login must be remembered for the grace window.
func TestBootHeartbeatWith_AuthorizedUsersUpdateNamesLogins(t *testing.T) {
	grace, _ := withFreshOwnerGrace(t)
	f := newBootHeartbeatFake()
	cfg := bootHeartbeatConfig()
	cfg.Dashboard.AuthorizedUsers = []string{"alice:owner", "bob:read"}
	b := newBootHeartbeatBoot(t, f, cfg)
	b.bootHeartbeatWith(f.deps)

	users := heartbeatCallback[spoke.AuthorizedUsersCallback](t, f)
	users([]string{"bob:read", "carol:read-write"}, nil)

	logged := f.log.String()
	if !strings.Contains(logged, "authorized users updated") {
		t.Fatalf("update not logged:\n%s", logged)
	}
	for _, want := range []string{"alice", "carol", "added", "removed"} {
		if !strings.Contains(logged, want) {
			t.Errorf("the update log line lacks %q:\n%s", want, logged)
		}
	}
	if !grace.recent("alice", time.Now()) {
		t.Error("the dropped login must be remembered for the grace window")
	}
	if !sameStringSlice(cfg.Dashboard.AuthorizedUsers, []string{"bob:read", "carol:read-write"}) {
		t.Errorf("authorized users not reconciled: %v", cfg.Dashboard.AuthorizedUsers)
	}
}
