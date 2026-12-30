package hub

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// resetSaaSUserRosterCache starts a test with no snapshot held and restores
// the production TTL when it ends, so a test that shortens the TTL cannot leak
// that into the next one.
func resetSaaSUserRosterCache(t *testing.T) {
	t.Helper()
	origTTL := saasRosterCacheTTL
	saasRosterCacheTTL = 30 * time.Second
	invalidateSaaSUserRoster()
	t.Cleanup(func() {
		invalidateSaaSUserRoster()
		saasRosterCacheTTL = origTTL
	})
}

// rosterNames collects the usernames a roster read returned, for assertions.
func rosterNames(users []SaaSUser) []string {
	var names []string
	for _, u := range users {
		names = append(names, u.GitHubUsername)
	}
	return names
}

// TestListAllSaaSUsersCached_ServesSnapshotWithinTTL pins the caching itself:
// within the TTL window a second read serves the snapshot, not the directory —
// a file written straight to disk (bypassing the store's write path, so no
// invalidation fires) stays invisible until the snapshot is dropped. This is
// the same freshness contract every request-path caller now rides on
// (hivecommons/hive#28396).
func TestListAllSaaSUsersCached_ServesSnapshotWithinTTL(t *testing.T) {
	setupSaaSUsersDirOnly(t)
	resetSaaSUserRosterCache(t)

	if err := saveSaaSUser(&SaaSUser{GitHubUsername: "alice", Hives: map[string]string{}}); err != nil {
		t.Fatalf("saveSaaSUser(alice): %v", err)
	}
	first := listAllSaaSUsersCached()
	if len(first) != 1 || first[0].GitHubUsername != "alice" {
		t.Fatalf("first read = %v, want alice", rosterNames(first))
	}

	// A direct disk write the store cannot observe.
	if err := os.WriteFile(filepath.Join(saasUsersDir, "bob.json"),
		[]byte(`{"github_username":"bob","hives":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	second := listAllSaaSUsersCached()
	if len(second) != 1 || second[0].GitHubUsername != "alice" {
		t.Fatalf("second read = %v, want the snapshot (alice only)", rosterNames(second))
	}

	invalidateSaaSUserRoster()
	third := listAllSaaSUsersCached()
	if len(third) != 2 {
		t.Fatalf("read after invalidation = %v, want alice and bob", rosterNames(third))
	}
}

// TestListAllSaaSUsersCached_TTLExpiryRescans: once loadedAt is older than the
// TTL, the next read rescans. A negative TTL makes every snapshot instantly
// stale, so the rescan is observable without sleeping.
func TestListAllSaaSUsersCached_TTLExpiryRescans(t *testing.T) {
	setupSaaSUsersDirOnly(t)
	resetSaaSUserRosterCache(t)
	saasRosterCacheTTL = -1

	if err := saveSaaSUser(&SaaSUser{GitHubUsername: "alice", Hives: map[string]string{}}); err != nil {
		t.Fatalf("saveSaaSUser(alice): %v", err)
	}
	if got := listAllSaaSUsersCached(); len(got) != 1 {
		t.Fatalf("first read = %v, want alice", rosterNames(got))
	}
	if err := os.WriteFile(filepath.Join(saasUsersDir, "bob.json"),
		[]byte(`{"github_username":"bob","hives":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// The snapshot has aged out, so this read must see the directory again.
	got := listAllSaaSUsersCached()
	if len(got) != 2 {
		t.Fatalf("read after TTL expiry = %v, want alice and bob", rosterNames(got))
	}
}

// TestListAllSaaSUsersCached_SaveInvalidates: a save through the store
// (writeSaaSUserFile) drops the snapshot, so request paths never serve a
// record the hub itself just changed.
func TestListAllSaaSUsersCached_SaveInvalidates(t *testing.T) {
	setupSaaSUsersDirOnly(t)
	resetSaaSUserRosterCache(t)

	if err := saveSaaSUser(&SaaSUser{GitHubUsername: "alice", Hives: map[string]string{}}); err != nil {
		t.Fatalf("saveSaaSUser(alice): %v", err)
	}
	if got := listAllSaaSUsersCached(); len(got) != 1 {
		t.Fatalf("first read = %v, want alice", rosterNames(got))
	}
	if err := saveSaaSUser(&SaaSUser{GitHubUsername: "bob", Hives: map[string]string{}}); err != nil {
		t.Fatalf("saveSaaSUser(bob): %v", err)
	}
	got := listAllSaaSUsersCached()
	if len(got) != 2 {
		t.Fatalf("read after save = %v, want alice and bob", rosterNames(got))
	}
}

// TestListAllSaaSUsersCached_DeleteInvalidates: the admin delete removes the
// files directly (outside writeSaaSUserFile), so it invalidates on its own —
// a deleted user must not be served out of the snapshot.
func TestListAllSaaSUsersCached_DeleteInvalidates(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	resetSaaSUserRosterCache(t)
	s := newHandlerHub()
	mkUser(t, hubAdminUsername)
	if err := saveSaaSUser(&SaaSUser{GitHubUsername: "plain", Hives: map[string]string{}}); err != nil {
		t.Fatalf("saveSaaSUser(plain): %v", err)
	}
	if got := listAllSaaSUsersCached(); len(got) != 2 {
		t.Fatalf("first read = %v, want admin and plain", rosterNames(got))
	}

	rec := httptest.NewRecorder()
	req := setPathValue(reqWithUser(http.MethodDelete, "/x", "", hubAdminUsername), "username", "plain")
	s.handleAdminDeleteUser(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("clean delete status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}

	got := listAllSaaSUsersCached()
	for _, u := range got {
		if u.GitHubUsername == "plain" {
			t.Fatalf("read after delete still serves plain: %v", rosterNames(got))
		}
	}
}

// TestListAllSaaSUsersCached_CloneIsolation: callers mutate what they get (the
// admin table blanks EncryptedToken in place; the deprovision sweep deletes
// Hives entries before saving), so every read must return its own copy — a
// mutation of one result may not reach the snapshot or the next reader.
func TestListAllSaaSUsersCached_CloneIsolation(t *testing.T) {
	setupSaaSUsersDirOnly(t)
	resetSaaSUserRosterCache(t)

	if err := saveSaaSUser(&SaaSUser{
		GitHubUsername: "alice",
		Hives:          map[string]string{"h1": "owner"},
		HiveExpiry:     map[string]string{"h1": "2030-01-01T00:00:00Z"},
		EncryptedToken: "secret",
	}); err != nil {
		t.Fatalf("saveSaaSUser(alice): %v", err)
	}
	first := listAllSaaSUsersCached()
	first[0].EncryptedToken = ""
	first[0].GitHubUsername = "mallory"
	delete(first[0].Hives, "h1")
	delete(first[0].HiveExpiry, "h1")

	second := listAllSaaSUsersCached()
	if len(second) != 1 {
		t.Fatalf("second read = %v, want one user", rosterNames(second))
	}
	if second[0].GitHubUsername != "alice" {
		t.Errorf("username = %q, want alice (snapshot mutated through a returned copy)", second[0].GitHubUsername)
	}
	if second[0].EncryptedToken != "secret" {
		t.Errorf("encrypted token = %q, want the unmutated value", second[0].EncryptedToken)
	}
	if second[0].Hives["h1"] != "owner" {
		t.Errorf("hives = %v, want the unmutated h1 grant", second[0].Hives)
	}
	if second[0].HiveExpiry["h1"] == "" {
		t.Errorf("hive expiry = %v, want the unmutated h1 entry", second[0].HiveExpiry)
	}
}

// TestListAllSaaSUsersCached_DirSwapMisses: a snapshot is never served across
// a saasUsersDir change. Tests (and the colony-only boot migration) repoint
// the directory; keying the cache by directory keeps one directory's roster
// out of another's reads.
func TestListAllSaaSUsersCached_DirSwapMisses(t *testing.T) {
	setupSaaSUsersDirOnly(t)
	resetSaaSUserRosterCache(t)

	if err := saveSaaSUser(&SaaSUser{GitHubUsername: "alice", Hives: map[string]string{}}); err != nil {
		t.Fatalf("saveSaaSUser(alice): %v", err)
	}
	if got := listAllSaaSUsersCached(); len(got) != 1 || got[0].GitHubUsername != "alice" {
		t.Fatalf("first read = %v, want alice", rosterNames(got))
	}

	// Swap to a different directory holding a different user.
	oldDir := saasUsersDir
	saasUsersDir = filepath.Join(t.TempDir(), "users")
	if err := os.MkdirAll(saasUsersDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { saasUsersDir = oldDir })
	if err := saveSaaSUser(&SaaSUser{GitHubUsername: "zoe", Hives: map[string]string{}}); err != nil {
		t.Fatalf("saveSaaSUser(zoe): %v", err)
	}
	got := listAllSaaSUsersCached()
	if len(got) != 1 || got[0].GitHubUsername != "zoe" {
		t.Fatalf("read after dir swap = %v, want zoe only (the alice snapshot must not cross the swap)", rosterNames(got))
	}
}

// TestListAllSaaSUsersCached_EmptyStoreNotCached: an empty or unreadable store
// returns nil and is not cached, so the next read retries the directory —
// matching listAllSaaSUsers' behaviour instead of pinning "no users" for a
// TTL.
func TestListAllSaaSUsersCached_EmptyStoreNotCached(t *testing.T) {
	setupSaaSUsersDirOnly(t)
	resetSaaSUserRosterCache(t)

	if got := listAllSaaSUsersCached(); got != nil {
		t.Fatalf("empty store = %v, want nil", rosterNames(got))
	}
	if err := os.WriteFile(filepath.Join(saasUsersDir, "bob.json"),
		[]byte(`{"github_username":"bob","hives":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	got := listAllSaaSUsersCached()
	if len(got) != 1 || got[0].GitHubUsername != "bob" {
		t.Fatalf("read after direct write = %v, want bob (empty result must not be cached)", rosterNames(got))
	}
}

// TestListAllSaaSUsersCached_InvalidationDuringFillNotOverwritten pins the
// generation guard: a write that lands while a fill's directory walk is in
// flight invalidates the snapshot, and the fill must not commit its pre-write
// walk over that invalidation — otherwise the stale roster would serve for a
// full TTL (hivecommons/hive#28396).
func TestListAllSaaSUsersCached_InvalidationDuringFillNotOverwritten(t *testing.T) {
	setupSaaSUsersDirOnly(t)
	resetSaaSUserRosterCache(t)

	if err := saveSaaSUser(&SaaSUser{GitHubUsername: "alice", Hives: map[string]string{}}); err != nil {
		t.Fatalf("saveSaaSUser(alice): %v", err)
	}
	origScan := saasRosterScan
	t.Cleanup(func() { saasRosterScan = origScan })
	// One-shot walk that simulates the race: bob is saved (invalidating the
	// roster) while the walk is "in flight", and the walk — already running —
	// still returns the pre-write roster it started with.
	saasRosterScan = func() []SaaSUser {
		saasRosterScan = origScan
		if err := saveSaaSUser(&SaaSUser{GitHubUsername: "bob", Hives: map[string]string{}}); err != nil {
			t.Errorf("saveSaaSUser(bob) during walk: %v", err)
		}
		return []SaaSUser{{GitHubUsername: "alice", Hives: map[string]string{}}}
	}
	racing := listAllSaaSUsersCached()
	if len(racing) != 1 || racing[0].GitHubUsername != "alice" {
		t.Fatalf("racing read = %v, want the pre-write walk result (alice)", rosterNames(racing))
	}

	// The pre-write walk must not have been committed: the next read re-walks
	// and serves bob, not the stale snapshot, within the TTL window.
	got := listAllSaaSUsersCached()
	if len(got) != 2 {
		t.Fatalf("read after racing fill = %v, want alice and bob (pre-write snapshot was committed over the invalidation)", rosterNames(got))
	}
	saasRosterCache.mu.Lock()
	committed := saasRosterCache.users != nil
	saasRosterCache.mu.Unlock()
	if !committed {
		t.Fatal("post-race read did not commit a fresh snapshot")
	}
}
