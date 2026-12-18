package hub

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestAuthorizedUsersForHiveID verifies the hub builds the per-hive access list
// delivered to spokes via heartbeat: the owner is always included as owner,
// granted users appear with their role, and a hive with no SaaS record yields
// nil (so a non-hosted spoke's own allowlist is left untouched).
func TestAuthorizedUsersForHiveID(t *testing.T) {
	dir := t.TempDir()
	origHives, origUsers := saasHivesDir, saasUsersDir
	saasHivesDir = filepath.Join(dir, "hives")
	saasUsersDir = filepath.Join(dir, "users")
	os.MkdirAll(saasHivesDir, 0o755)
	os.MkdirAll(saasUsersDir, 0o755)
	t.Cleanup(func() { saasHivesDir, saasUsersDir = origHives, origUsers })

	// No SaaS record -> nil.
	if got := authorizedUsersForHiveID("hosted-nope"); got != nil {
		t.Errorf("unknown hive should return nil, got %v", got)
	}

	// Create a hive owned by "alice".
	h := &SaaSHive{ID: "hosted-x", Owner: "alice"}
	if err := saveSaaSHive(h); err != nil {
		t.Fatal(err)
	}
	// Grant "bob" read-write and "carol" read on that hive.
	for name, role := range map[string]string{"bob": "read-write", "carol": "read"} {
		u := ensureSaaSUser(name)
		u.GitHubUsername = name
		if u.Hives == nil {
			u.Hives = map[string]string{}
		}
		u.Hives["hosted-x"] = role
		saveSaaSUser(u)
	}

	got := authorizedUsersForHiveID("hosted-x")
	sort.Strings(got)
	want := []string{"alice:owner", "bob:read-write", "carol:read"}
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("entry %d: got %q want %q (full: %v)", i, got[i], want[i], got)
		}
	}
}

// TestAuthorizedUsersForHiveID_OwnerNotDuplicated ensures an owner who ALSO has
// an explicit access record is listed once, as owner.
func TestAuthorizedUsersForHiveID_OwnerNotDuplicated(t *testing.T) {
	dir := t.TempDir()
	origHives, origUsers := saasHivesDir, saasUsersDir
	saasHivesDir = filepath.Join(dir, "hives")
	saasUsersDir = filepath.Join(dir, "users")
	os.MkdirAll(saasHivesDir, 0o755)
	os.MkdirAll(saasUsersDir, 0o755)
	t.Cleanup(func() { saasHivesDir, saasUsersDir = origHives, origUsers })

	saveSaaSHive(&SaaSHive{ID: "hosted-y", Owner: "dave"})
	u := ensureSaaSUser("dave")
	u.GitHubUsername = "dave"
	u.Hives = map[string]string{"hosted-y": "owner"}
	saveSaaSUser(u)

	got := authorizedUsersForHiveID("hosted-y")
	if len(got) != 1 || got[0] != "dave:owner" {
		t.Errorf("owner should appear once as owner, got %v", got)
	}
}

// captureDefaultLog swaps the package's default slog logger for one writing to
// a buffer, so a test can assert on WARN lines from free functions.
func captureDefaultLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

// TestAuthorizedUsersForHiveID_UnreadableRecordHoldsList pins the fix for
// hivecommons/hive#25018: a user record the hub cannot read must never look
// like a removed grant. Before the fix the unreadable record silently
// shortened the hive's access list, and one short list let a hive adopt an
// owner's PR. Now the list is held (nil, so no authorized_users is delivered
// and the spoke keeps what it has) and the hub log names the record.
func TestAuthorizedUsersForHiveID_UnreadableRecordHoldsList(t *testing.T) {
	dir := t.TempDir()
	origHives, origUsers := saasHivesDir, saasUsersDir
	saasHivesDir = filepath.Join(dir, "hives")
	saasUsersDir = filepath.Join(dir, "users")
	os.MkdirAll(saasHivesDir, 0o755)
	os.MkdirAll(saasUsersDir, 0o755)
	t.Cleanup(func() { saasHivesDir, saasUsersDir = origHives, origUsers })

	saveSaaSHive(&SaaSHive{ID: "hosted-short", Owner: "alice"})
	u := ensureSaaSUser("bob")
	u.GitHubUsername = "bob"
	u.Hives = map[string]string{"hosted-short": "read-write"}
	saveSaaSUser(u)
	// carol's record is unreadable: a present file holding invalid JSON.
	if err := os.WriteFile(filepath.Join(saasUsersDir, "carol.json"), []byte(`{"github_username": "carol", `), 0o644); err != nil {
		t.Fatal(err)
	}

	log := captureDefaultLog(t)

	if got := authorizedUsersForHiveID("hosted-short"); got != nil {
		t.Errorf("an unreadable record must hold the list (nil), got %v", got)
	}
	if out := log.String(); !strings.Contains(out, "carol") {
		t.Errorf("no WARN naming the unreadable record:\n%s", out)
	}
}

// TestListAllSaaSUsersComplete_DeletedRecordStaysComplete: a record that is
// gone between the directory read and the file read (fs.ErrNotExist) is a
// removal, not an unreadable record — the scan stays complete. A dangling
// symlink stands in for the deleted file: ReadDir lists it, ReadFile on it
// returns ErrNotExist.
func TestListAllSaaSUsersComplete_DeletedRecordStaysComplete(t *testing.T) {
	dir := t.TempDir()
	origUsers := saasUsersDir
	saasUsersDir = filepath.Join(dir, "users")
	os.MkdirAll(saasUsersDir, 0o755)
	t.Cleanup(func() { saasUsersDir = origUsers })

	u := ensureSaaSUser("bob")
	u.GitHubUsername = "bob"
	if err := saveSaaSUser(u); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "gone.json"), filepath.Join(saasUsersDir, "ghost.json")); err != nil {
		t.Fatal(err)
	}

	users, complete := listAllSaaSUsersComplete()
	if !complete {
		t.Error("a record gone at read time must not make the scan incomplete")
	}
	found := false
	for _, u := range users {
		if u.GitHubUsername == "ghost" {
			found = true
		}
	}
	if found {
		t.Error("the deleted user must not be in the list")
	}
	if len(users) != 1 || users[0].GitHubUsername != "bob" {
		t.Errorf("users = %v, want only bob", users)
	}
}

// TestHeartbeatOmitsAuthorizedUsersWhenRecordUnreadable: with an unreadable
// user record the heartbeat reply carries no authorized_users at all, so the
// spoke keeps the list it already has (hivecommons/hive#25018). With the store
// whole, the list is delivered as before.
func TestHeartbeatOmitsAuthorizedUsersWhenRecordUnreadable(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	s := newHeartbeatHub()

	const id = "hosted-short-beat"
	if err := saveSaaSHive(&SaaSHive{ID: id, Owner: "alice"}); err != nil {
		t.Fatal(err)
	}
	u := ensureSaaSUser("bob")
	u.GitHubUsername = "bob"
	u.Hives = map[string]string{id: "read-write"}
	if err := saveSaaSUser(u); err != nil {
		t.Fatal(err)
	}

	resp := decodeHeartbeatResponse(t, s, `{"hive_id":"`+id+`","org":"acme"}`)
	if resp.AuthorizedUsers == nil {
		t.Fatal("whole store: authorized_users must be delivered")
	}

	if err := os.WriteFile(filepath.Join(saasUsersDir, "carol.json"), []byte("{invalid"), 0o644); err != nil {
		t.Fatal(err)
	}
	resp = decodeHeartbeatResponse(t, s, `{"hive_id":"`+id+`","org":"acme"}`)
	if resp.AuthorizedUsers != nil {
		t.Fatalf("unreadable record: authorized_users = %v, want none delivered", resp.AuthorizedUsers)
	}
}
