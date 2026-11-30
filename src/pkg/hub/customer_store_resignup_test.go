package hub

// Tests for a sign-up after an erasure (#20117). Every person here is
// synthetic.

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/colony/store"
)

const resignupLogin = "ada-example"

// erasedValues are values the erased fixture account held; none may appear
// on the new person.
var erasedValues = []string{"Ada Example", "met at a synthetic conference", "Example Org", "U000EXAMPLE", "ada@corp.example"}

// signUpAgain saves a new account for resignupLogin, as a sign-up does.
func signUpAgain(t *testing.T) *SaaSUser {
	t.Helper()
	u := &SaaSUser{GitHubUsername: resignupLogin, CreatedAt: "2026-11-30T00:00:00Z", Hives: map[string]string{"own": "viewer"}}
	if err := saveSaaSUser(u); err != nil {
		t.Fatalf("sign-up after an erasure: %v", err)
	}
	got := loadSaaSUser(resignupLogin)
	if got == nil {
		t.Fatal("new account not saved")
	}
	return got
}

// assertNewPerson checks the invariants of #20117: the new account is a new
// colony person, the erased person and its tombstones stay, and nothing the
// erased person held is on the new one.
func assertNewPerson(t *testing.T, st *store.Store, u *SaaSUser) store.Person {
	t.Helper()
	oldID := crmPersonID(&SaaSUser{GitHubUsername: resignupLogin})
	newID := crmPersonID(u)
	if !crmFreshPerson(u) || newID == oldID || strings.Contains(newID, resignupLogin) {
		t.Fatalf("new account colony id = %q (erased id %q), want a new id holding no login", newID, oldID)
	}
	if _, err := st.Get(oldID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("erased person is back: %v", err)
	}
	if tomb, err := st.IsTombstoned(store.IdentityRef{Kind: store.KindGitHub, Value: resignupLogin}); err != nil || !tomb {
		t.Fatalf("erased login tombstone = %v, %v; want it kept", tomb, err)
	}
	p, err := st.Get(newID)
	if err != nil {
		t.Fatalf("new person not in colony: %v", err)
	}
	if len(p.Identities) != 0 || len(p.Held) != 0 {
		t.Fatalf("new person holds identities %+v / held %+v; the erased login must stay unattached", p.Identities, p.Held)
	}
	for _, f := range p.Facts {
		for _, v := range erasedValues {
			if f.Value == v {
				t.Fatalf("erased value %q came back on the new person (field %s)", v, f.Field)
			}
		}
	}
	for _, v := range erasedValues {
		if strings.Contains(string(p.Attachments[crmAttachRecord]), v) {
			t.Fatalf("erased value %q came back in the new person's record", v)
		}
	}
	return p
}

// In every colony mode a sign-up after an erasure saves, and its consent
// grant works (it was an HTTP 500 in colony-only), on a new colony person.
func TestHubCustomerStoreResignupAfterErasure(t *testing.T) {
	for _, mode := range []string{hubCustomerStoreColonyOnly, hubCustomerStoreColony, hubCustomerStoreShadow} {
		t.Run(mode, func(t *testing.T) {
			defer helperSetupTempDirs(t)()
			fixtureUsers(t)
			st := useHubCustomerStore(t, mode)
			deleteAdminUser(t, newHandlerHub(), resignupLogin)

			u := signUpAgain(t)
			if onDisk := userFileJSON(t, u); onDisk["crm_person_id"] != crmPersonID(u) {
				t.Fatalf("crm_person_id on disk = %v, want %q", onDisk["crm_person_id"], crmPersonID(u))
			}
			assertNewPerson(t, st, u)

			// Fresh consent: the grant is stored and read back.
			writeMatchConsent(t, u, "own", func(c *customerConsent) { c.Fields.RealName = true })
			if c := readMatchConsent(t, u, "own"); !c.Fields.RealName {
				t.Fatalf("consent after a sign-up after an erasure = %+v", c)
			}
			if hubCRM.isDirty(crmPersonID(u)) {
				t.Fatal("new person left dirty: colony did not take its writes")
			}
			assertNewPerson(t, st, u)

			// A save that changes nothing keeps the same person.
			again := loadSaaSUser(resignupLogin)
			if err := saveSaaSUser(again); err != nil {
				t.Fatal(err)
			}
			if crmPersonID(loadSaaSUser(resignupLogin)) != crmPersonID(u) {
				t.Fatal("a later save moved the account to another colony person")
			}

			// Erasing the new account erases the new person; a third sign-up
			// is a new person again.
			deleteAdminUser(t, newHandlerHub(), resignupLogin)
			if _, err := st.Get(crmPersonID(u)); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("second erasure left the new person: %v", err)
			}
			third := signUpAgain(t)
			if crmPersonID(third) == crmPersonID(u) {
				t.Fatal("third sign-up reused the erased second person")
			}
			assertNewPerson(t, st, third)
		})
	}
}

// An account saved after an erasure by a release before #20117 has no
// colony person of its own; its first consent grant in colony-only gives it
// one instead of failing.
func TestHubColonyOnlyResignupSavedBeforeFix(t *testing.T) {
	defer helperSetupTempDirs(t)()
	fixtureUsers(t)
	st := useHubCustomerStore(t, hubCustomerStoreColonyOnly)
	deleteAdminUser(t, newHandlerHub(), resignupLogin)
	if err := os.WriteFile(filepath.Join(saasUsersDir, resignupLogin+".json"),
		[]byte(`{"github_username":"`+resignupLogin+`","hives":{"own":"viewer"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	u := loadSaaSUser(resignupLogin)
	if u == nil || crmFreshPerson(u) {
		t.Fatalf("pre-fix account = %+v", u)
	}

	writeMatchConsent(t, u, "own", func(c *customerConsent) { c.Fields.RealName = true })
	got := loadSaaSUser(resignupLogin)
	if c := readMatchConsent(t, got, "own"); !c.Fields.RealName {
		t.Fatalf("consent = %+v", c)
	}
	assertNewPerson(t, st, got)
}

// Nobody else gets a colony id of their own: an account colony never erased
// keeps its canonical id, and nothing is added to its JSON.
func TestHubCustomerStoreNoFreshIDWithoutErasure(t *testing.T) {
	for _, mode := range []string{hubCustomerStoreColonyOnly, hubCustomerStoreShadow} {
		t.Run(mode, func(t *testing.T) {
			defer helperSetupTempDirs(t)()
			users := fixtureUsers(t)
			useHubCustomerStore(t, mode)
			bob := loadSaaSUser("bob-example")
			bob.Notes = "synthetic note"
			if err := saveSaaSUser(bob); err != nil {
				t.Fatal(err)
			}
			got := loadSaaSUser("bob-example")
			if crmFreshPerson(got) || crmPersonID(got) != crmPersonID(users[1]) {
				t.Fatalf("bob colony id = %q, want the canonical %q", crmPersonID(got), crmPersonID(users[1]))
			}
			if _, ok := userFileJSON(t, got)["crm_person_id"]; ok {
				t.Fatal("crm_person_id written for an account colony never erased")
			}
		})
	}
}

// json mode never opens a person for a sign-up: the JSON is the only store.
func TestHubCustomerStoreResignupJSONModeUntouched(t *testing.T) {
	defer helperSetupTempDirs(t)()
	fixtureUsers(t)
	useHubCustomerStore(t, hubCustomerStoreShadow)
	deleteAdminUser(t, newHandlerHub(), resignupLogin)
	closeHubCustomerStore()
	useHubCustomerStore(t, hubCustomerStoreJSON)
	u := signUpAgain(t)
	if crmFreshPerson(u) {
		t.Fatalf("json mode gave the account a colony person: %q", u.CRMPersonID)
	}
}
