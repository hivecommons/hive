package hub

// A sign-up after an erasure (#20117).
//
// Erasing a hub user forgets their colony person: the person id and every
// identity they held are replaced by tombstones, so no import, sync or
// restore can bring the erased data back. When the same person signs up
// again later, their canonical id and sign-in identity are the erased ones,
// so every colony write for the new account failed with ErrTombstoned, which
// in colony-only mode turned each consent grant into an HTTP 500.
//
// The new account is a new person. colony creates a person with a fresh id
// and no identities, the id is recorded in the user's JSON (CRMPersonID),
// and every colony read and write for the account uses it. The tombstones
// stay exactly as they are: the erased sign-in identity is never attached
// to the new person, and nothing the old person held is copied over. The
// consent the person grants is the new account's own.

import (
	"errors"
	"log/slog"
	"strings"

	"github.com/hivecommons/colony/store"
)

// crmFreshPerson reports whether u holds a colony person of its own after an
// erasure.
func crmFreshPerson(u *SaaSUser) bool {
	return u != nil && strings.TrimSpace(u.CRMPersonID) != ""
}

// crmAssignFreshPersonID gives u a new colony person when colony erased u's
// sign-in identity before, and records its id in u.CRMPersonID for the
// caller to save. It reports whether it set the id. It does nothing in json
// mode, with no store open, or for a user that already has one.
func crmAssignFreshPersonID(u *SaaSUser) (bool, error) {
	if u == nil || crmFreshPerson(u) {
		return false, nil
	}
	st, mode := hubCRM.active()
	if st == nil || mode == hubCustomerStoreJSON {
		return false, nil
	}
	primary, ok := crmPrimaryIdentity(u)
	if !ok {
		return false, nil
	}
	tomb, err := st.IsTombstoned(primary.Ref())
	if err != nil {
		if mode != hubCustomerStoreColonyOnly {
			// The JSON is the truth in shadow and colony mode: its save
			// goes ahead and the mirror skips this person, as before.
			slog.Warn("hub customer store: erasure check failed; json save goes ahead", "error", crmErrClass(err))
			return false, nil
		}
		return false, err
	}
	if !tomb {
		return false, nil
	}
	canonical := strings.TrimSpace(userCanonicalID(u))
	hubCRM.mu.Lock()
	defer hubCRM.mu.Unlock()
	// A save that raced this one may have given the account its person
	// already, in this process or on disk.
	if id, ok := hubCRM.fresh[canonical]; ok {
		u.CRMPersonID = id
		return true, nil
	}
	if path, err := saveSaaSUserPath(u); err == nil {
		if onDisk, err := readHubUserForSync(path); err == nil && crmFreshPerson(onDisk) {
			u.CRMPersonID = strings.TrimSpace(onDisk.CRMPersonID)
			return true, nil
		}
	}
	// No id and no identities: colony picks a new random id, which holds no
	// personal data. The erased identity stays tombstoned and unattached.
	p, err := st.Upsert(store.PersonSpec{})
	if err != nil {
		if mode != hubCustomerStoreColonyOnly {
			slog.Warn("hub customer store: new person for a sign-up after an erasure not created; json save goes ahead", "error", crmErrClass(err))
			return false, nil
		}
		return false, err
	}
	if hubCRM.fresh == nil {
		hubCRM.fresh = make(map[string]string)
	}
	hubCRM.fresh[canonical] = p.ID
	u.CRMPersonID = p.ID
	slog.Info("hub customer store: sign-up after an erasure is a new colony person; the erased record stays tombstoned")
	return true, nil
}

// crmEnsurePrimary makes colony person id hold u's sign-in identity, and
// reports whether it wrote anything. For a user with a person of their own
// after an erasure, a tombstoned sign-in identity is left out instead of
// failing: the person is created without it when missing (exists false),
// and nothing is written when it is there.
func crmEnsurePrimary(st *store.Store, id string, u *SaaSUser, primary store.Identity, exists bool) (bool, error) {
	err := upsertCRMPrimary(st, id, primary)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, store.ErrTombstoned) || !crmFreshPerson(u) {
		return false, err
	}
	if exists {
		return false, nil
	}
	if _, err := st.Upsert(store.PersonSpec{ID: id}); err != nil {
		return false, err
	}
	return true, nil
}
