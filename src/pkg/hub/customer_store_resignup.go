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
// The new account is a new person. The hub creates a colony person with a
// new random id (crmFreshPersonPrefix plus random hex, no personal data) and
// no identities, records the id in the user's JSON (CRMPersonID), and every
// colony read and write for the account uses it. The tombstones stay exactly
// as they are: the erased sign-in identity is never attached to the new
// person, and nothing the erased person held is copied over. The consent the
// person grants is the new account's own.
//
// The id is given only to a brand-new account (ensureSaaSUser), to an
// account saved by an earlier release on its first consent grant, and at
// the boot sync. Any other save keeps the old behaviour, so a save of a copy
// loaded before a delete never puts the erased record into a new person.

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"strings"

	"github.com/hivecommons/colony/store"
)

const (
	// crmFreshPersonPrefix starts every colony person id the hub gives a
	// re-sign-up, so the orphan passes can tell such a person (named only
	// inside its user file) from one named by its file.
	crmFreshPersonPrefix = "hub-resignup-"
	// crmFreshPersonRandomBytes is the random part of the id.
	crmFreshPersonRandomBytes = 16
)

// crmFreshPerson reports whether u holds a colony person of its own after an
// erasure.
func crmFreshPerson(u *SaaSUser) bool {
	return u != nil && strings.TrimSpace(u.CRMPersonID) != ""
}

// crmIsFreshPersonID reports whether a colony person id is one the hub gave
// a re-sign-up.
func crmIsFreshPersonID(id string) bool {
	return strings.HasPrefix(id, crmFreshPersonPrefix)
}

func crmNewFreshPersonID() (string, error) {
	b := make([]byte, crmFreshPersonRandomBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return crmFreshPersonPrefix + hex.EncodeToString(b), nil
}

// crmNeedsFreshPerson reports whether u needs a new colony person: its
// sign-in identity was erased and it has none of its own, or the one it has
// was erased too. A person of its own that is merely missing (a restored
// colony.db) is created again under the same id. The caller holds
// hubCRM.mu.
func crmNeedsFreshPerson(st *store.Store, u *SaaSUser) (bool, error) {
	if crmFreshPerson(u) {
		id := strings.TrimSpace(u.CRMPersonID)
		if _, err := st.Get(id); err == nil {
			return false, nil
		} else if !errors.Is(err, store.ErrNotFound) {
			return false, err
		}
		_, err := st.Upsert(store.PersonSpec{ID: id})
		if errors.Is(err, store.ErrTombstoned) {
			return true, nil
		}
		return false, err
	}
	primary, ok := crmPrimaryIdentity(u)
	if !ok {
		return false, nil
	}
	return st.IsTombstoned(primary.Ref())
}

// crmGiveFreshPersonLocked creates a new colony person for u and sets
// u.CRMPersonID; the caller saves it. Two saves racing before the JSON holds
// the id share one person. The caller holds hubCRM.mu.
func crmGiveFreshPersonLocked(st *store.Store, u *SaaSUser) error {
	canonical := strings.TrimSpace(userCanonicalID(u))
	current := strings.TrimSpace(u.CRMPersonID)
	if id, ok := hubCRM.fresh[canonical]; ok && id != current {
		u.CRMPersonID = id
		return nil
	}
	if path, err := saveSaaSUserPath(u); err == nil {
		if onDisk, err := readHubUserForSync(path); err == nil {
			if id := strings.TrimSpace(onDisk.CRMPersonID); id != "" && id != current {
				if _, err := st.Get(id); err == nil {
					u.CRMPersonID = id
					return nil
				}
			}
		}
	}
	id, err := crmNewFreshPersonID()
	if err != nil {
		return err
	}
	if _, err := st.Upsert(store.PersonSpec{ID: id}); err != nil {
		return err
	}
	if hubCRM.fresh == nil {
		hubCRM.fresh = make(map[string]string)
	}
	hubCRM.fresh[canonical] = id
	u.CRMPersonID = id
	slog.Info("hub customer store: sign-up after an erasure is a new colony person; the erased record stays tombstoned")
	return nil
}

// crmAssignFreshPersonID gives u a new colony person when it needs one and
// reports whether it set u.CRMPersonID, for the caller to save. It does
// nothing in json mode or with no store open. A colony error is logged and
// leaves u as it was, so the save goes ahead as before (in colony-only its
// colony write then falls back to the full JSON record).
func crmAssignFreshPersonID(u *SaaSUser) bool {
	if u == nil {
		return false
	}
	st, mode := hubCRM.active()
	if st == nil || mode == hubCustomerStoreJSON {
		return false
	}
	hubCRM.mu.Lock()
	defer hubCRM.mu.Unlock()
	need, err := crmNeedsFreshPerson(st, u)
	if err != nil {
		slog.Warn("hub customer store: erasure check failed; save goes ahead without a new person", "error", crmErrClass(err))
		return false
	}
	if !need {
		return false
	}
	if err := crmGiveFreshPersonLocked(st, u); err != nil {
		slog.Warn("hub customer store: new person for a sign-up after an erasure not created", "error", crmErrClass(err))
		return false
	}
	return true
}

// crmRecordFreshPersonID writes u.CRMPersonID into the user's record as it
// is on disk now, changing nothing else in it.
func crmRecordFreshPersonID(u *SaaSUser) error {
	path, err := saveSaaSUserPath(u)
	if err != nil {
		return err
	}
	onDisk, err := readHubUserForSync(path)
	if err != nil {
		return err
	}
	onDisk.CRMPersonID = u.CRMPersonID
	return writeSaaSUserFile(onDisk)
}

// crmBootFreshPersonLocked is the boot sync's pass for an account saved
// after an erasure by an earlier release: it gets its person and the id is
// written into its record. Nothing else writes at boot. A failure is logged
// and the account is skipped by the sync, as before. The caller holds
// hubCRM.mu.
func crmBootFreshPersonLocked(st *store.Store, u *SaaSUser) {
	need, err := crmNeedsFreshPerson(st, u)
	if err != nil || !need {
		return
	}
	if err := crmGiveFreshPersonLocked(st, u); err != nil {
		slog.Warn("hub customer store: boot could not give a re-sign-up its colony person", "error", crmErrClass(err))
		return
	}
	if err := writeSaaSUserFile(u); err != nil {
		slog.Warn("hub customer store: boot could not record a re-sign-up's colony person", "error", crmErrClass(err))
	}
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
