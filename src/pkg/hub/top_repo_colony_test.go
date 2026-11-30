package hub

// Tests for the top-repo cache in colony (#20118). Every person here is
// synthetic.

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/colony/store"
)

const (
	topRepoTestRepo  = "example-org/widget"
	topRepoTestURL   = "https://github.com/example-org/widget"
	topRepoTestStamp = "2026-01-02T03:04:05Z"
)

// writeLegacyUserJSON writes a user record exactly as a hub before #20118
// wrote it: the top-repo cache as SaaSUser fields.
func writeLegacyUserJSON(t *testing.T, login string) {
	t.Helper()
	raw := `{
  "github_username": "` + login + `",
  "hives": {"own": "viewer"},
  "affiliation": "example-org",
  "affiliation_source": "contributions",
  "top_repo": "` + topRepoTestRepo + `",
  "top_repo_url": "` + topRepoTestURL + `",
  "top_repo_updated_at": "` + topRepoTestStamp + `"
}`
	if err := os.WriteFile(filepath.Join(saasUsersDir, login+".json"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
}

func rawUserFile(t *testing.T, login string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(saasUsersDir, login+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func wantTopRepo(t *testing.T, what string, got topRepoCache, repo, url, stamp string) {
	t.Helper()
	if got.TopRepo != repo || got.TopRepoURL != url || got.UpdatedAt != stamp {
		t.Fatalf("%s: top-repo cache = %+v, want %s %s %s", what, got, repo, url, stamp)
	}
}

// colonyTopRepoAnswer reads the answer and both facts colony holds.
func colonyTopRepoAnswer(t *testing.T, st *store.Store, u *SaaSUser) (topRepoCache, bool) {
	t.Helper()
	p := colonyPerson(t, st, u)
	c, ok := topRepoCacheOfPerson(p)
	if !ok {
		return c, false
	}
	for _, f := range []struct{ field, value string }{{crmFieldTopRepo, c.TopRepo}, {crmFieldTopRepoURL, c.TopRepoURL}} {
		have, held := p.FactAt(f.field, store.RankEnrichment)
		if f.value == "" {
			if held {
				t.Fatalf("%s fact %+v kept for an answer without it", f.field, have)
			}
			continue
		}
		if !held || have.Value != f.value || have.Locality != store.LocalityLocalOnly || have.Source != crmSourceTopRepo {
			t.Fatalf("%s fact = %+v (held %v), want local_only %q", f.field, have, held, f.value)
		}
	}
	return c, true
}

// A record written before #20118 still reads, keeps its cache through a
// save in json mode, and the cache is never part of a plain marshal.
func TestTopRepoLegacyRecordReadsAndKeepsOldKeys(t *testing.T) {
	defer helperSetupTempDirs(t)()
	writeLegacyUserJSON(t, "legacy-dev")

	u := loadSaaSUser("legacy-dev")
	if u == nil {
		t.Fatal("legacy record did not load")
	}
	wantTopRepo(t, "json mode read", userTopRepoCache(u), topRepoTestRepo, topRepoTestURL, topRepoTestStamp)
	if data, _ := json.Marshal(u); strings.Contains(string(data), "top_repo") {
		t.Fatalf("a plain marshal of SaaSUser carries the cache: %s", data)
	}

	// An unrelated save in json mode writes the cache back unchanged.
	u.LoginCount = 3
	if err := saveSaaSUser(u); err != nil {
		t.Fatal(err)
	}
	var onDisk map[string]any
	if err := json.Unmarshal([]byte(rawUserFile(t, "legacy-dev")), &onDisk); err != nil {
		t.Fatal(err)
	}
	if onDisk["top_repo"] != topRepoTestRepo || onDisk["top_repo_url"] != topRepoTestURL || onDisk["top_repo_updated_at"] != topRepoTestStamp {
		t.Fatalf("json-mode save dropped the cache: %v", onDisk)
	}
}

// The boot moves a legacy record's cache into colony, every read path then
// reads colony, and a save leaves the old keys out of the JSON only once
// colony holds them. A second boot changes nothing.
func TestTopRepoMigratesLegacyJSONIntoColony(t *testing.T) {
	defer helperSetupTempDirs(t)()
	writeLegacyUserJSON(t, "legacy-dev")
	st := useHubCustomerStore(t, hubCustomerStoreColonyOnly)

	u := loadSaaSUser("legacy-dev")
	got, ok := colonyTopRepoAnswer(t, st, u)
	if !ok {
		t.Fatal("boot did not move the cache into colony")
	}
	wantTopRepo(t, "colony answer", got, topRepoTestRepo, topRepoTestURL, topRepoTestStamp)

	// A save strips the JSON; the cache still reads, from colony.
	u.Notes = "synthetic note"
	if err := saveSaaSUser(u); err != nil {
		t.Fatal(err)
	}
	if raw := rawUserFile(t, "legacy-dev"); strings.Contains(raw, "top_repo") {
		t.Fatalf("stripped record kept the cache: %s", raw)
	}
	if raw := string(colonyPerson(t, st, u).Attachments[crmAttachRecord]); strings.Contains(raw, "top_repo") {
		t.Fatalf("colony-only record kept a cache colony holds: %s", raw)
	}
	wantTopRepo(t, "colony read", userTopRepoCache(loadSaaSUser("legacy-dev")), topRepoTestRepo, topRepoTestURL, topRepoTestStamp)

	// The admin users API keeps its keys, filled from colony.
	rec := httptest.NewRecorder()
	sessionTestHub().handleAdminUsers(rec, httptest.NewRequest("GET", "/api/saas/admin/users", nil))
	var resp struct {
		Users []struct {
			GitHubUsername   string `json:"github_username"`
			TopRepo          string `json:"top_repo"`
			TopRepoURL       string `json:"top_repo_url"`
			TopRepoUpdatedAt string `json:"top_repo_updated_at"`
		} `json:"users"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.Users) != 1 {
		t.Fatalf("admin users = %s, %v", rec.Body.String(), err)
	}
	if a := resp.Users[0]; a.TopRepo != topRepoTestRepo || a.TopRepoURL != topRepoTestURL || a.TopRepoUpdatedAt != topRepoTestStamp {
		t.Fatalf("admin users row = %+v", a)
	}

	// Again: nothing moves, nothing changes.
	before, err := st.Export()
	if err != nil {
		t.Fatal(err)
	}
	if moved, failed := migrateHubTopRepoAnswers(st); moved != 0 || failed != 0 {
		// legacy-dev holds no copy outside colony any more.
		t.Fatalf("second pass moved %d, failed %d", moved, failed)
	}
	after, err := st.Export()
	if err != nil {
		t.Fatal(err)
	}
	if !crmSameJSON(before.People, after.People) {
		t.Fatal("a second migration pass changed colony")
	}
}

// A colony-only record written before #20118 holds the cache in its hub.crm
// attachment: it reads from there, moves on the boot pass, and leaves the
// attachment only with the next write of the record.
func TestTopRepoMigratesLegacyColonyOnlyRecord(t *testing.T) {
	defer helperSetupTempDirs(t)()
	users := fixtureUsers(t)
	st := useHubCustomerStore(t, hubCustomerStoreColonyOnly)
	ada := loadSaaSUser("ada-example")
	if err := saveSaaSUser(ada); err != nil {
		t.Fatal(err)
	}
	id := crmPersonID(users[0])

	// What an older release left: no answer, the cache in the attachment.
	if err := st.DeleteAnswer(id, crmSourceTopRepo); err != nil {
		t.Fatal(err)
	}
	p := colonyPerson(t, st, users[0])
	var doc map[string]any
	if err := json.Unmarshal(p.Attachments[crmAttachRecord], &doc); err != nil {
		t.Fatal(err)
	}
	fields, _ := doc["fields"].(map[string]any)
	if fields == nil {
		fields = map[string]any{}
	}
	const legacyRepo, legacyStamp = "example-org/legacy-widget", "2026-02-01T00:00:00Z"
	fields["top_repo"], fields["top_repo_updated_at"] = legacyRepo, legacyStamp
	doc["fields"] = fields
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetAttachment(id, crmAttachRecord, raw); err != nil {
		t.Fatal(err)
	}

	wantTopRepo(t, "attachment read", userTopRepoCache(loadSaaSUser("ada-example")), legacyRepo, "", legacyStamp)
	if moved, failed := migrateHubTopRepoAnswers(st); moved != 1 || failed != 0 {
		t.Fatalf("boot pass moved %d, failed %d; want 1, 0", moved, failed)
	}
	got, ok := colonyTopRepoAnswer(t, st, users[0])
	if !ok {
		t.Fatal("no answer after the boot pass")
	}
	wantTopRepo(t, "moved answer", got, legacyRepo, "", legacyStamp)
	if !strings.Contains(string(colonyPerson(t, st, users[0]).Attachments[crmAttachRecord]), legacyRepo) {
		t.Fatal("the boot pass rewrote the attachment")
	}

	ada = loadSaaSUser("ada-example")
	ada.Notes = "synthetic note after the move"
	if err := saveSaaSUser(ada); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(colonyPerson(t, st, users[0]).Attachments[crmAttachRecord]), "top_repo") {
		t.Fatal("a write of the record kept a cache colony holds")
	}
	wantTopRepo(t, "after the write", userTopRepoCache(loadSaaSUser("ada-example")), legacyRepo, "", legacyStamp)
}

// A value colony refuses is never dropped: it stays in the colony-only
// record and still reads.
func TestTopRepoUnstorableValueKept(t *testing.T) {
	defer helperSetupTempDirs(t)()
	users := fixtureUsers(t)
	st := useHubCustomerStore(t, hubCustomerStoreColonyOnly)
	const badRepo, laterStamp = "example-org/bad\x01repo", "2026-03-01T00:00:00Z"

	ada := loadSaaSUser("ada-example")
	ada.topRepo = topRepoCache{TopRepo: badRepo, UpdatedAt: laterStamp}
	if err := saveSaaSUser(ada); err != nil {
		t.Fatal(err)
	}
	rec, ok, err := crmGetRecord(st, crmPersonID(users[0]))
	if err != nil || !ok || rec.legacyTopRepo.TopRepo != badRepo {
		t.Fatalf("colony-only record = %+v, %v, %v; want the refused value kept", rec.legacyTopRepo, ok, err)
	}
	wantTopRepo(t, "kept value", userTopRepoCache(loadSaaSUser("ada-example")), badRepo, "", laterStamp)
}

// A refresh writes colony only, and one that finds nothing clears the
// repo there while keeping when it looked.
func TestTopRepoRefreshWritesColony(t *testing.T) {
	defer helperSetupTempDirs(t)()
	users := fixtureUsers(t)
	st := useHubCustomerStore(t, hubCustomerStoreColonyOnly)
	now := time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)

	assoc := topRepoAssociation{TopRepo: "acme/repo", TopRepoURL: "https://github.com/acme/repo", Affiliation: "acme",
		AffiliationSource: affiliationSourceContributions}
	if err := saveUserTopRepoCache(users[0], assoc, now); err != nil {
		t.Fatal(err)
	}
	got, ok := colonyTopRepoAnswer(t, st, users[0])
	if !ok {
		t.Fatal("refresh did not write colony")
	}
	wantTopRepo(t, "refreshed", got, "acme/repo", "https://github.com/acme/repo", now.Format(time.RFC3339))
	if raw := rawUserFile(t, "ada-example"); strings.Contains(raw, "top_repo") {
		t.Fatalf("refresh wrote the cache into the JSON: %s", raw)
	}
	if topRepoRefreshDue(loadSaaSUser("ada-example"), now.Add(time.Hour)) {
		t.Fatal("a fresh colony answer must not be due")
	}

	later := now.Add(topRepoRefreshInterval)
	if err := saveUserTopRepoCache(users[0], topRepoAssociation{}, later); err != nil {
		t.Fatal(err)
	}
	got, ok = colonyTopRepoAnswer(t, st, users[0])
	if !ok {
		t.Fatal("no-data refresh dropped the answer")
	}
	wantTopRepo(t, "no data", got, "", "", later.Format(time.RFC3339))
}

// The rollback export writes the cache back under its old keys, from
// colony.
func TestTopRepoExportedFromColony(t *testing.T) {
	defer helperSetupTempDirs(t)()
	fixtureUsers(t)
	useHubCustomerStore(t, hubCustomerStoreColonyOnly)
	ada := loadSaaSUser("ada-example")
	if err := saveSaaSUser(ada); err != nil {
		t.Fatal(err)
	}
	closeHubCustomerStore()

	rep, err := ExportHubCustomerStore(filepath.Dir(saasUsersDir), t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(rep.UsersDir, "ada-example.json"))
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	if out["top_repo"] != topRepoTestRepo || out["top_repo_url"] != topRepoTestURL || out["top_repo_updated_at"] != topRepoTestStamp {
		t.Fatalf("exported user = %s", data)
	}
}

// The colony-only record round-trips a cache it still holds, and writes
// none once it is moved.
func TestHubCRMRecordKeepsLegacyTopRepo(t *testing.T) {
	old := []byte(`{"version":1,"fields":{"notes":"n","top_repo":"` + topRepoTestRepo + `","top_repo_updated_at":"` + topRepoTestStamp + `"}}`)
	var rec hubCRMRecord
	if err := json.Unmarshal(old, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Fields.Notes != "n" || rec.legacyTopRepo.TopRepo != topRepoTestRepo || rec.legacyTopRepo.UpdatedAt != topRepoTestStamp {
		t.Fatalf("decoded = %+v", rec)
	}
	again, err := json.Marshal(rec)
	if err != nil || !strings.Contains(string(again), `"top_repo":"`+topRepoTestRepo+`"`) || !strings.Contains(string(again), `"notes":"n"`) {
		t.Fatalf("re-encoded = %s, %v", again, err)
	}
	rec.legacyTopRepo = topRepoCache{}
	if moved, _ := json.Marshal(rec); strings.Contains(string(moved), "top_repo") {
		t.Fatalf("a moved cache was written: %s", moved)
	}
}

func TestNewerTopRepo(t *testing.T) {
	older := topRepoCache{TopRepo: "a/old", UpdatedAt: "2026-01-01T00:00:00Z"}
	newer := topRepoCache{TopRepo: "a/new", UpdatedAt: "2026-02-01T00:00:00Z"}
	unstamped := topRepoCache{TopRepo: "a/none"}
	for _, c := range []struct {
		a, b, want topRepoCache
	}{
		{older, newer, newer},
		{newer, older, newer},
		{unstamped, older, older},
		{older, unstamped, older},
		{unstamped, topRepoCache{}, unstamped},
		{topRepoCache{}, older, older},
		{older, older, older},
	} {
		if got := newerTopRepo(c.a, c.b); got != c.want {
			t.Errorf("newerTopRepo(%+v, %+v) = %+v, want %+v", c.a, c.b, got, c.want)
		}
	}
}

// A save carrying an older copy never rolls a newer answer back.
func TestTopRepoStaleSaveKeepsNewerAnswer(t *testing.T) {
	defer helperSetupTempDirs(t)()
	users := fixtureUsers(t)
	st := useHubCustomerStore(t, hubCustomerStoreColonyOnly)
	now := time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)
	assoc := topRepoAssociation{TopRepo: "acme/repo", TopRepoURL: "https://github.com/acme/repo"}
	if err := saveUserTopRepoCache(users[0], assoc, now); err != nil {
		t.Fatal(err)
	}
	ada := loadSaaSUser("ada-example")
	ada.topRepo = topRepoCache{TopRepo: topRepoTestRepo, TopRepoURL: topRepoTestURL, UpdatedAt: topRepoTestStamp}
	if err := saveSaaSUser(ada); err != nil {
		t.Fatal(err)
	}
	got, ok := colonyTopRepoAnswer(t, st, users[0])
	if !ok {
		t.Fatal("answer gone")
	}
	wantTopRepo(t, "after a stale save", got, "acme/repo", "https://github.com/acme/repo", now.Format(time.RFC3339))
}

// A cache that recorded no refresh time moves without one, so the user
// stays due for a refresh, and a URL without its repo is never moved.
func TestTopRepoUnstampedAndURLOnly(t *testing.T) {
	defer helperSetupTempDirs(t)()
	users := fixtureUsers(t)
	st := useHubCustomerStore(t, hubCustomerStoreColonyOnly)
	// Stripped first, so colony is the only copy.
	if err := saveSaaSUser(loadSaaSUser("ada-example")); err != nil {
		t.Fatal(err)
	}
	id := crmPersonID(users[0])
	if err := st.DeleteAnswer(id, crmSourceTopRepo); err != nil {
		t.Fatal(err)
	}
	if _, err := topRepoPut(st, id, topRepoCache{TopRepo: "example-org/unstamped"}); err != nil {
		t.Fatal(err)
	}
	got, ok := colonyTopRepoAnswer(t, st, users[0])
	if !ok {
		t.Fatal("unstamped cache not moved")
	}
	wantTopRepo(t, "unstamped", got, "example-org/unstamped", "", "")
	ada := loadSaaSUser("ada-example")
	if !topRepoRefreshDue(ada, time.Now()) {
		t.Fatal("an unstamped cache must stay due for a refresh")
	}
	if _, err := topRepoPut(st, id, topRepoCache{TopRepoURL: topRepoTestURL, UpdatedAt: "2027-01-01T00:00:00Z"}); !errors.Is(err, errTopRepoUnstorable) {
		t.Fatalf("a URL without its repo = %v, want errTopRepoUnstorable", err)
	}
}

// Colony (fail-safe) mode: the save mirrors the cache into colony and keeps
// the JSON as the full rollback copy; a person whose sync failed reads the
// JSON.
func TestTopRepoColonyModeMirrorsAndDirtyReadsJSON(t *testing.T) {
	defer helperSetupTempDirs(t)()
	users := fixtureUsers(t)
	st := useHubCustomerStore(t, hubCustomerStoreColony)
	now := time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)
	assoc := topRepoAssociation{TopRepo: "acme/repo", TopRepoURL: "https://github.com/acme/repo"}
	if err := saveUserTopRepoCache(users[0], assoc, now); err != nil {
		t.Fatal(err)
	}
	got, ok := colonyTopRepoAnswer(t, st, users[0])
	if !ok {
		t.Fatal("colony mode did not mirror the cache")
	}
	wantTopRepo(t, "colony mode", got, "acme/repo", "https://github.com/acme/repo", now.Format(time.RFC3339))
	if raw := rawUserFile(t, "ada-example"); !strings.Contains(raw, `"top_repo": "acme/repo"`) {
		t.Fatalf("colony mode dropped the JSON rollback copy: %s", raw)
	}

	// Colony behind the JSON for a dirty person: the JSON copy is read.
	id := crmPersonID(users[0])
	if _, err := topRepoPut(st, id, topRepoCache{TopRepo: "acme/newer", UpdatedAt: now.Add(time.Hour).Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	hubCRM.mu.Lock()
	hubCRM.markCRM(id, errCRMNotStored)
	hubCRM.mu.Unlock()
	t.Cleanup(func() { hubCRM.mu.Lock(); hubCRM.markCRM(id, nil); hubCRM.mu.Unlock() })
	if c := userTopRepoCache(loadSaaSUser("ada-example")); c.TopRepo != "acme/repo" {
		t.Fatalf("dirty person read %+v, want the JSON copy", c)
	}
}
