package hub

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// resetAccessListHold clears the package-shared hold state around a test, so
// one test's scans cannot trip (or arm) the hold for the next. The hold is
// hub-process-wide by design (one user-store scan serves every hive), which
// is exactly why the tests must not share its counter.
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

// TestAccessListHold_BoundedScansThenReadableListAndAlert pins the core
// scenario of hivecommons/hive#25035: one unreadable record holds the list
// for scans 1..N-1, scan N delivers the list built from the readable records
// and raises an alert naming the unreadable file, and the first complete
// scan after a repair clears the alert and restores the whole list.
func TestAccessListHold_BoundedScansThenReadableListAndAlert(t *testing.T) {
	resetAccessListHold(t)
	cleanup := helperSetupTempDirs(t)
	defer cleanup()

	const id = "hosted-hold"
	if err := saveSaaSHive(&SaaSHive{ID: id, Owner: "alice"}); err != nil {
		t.Fatal(err)
	}
	grantUser(t, "bob", id, "read-write")
	grantUser(t, "carol", id, "read")
	makeRecordUnreadable(t, "carol")

	// Scans 1..N-1 (default N=3): no list is sent.
	for scan := 1; scan < defaultAccessHoldMaxScans; scan++ {
		if got := authorizedUsersForHiveID(id); got != nil {
			t.Fatalf("scan %d: list must be held (nil), got %v", scan, got)
		}
		if alert := hubAccessListHold.alertView(); alert != nil {
			t.Fatalf("scan %d: no alert before the hold expires, got %q", scan, alert.Reason)
		}
	}

	// Scan N: the readable list is sent, and an alert names the file.
	got := sortedList(authorizedUsersForHiveID(id))
	want := []string{"alice:owner", "bob:read-write"}
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("scan %d: readable list = %v, want %v", defaultAccessHoldMaxScans, got, want)
	}
	alert := hubAccessListHold.alertView()
	if alert == nil {
		t.Fatal("scan N: the expired hold must raise an admin alert")
	}
	if !strings.Contains(alert.Reason, "carol.json") {
		t.Errorf("alert must name the unreadable file, got %q", alert.Reason)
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
	got = sortedList(authorizedUsersForHiveID(id))
	want = []string{"alice:owner", "bob:read-write", "carol:read"}
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("after repair: list = %v, want %v", got, want)
	}
	if alert := hubAccessListHold.alertView(); alert != nil {
		t.Fatalf("a complete scan must clear the alert, still live: %q", alert.Reason)
	}
}

// TestAccessListHold_RevocationReachesHiveByScanN: the reason the hold is
// bounded — a revoked login must reach the hive by scan N even while an
// UNRELATED record stays unreadable. Before #25035 the unreadable record
// froze the revocation indefinitely.
func TestAccessListHold_RevocationReachesHiveByScanN(t *testing.T) {
	resetAccessListHold(t)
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

	for scan := 1; scan < defaultAccessHoldMaxScans; scan++ {
		if got := authorizedUsersForHiveID(id); got != nil {
			t.Fatalf("scan %d: list must be held (nil), got %v", scan, got)
		}
	}
	got := sortedList(authorizedUsersForHiveID(id))
	want := []string{"alice:owner", "carol:read"}
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("scan N: revocation must reach the hive, list = %v, want %v (no bob)", got, want)
	}
	if alert := hubAccessListHold.alertView(); alert == nil || !strings.Contains(alert.Reason, "zed.json") {
		t.Fatalf("scan N: alert must name the unrelated unreadable file, got %+v", alert)
	}
}

// TestHeartbeatDeliversReadableListAfterHoldExpires walks the same bounded
// hold through the heartbeat handler, the path that actually delivers
// authorized_users to spokes: N-1 beats carry no list, beat N carries the
// readable list, and the first complete beat after a repair carries the whole
// list again.
func TestHeartbeatDeliversReadableListAfterHoldExpires(t *testing.T) {
	resetAccessListHold(t)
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

	for scan := 1; scan < defaultAccessHoldMaxScans; scan++ {
		if resp := beat(); resp.AuthorizedUsers != nil {
			t.Fatalf("beat %d: authorized_users must be withheld, got %v", scan, resp.AuthorizedUsers)
		}
	}
	resp := beat()
	if resp.AuthorizedUsers == nil {
		t.Fatal("beat N: the readable list must be delivered")
	}
	got := sortedList(resp.AuthorizedUsers)
	want := []string{"alice:owner", "bob:read-write"}
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("beat N: authorized_users = %v, want %v", got, want)
	}
	if alert := hubAccessListHold.alertView(); alert == nil || !strings.Contains(alert.Reason, "carol.json") {
		t.Fatalf("beat N: alert must name carol.json, got %+v", alert)
	}

	// Repair: the next beat is whole again and the alert is gone.
	if err := os.RemoveAll(filepath.Join(saasUsersDir, "carol.json")); err != nil {
		t.Fatal(err)
	}
	grantUser(t, "carol", id, "read")
	resp = beat()
	got = sortedList(resp.AuthorizedUsers)
	want = []string{"alice:owner", "bob:read-write", "carol:read"}
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("after repair: authorized_users = %v, want %v", got, want)
	}
	if alert := hubAccessListHold.alertView(); alert != nil {
		t.Fatalf("after repair: alert must clear on a complete scan, still live: %q", alert.Reason)
	}
}

// TestAccessListHold_LimitConfigurable: HIVE_HUB_ACCESS_HOLD_SCANS=1 makes a
// single incomplete scan deliver the readable list at once.
func TestAccessListHold_LimitConfigurable(t *testing.T) {
	resetAccessListHold(t)
	t.Setenv(accessHoldMaxScansEnv, "1")
	cleanup := helperSetupTempDirs(t)
	defer cleanup()

	const id = "hosted-hold-one"
	if err := saveSaaSHive(&SaaSHive{ID: id, Owner: "alice"}); err != nil {
		t.Fatal(err)
	}
	grantUser(t, "bob", id, "read-write")
	// makeRecordUnreadable replaces an EXISTING record file, so carol's record
	// must be written first.
	grantUser(t, "carol", id, "read")
	makeRecordUnreadable(t, "carol")

	got := sortedList(authorizedUsersForHiveID(id))
	want := []string{"alice:owner", "bob:read-write"}
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("limit 1: first incomplete scan must deliver the readable list, got %v want %v", got, want)
	}
	if alert := hubAccessListHold.alertView(); alert == nil {
		t.Fatal("limit 1: the alert must be live on the first incomplete scan")
	}
}
