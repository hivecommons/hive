package hub

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// resetAccessListHold clears the package-shared hold state around a test, so
// one test's scans cannot trip (or arm) the hold for the next. The hold is
// hub-process-wide by design (one user-store scan serves every hive), which
// is exactly why the tests must not share it.
func resetAccessListHold(t *testing.T) {
	t.Helper()
	hubAccessListHold.reset()
	t.Cleanup(func() { hubAccessListHold.reset() })
}

// makeRecordUnreadable replaces a user's record file with a DIRECTORY of the
// same name, the issue's own recipe: ReadDir lists it, ReadFile on it returns
// EISDIR, and the failure holds even when the tests run as root.
func makeRecordUnreadable(t *testing.T, login string) {
	t.Helper()
	p := filepath.Join(saasUsersDir, login+".json")
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(p, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(p) })
}

// grantUser writes (or rewrites) a user record holding one role on hiveID.
func grantUser(t *testing.T, login, hiveID, role string) {
	t.Helper()
	u := ensureSaaSUser(login)
	u.GitHubUsername = login
	if u.Hives == nil {
		u.Hives = map[string]string{}
	}
	u.Hives[hiveID] = role
	if err := saveSaaSUser(u); err != nil {
		t.Fatal(err)
	}
}

// sortedList lower-cases and sorts an access list so assertions are order-
// and case-insensitive.
func sortedList(entries []string) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, strings.ToLower(e))
	}
	sort.Strings(out)
	return out
}

// holdClock pins the hold's clock for a test and returns a function that
// moves it forward.
func holdClock(t *testing.T) func(time.Duration) {
	t.Helper()
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	prev := accessHoldNow
	accessHoldNow = func() time.Time { return now }
	t.Cleanup(func() { accessHoldNow = prev })
	return func(d time.Duration) { now = now.Add(d) }
}

func sameList(got, want []string) bool {
	sort.Strings(want)
	return strings.Join(sortedList(got), ",") == strings.Join(want, ",")
}

// TestAccessListHold_BoundedByTimeThenReadableListAndAlert pins the core
// scenario of hivecommons/hive#25035: one unreadable record holds the list
// until the hold has lasted HIVE_HUB_ACCESS_HOLD_FOR (default 30m); after that
// the list built from the readable records goes out and an alert names the
// unreadable file and how long the hold lasted; the first complete scan after
// a repair clears the alert and restores the whole list.
func TestAccessListHold_BoundedByTimeThenReadableListAndAlert(t *testing.T) {
	resetAccessListHold(t)
	advance := holdClock(t)
	cleanup := helperSetupTempDirs(t)
	defer cleanup()

	const id = "hosted-hold"
	if err := saveSaaSHive(&SaaSHive{ID: id, Owner: "alice"}); err != nil {
		t.Fatal(err)
	}
	grantUser(t, "bob", id, "read-write")
	grantUser(t, "carol", id, "read")
	makeRecordUnreadable(t, "carol")

	if got := authorizedUsersForHiveID(id); got != nil {
		t.Fatalf("first incomplete scan: list must be held (nil), got %v", got)
	}
	advance(defaultAccessHoldFor - time.Second)
	if got := authorizedUsersForHiveID(id); got != nil {
		t.Fatalf("just inside the bound: list must be held (nil), got %v", got)
	}
	if alert := hubAccessListHold.alertView(); alert != nil {
		t.Fatalf("no alert before the hold expires, got %q", alert.Reason)
	}

	advance(time.Second)
	if got := authorizedUsersForHiveID(id); !sameList(got, []string{"alice:owner", "bob:read-write"}) {
		t.Fatalf("at the bound: readable list = %v, want alice and bob", sortedList(got))
	}
	alert := hubAccessListHold.alertView()
	if alert == nil {
		t.Fatal("the expired hold must raise an admin alert")
	}
	if !strings.Contains(alert.Reason, "carol.json") || !strings.Contains(alert.Reason, "for 30m") {
		t.Errorf("alert must name the unreadable file and how long the hold lasted, got %q", alert.Reason)
	}
	if !alert.Delivering || alert.HeldSeconds != int64(defaultAccessHoldFor/time.Second) {
		t.Errorf("alert = delivering %v, held %ds; want delivering, %ds", alert.Delivering, alert.HeldSeconds, int64(defaultAccessHoldFor/time.Second))
	}
	if len(alert.Records) == 0 || alert.Records[0].File != "carol.json" {
		t.Errorf("alert records must name carol.json, got %+v", alert.Records)
	}

	// Repair carol's record: the next scan is complete, the alert clears, and
	// the whole list is delivered again.
	if err := os.RemoveAll(filepath.Join(saasUsersDir, "carol.json")); err != nil {
		t.Fatal(err)
	}
	grantUser(t, "carol", id, "read")
	if got := authorizedUsersForHiveID(id); !sameList(got, []string{"alice:owner", "bob:read-write", "carol:read"}) {
		t.Fatalf("after repair: list = %v, want the whole list", sortedList(got))
	}
	if alert := hubAccessListHold.alertView(); alert != nil {
		t.Fatalf("a complete scan must clear the alert, still live: %q", alert.Reason)
	}

	// A new incomplete run starts a new hold; it does not inherit the old one.
	makeRecordUnreadable(t, "carol")
	advance(time.Hour)
	if got := authorizedUsersForHiveID(id); got != nil {
		t.Fatalf("a new incomplete run must hold again from its own start, got %v", got)
	}
}

// TestAccessListHold_ManyHivesBeatingDoNotEndTheHold: every hive's heartbeat
// scans the user store, so a hold counted in scans ran out within one
// heartbeat round on a hub with several hives (and one fast spoke ended it for
// all). Measured in time, any number of beats inside the bound holds.
func TestAccessListHold_ManyHivesBeatingDoNotEndTheHold(t *testing.T) {
	resetAccessListHold(t)
	advance := holdClock(t)
	cleanup := helperSetupTempDirs(t)
	defer cleanup()

	var ids []string
	for i := 0; i < 12; i++ {
		id := "hosted-many-" + itoa(i)
		ids = append(ids, id)
		if err := saveSaaSHive(&SaaSHive{ID: id, Owner: "alice"}); err != nil {
			t.Fatal(err)
		}
		grantUser(t, "bob", id, "read-write")
	}
	grantUser(t, "carol", "hosted-many-0", "read")
	makeRecordUnreadable(t, "carol")

	// Five heartbeat rounds a minute apart, every hive beating three times a
	// round: 180 incomplete scans, all inside the bound.
	for round := 0; round < 5; round++ {
		for _, id := range ids {
			for b := 0; b < 3; b++ {
				if got := authorizedUsersForHiveID(id); got != nil {
					t.Fatalf("round %d, %s: the hold ended after a burst of beats, got %v", round, id, got)
				}
			}
		}
		advance(time.Minute)
	}
	if alert := hubAccessListHold.alertView(); alert != nil {
		t.Fatalf("no alert inside the bound, got %q", alert.Reason)
	}
}

// TestAccessListHold_RevocationReachesHiveAfterTheBound: the reason the hold
// is bounded — a revoked login must reach the hive once the bound passes even
// while an UNRELATED record stays unreadable. Before #25035 the unreadable
// record froze the revocation indefinitely.
func TestAccessListHold_RevocationReachesHiveAfterTheBound(t *testing.T) {
	resetAccessListHold(t)
	advance := holdClock(t)
	cleanup := helperSetupTempDirs(t)
	defer cleanup()

	const id = "hosted-revoke"
	if err := saveSaaSHive(&SaaSHive{ID: id, Owner: "alice"}); err != nil {
		t.Fatal(err)
	}
	grantUser(t, "bob", id, "read-write")
	grantUser(t, "carol", id, "read")
	// zed has no access to this hive at all; their unreadable record is what
	// arms the hold.
	grantUser(t, "zed", "some-other-hive", "read")
	makeRecordUnreadable(t, "zed")
	// Revoke bob: his record is removed entirely, so no scan can list him.
	if err := os.Remove(filepath.Join(saasUsersDir, "bob.json")); err != nil {
		t.Fatal(err)
	}

	if got := authorizedUsersForHiveID(id); got != nil {
		t.Fatalf("inside the bound: list must be held (nil), got %v", got)
	}
	advance(defaultAccessHoldFor)
	if got := authorizedUsersForHiveID(id); !sameList(got, []string{"alice:owner", "carol:read"}) {
		t.Fatalf("after the bound: revocation must reach the hive, list = %v, want alice and carol (no bob)", sortedList(got))
	}
	if alert := hubAccessListHold.alertView(); alert == nil || !strings.Contains(alert.Reason, "zed.json") {
		t.Fatalf("alert must name the unrelated unreadable file, got %+v", alert)
	}
}

// TestAccessListHold_UnreadableDirectoryNeverEndsTheHold: when the user-store
// directory itself cannot be read, no record was read, and the "readable"
// list would be the owner alone — every other member revoked on every spoke.
// The hold never ends for that; past the bound the admin alert goes up and
// says the lists are still held, and it clears once the directory reads.
func TestAccessListHold_UnreadableDirectoryNeverEndsTheHold(t *testing.T) {
	resetAccessListHold(t)
	t.Setenv(accessHoldForEnv, "0s") // even a zero bound must not end it
	advance := holdClock(t)
	cleanup := helperSetupTempDirs(t)
	defer cleanup()

	const id = "hosted-dir"
	if err := saveSaaSHive(&SaaSHive{ID: id, Owner: "alice"}); err != nil {
		t.Fatal(err)
	}
	grantUser(t, "bob", id, "read-write")

	// Point the store at a regular file: MkdirAll and ReadDir both fail, the
	// same failure for root as for anyone.
	realDir := saasUsersDir
	notADir := filepath.Join(t.TempDir(), "users-is-a-file")
	if err := os.WriteFile(notADir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	saasUsersDir = notADir
	defer func() { saasUsersDir = realDir }()

	for _, step := range []time.Duration{0, defaultAccessHoldFor, 3 * time.Hour} {
		advance(step)
		if got := authorizedUsersForHiveID(id); got != nil {
			t.Fatalf("an unreadable user-store directory must hold the list, got %v", got)
		}
	}
	alert := hubAccessListHold.alertView()
	if alert == nil {
		t.Fatal("past the bound the alert must be up while the directory is unreadable")
	}
	if alert.Delivering || !strings.Contains(alert.Reason, "directory") || !strings.Contains(alert.Reason, "held until it reads again") {
		t.Errorf("alert must say the lists are still held, got delivering=%v %q", alert.Delivering, alert.Reason)
	}

	saasUsersDir = realDir
	if got := authorizedUsersForHiveID(id); !sameList(got, []string{"alice:owner", "bob:read-write"}) {
		t.Fatalf("once the directory reads, the whole list goes out, got %v", sortedList(got))
	}
	if alert := hubAccessListHold.alertView(); alert != nil {
		t.Fatalf("a complete scan must clear the alert, still live: %q", alert.Reason)
	}
}

// TestHeartbeatDeliversReadableListAfterHoldExpires walks the same bounded
// hold through the heartbeat handler, the path that actually delivers
// authorized_users to spokes: beats inside the bound carry no list, a beat
// after it carries the readable list, and the first complete beat after a
// repair carries the whole list again.
func TestHeartbeatDeliversReadableListAfterHoldExpires(t *testing.T) {
	resetAccessListHold(t)
	advance := holdClock(t)
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	s := newHeartbeatHub()

	const id = "hosted-hold-beat"
	if err := saveSaaSHive(&SaaSHive{ID: id, Owner: "alice"}); err != nil {
		t.Fatal(err)
	}
	grantUser(t, "bob", id, "read-write")
	grantUser(t, "carol", id, "read")
	makeRecordUnreadable(t, "carol")

	beat := func() HeartbeatResponse {
		return decodeHeartbeatResponse(t, s, `{"hive_id":"`+id+`","org":"acme"}`)
	}

	for i := 0; i < 10; i++ {
		if resp := beat(); resp.AuthorizedUsers != nil {
			t.Fatalf("beat %d inside the bound: authorized_users must be withheld, got %v", i, resp.AuthorizedUsers)
		}
		advance(time.Minute)
	}
	advance(defaultAccessHoldFor)
	resp := beat()
	if resp.AuthorizedUsers == nil {
		t.Fatal("after the bound: the readable list must be delivered")
	}
	if !sameList(resp.AuthorizedUsers, []string{"alice:owner", "bob:read-write"}) {
		t.Fatalf("after the bound: authorized_users = %v, want alice and bob", sortedList(resp.AuthorizedUsers))
	}
	if alert := hubAccessListHold.alertView(); alert == nil || !strings.Contains(alert.Reason, "carol.json") {
		t.Fatalf("after the bound: alert must name carol.json, got %+v", alert)
	}

	// Repair: the next beat is whole again and the alert is gone.
	if err := os.RemoveAll(filepath.Join(saasUsersDir, "carol.json")); err != nil {
		t.Fatal(err)
	}
	grantUser(t, "carol", id, "read")
	resp = beat()
	if !sameList(resp.AuthorizedUsers, []string{"alice:owner", "bob:read-write", "carol:read"}) {
		t.Fatalf("after repair: authorized_users = %v, want the whole list", sortedList(resp.AuthorizedUsers))
	}
	if alert := hubAccessListHold.alertView(); alert != nil {
		t.Fatalf("after repair: alert must clear on a complete scan, still live: %q", alert.Reason)
	}
}

// TestAccessListHold_BoundConfigurable: HIVE_HUB_ACCESS_HOLD_FOR=0s makes a
// single incomplete scan deliver the readable list at once; an invalid value
// keeps the default.
func TestAccessListHold_BoundConfigurable(t *testing.T) {
	resetAccessListHold(t)
	t.Setenv(accessHoldForEnv, "0s")
	holdClock(t)
	cleanup := helperSetupTempDirs(t)
	defer cleanup()

	const id = "hosted-hold-zero"
	if err := saveSaaSHive(&SaaSHive{ID: id, Owner: "alice"}); err != nil {
		t.Fatal(err)
	}
	grantUser(t, "bob", id, "read-write")
	// makeRecordUnreadable replaces an EXISTING record file, so carol's record
	// must be written first.
	grantUser(t, "carol", id, "read")
	makeRecordUnreadable(t, "carol")

	if got := authorizedUsersForHiveID(id); !sameList(got, []string{"alice:owner", "bob:read-write"}) {
		t.Fatalf("bound 0: first incomplete scan must deliver the readable list, got %v", sortedList(got))
	}
	if alert := hubAccessListHold.alertView(); alert == nil {
		t.Fatal("bound 0: the alert must be live on the first incomplete scan")
	}

	for _, v := range []string{"soon", "-5m"} {
		t.Setenv(accessHoldForEnv, v)
		if got := accessHoldFor(); got != defaultAccessHoldFor {
			t.Errorf("%s=%q: bound = %v, want the default %v", accessHoldForEnv, v, got, defaultAccessHoldFor)
		}
	}
	t.Setenv(accessHoldForEnv, "72h")
	if got := accessHoldFor(); got != maxAccessHoldFor {
		t.Errorf("%s=72h: bound = %v, want the cap %v", accessHoldForEnv, got, maxAccessHoldFor)
	}
}

func TestAccessHoldDurationText(t *testing.T) {
	for d, want := range map[time.Duration]string{
		45 * time.Second:              "45s",
		30 * time.Minute:              "30m",
		3*time.Hour + 5*time.Minute:   "3h05m",
		26*time.Hour + 40*time.Minute: "26h40m",
	} {
		if got := accessHoldDurationText(d); got != want {
			t.Errorf("accessHoldDurationText(%v) = %q, want %q", d, got, want)
		}
	}
}
