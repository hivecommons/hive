package hivectl

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// The five mutations `hivectl hives` and the TUI's Hives pane (#8128) share.
//
// Before this file the mutations lived in pkg/hivectl/commands as four-line
// sequences inside the cobra RunE bodies — find, set, Save, WriteEnvProjection.
// That was fine while the CLI was the only surface. It stops being fine the
// moment a second one exists, because every one of those sequences carries a
// rule that is easy to get subtly wrong in a copy: removing the ACTIVE profile
// has to re-elect one, renaming the active profile has to carry `Active` with
// it, and every mutation has to write profiles.yml BEFORE the projection.
//
// So the rules live here, on the set and the store, and both surfaces call
// them. The phrasing of the messages an operator reads stays with each surface
// — a TUI overlay and a shell command do not give the same advice — which is
// why these return sentinel errors rather than prose.

// ErrProfileExists reports that the requested name is already taken.
var ErrProfileExists = errors.New("hive profile already exists")

// ErrStaleRevision reports that profiles.yml changed after the set being
// committed was loaded, so the edit was reviewed against a state that no longer
// exists. Nothing is written; the caller reloads and asks again.
var ErrStaleRevision = errors.New("hive profiles changed since they were loaded; the change requires renewed review")

// Use marks name as the active profile.
//
// It does NOT write: callers pair it with Commit, so a validation failure
// cannot leave a half-applied switch on disk. already reports that the profile
// was active before the call, which callers use to say "was already active"
// rather than claiming a switch that did not happen.
func (set *ProfileSet) Use(name string) (profile Profile, already bool, err error) {
	target, _ := set.Find(name)
	if target == nil {
		return Profile{}, false, fmt.Errorf("%w: %q", ErrProfileNotFound, name)
	}
	already = strings.EqualFold(set.Active, target.Name)
	set.Active = target.Name
	return *target, already, nil
}

// SetDisabled pauses or resumes solicitation without changing rank or credentials.
func (set *ProfileSet) SetDisabled(name string, disabled bool) error {
	target, _ := set.Find(name)
	if target == nil {
		return fmt.Errorf("%w: %q", ErrProfileNotFound, name)
	}
	target.Disabled = disabled
	return nil
}

// Add appends a profile, optionally making it active.
//
// The FIRST profile added to an empty set is always made active regardless of
// the flag: a set with profiles and no active one resolves to the first entry
// anyway (ActiveProfile), so recording it is the difference between a stated
// fact and one the reader has to know a rule to infer.
func (set *ProfileSet) Add(profile Profile, activate bool) error {
	if err := ValidateProfileName(profile.Name); err != nil {
		return err
	}
	if clash, _ := set.Find(profile.Name); clash != nil {
		return fmt.Errorf("%w: %q (%s)", ErrProfileExists, clash.Name, clash.Hub)
	}
	if hive, relay := set.FindRelay(profile.Name); relay != nil {
		return fmt.Errorf("%w: %q is a relay of hive %q", ErrProfileExists, relay.Name, hive.Name)
	}
	if set.Version == 0 {
		set.Version = ProfilesVersion
	}
	set.Profiles = append(set.Profiles, profile)
	if activate || set.Active == "" {
		set.Active = profile.Name
	}
	return nil
}

// Rename changes a profile's name, carrying the active marker with it.
//
// A pure case change ("acme" -> "Acme") collides with itself under the
// case-insensitive uniqueness rule, so it is a clash only when the new name
// lands on a DIFFERENT profile.
func (set *ProfileSet) Rename(oldName, newName string) (Profile, error) {
	if err := ValidateProfileName(newName); err != nil {
		return Profile{}, err
	}
	target, _ := set.Find(oldName)
	if target == nil {
		return Profile{}, fmt.Errorf("%w: %q", ErrProfileNotFound, oldName)
	}
	if clash, _ := set.Find(newName); clash != nil && clash != target {
		return Profile{}, fmt.Errorf("%w: %q (%s)", ErrProfileExists, clash.Name, clash.Hub)
	}
	if hive, relay := set.FindRelay(newName); relay != nil {
		return Profile{}, fmt.Errorf("%w: %q is a relay of hive %q", ErrProfileExists, relay.Name, hive.Name)
	}
	wasActive := strings.EqualFold(set.Active, target.Name)
	target.Name = newName
	if wasActive {
		set.Active = newName
	}
	return *target, nil
}

// Remove drops a profile and re-elects an active one when it was the active
// profile.
//
// The removed profile is returned by VALUE and before the slice is spliced, so
// a caller can still name the hive (and its hub) in the message it prints about
// a credential that no longer exists anywhere.
func (set *ProfileSet) Remove(name string) (removed Profile, wasActive bool, err error) {
	target, index := set.Find(name)
	if target == nil {
		return Profile{}, false, fmt.Errorf("%w: %q", ErrProfileNotFound, name)
	}
	removed = *target
	wasActive = strings.EqualFold(set.Active, removed.Name)
	set.Profiles = append(set.Profiles[:index], set.Profiles[index+1:]...)
	if wasActive {
		// An empty set keeps an empty Active rather than a dangling name:
		// Validate refuses an active that names no profile, so carrying the
		// removed name forward would make the very next Save fail.
		set.Active = ""
		if len(set.Profiles) > 0 {
			set.Active = set.Profiles[0].Name
		}
	}
	return removed, wasActive, nil
}

// Move shifts a profile by delta in The Commons rank order.
func (set *ProfileSet) Move(name string, delta int) (Profile, bool, error) {
	target, index := set.Find(name)
	if target == nil {
		return Profile{}, false, fmt.Errorf("%w: %q", ErrProfileNotFound, name)
	}
	next := index + delta
	if next < 0 {
		next = 0
	}
	if next >= len(set.Profiles) {
		next = len(set.Profiles) - 1
	}
	if next == index {
		return *target, false, nil
	}
	profile := set.Profiles[index]
	set.Profiles = append(set.Profiles[:index], set.Profiles[index+1:]...)
	set.Profiles = append(set.Profiles, Profile{})
	copy(set.Profiles[next+1:], set.Profiles[next:])
	set.Profiles[next] = profile
	if len(set.Profiles) > 0 {
		set.Active = set.Profiles[0].Name
	}
	return profile, true, nil
}

// SetCommonsStrategy records how the relay chooses the next subscribed hive.
func (set *ProfileSet) SetCommonsStrategy(strategy string) error {
	strategy = strings.ToLower(strings.TrimSpace(strategy))
	if err := ValidateCommonsStrategy(strategy); err != nil {
		return err
	}
	if strategy == "" {
		strategy = CommonsStrategyRanked
	}
	set.CommonsStrategy = strategy
	return nil
}

// Commit persists a mutated set: profiles.yml first, then the contributor.env
// projection regenerated from it.
//
// ORDER MATTERS and is the whole reason this is one function rather than two
// calls at each site. profiles.yml is the source of truth, so it is written
// first: if the projection then fails, the credentials are already safe on disk
// and re-running any mutating command regenerates the env file. Writing the
// projection first and failing to save would leave a contributor.env describing
// hives no file records — a relay soliciting from a hub the operator can no
// longer see, rename or remove.
//
// Commit holds the store's cross-process lock for the whole read → validate →
// write, but it does NOT check that set is still based on what is on disk: it
// is last-writer-wins. Callers that loaded the set they are committing should
// use CommitExpecting so a concurrent CLI, TUI or Web edit is never lost.
func (s *ProfileStore) Commit(set *ProfileSet) error {
	return s.commit(set, nil)
}

// CommitExpecting is Commit guarded by an expected revision: under the lock it
// re-reads profiles.yml and refuses with ErrStaleRevision, writing nothing,
// unless the file is still exactly the one expected was taken from. Pass the
// Revision of the set as it was loaded ("" expects no profiles.yml at all).
//
// A reload before mutating narrows the window but cannot close it — another
// process can commit between the reload and the write — and an in-process
// mutex only serialises one process. The lock plus this check is what makes
// the CLI, the TUI and the Web UI safe to run side by side.
func (s *ProfileStore) CommitExpecting(set *ProfileSet, expected string) error {
	return s.commit(set, &expected)
}

func (s *ProfileStore) commit(set *ProfileSet, expected *string) error {
	if set == nil {
		return errors.New("refusing to commit a nil hive profile set")
	}
	if err := set.Validate(); err != nil {
		return err
	}
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	saved, err := s.Load()
	if err != nil {
		return err
	}
	if expected != nil {
		current := ""
		if saved != nil {
			current = saved.revision
		}
		if current != *expected {
			return fmt.Errorf("%w: %s", ErrStaleRevision, s.Path())
		}
	}
	// Persist the generation before the env projection, so retries and process
	// restarts never reuse an older scope version. Save alone is not a mutation.
	previous := set.RepoScopeVersion
	version := previous
	if saved != nil && saved.RepoScopeVersion > version {
		version = saved.RepoScopeVersion
	}
	if version == ^uint64(0) {
		return errors.New("repository scope version exhausted")
	}
	set.RepoScopeVersion = version + 1
	if err := s.Save(set); err != nil {
		set.RepoScopeVersion = previous
		return err
	}
	return s.WriteEnvProjection(set)
}

// FindHive resolves a discovery target by origin, not profile name or path.
// Legacy users can deliberately have multiple identities at one origin. Never
// guess which credential to adopt in that case; the caller must ask the user.
//
// ValidateHubURL admits hosts the canonical form rejects (compose and k8s
// service names such as ws://hive_hub:8080). Such a legacy profile can never
// match a normalizable target, so it is skipped rather than failing every
// onboarding for the whole set.
func (set *ProfileSet) FindHive(hub string) (*Profile, error) {
	id, err := NormalizeHiveID(hub)
	if err != nil {
		return nil, err
	}
	var found *Profile
	for i := range set.Profiles {
		candidate := &set.Profiles[i]
		candidateID, err := NormalizeHiveID(candidate.Hub)
		if err != nil {
			continue
		}
		if candidateID != id {
			continue
		}
		if found != nil {
			return nil, fmt.Errorf("multiple contributor profiles for hive %s; choose an identity explicitly", id)
		}
		found = candidate
	}
	return found, nil
}

// FindHives returns every profile that targets a hive origin, ordered by name.
// Concurrent isolated relays (#24315) can run several profiles against one hive,
// same contributor but a different backend, model or effort, so callers that
// only need to know whether the hive is ONBOARDED must not treat more than one
// as an error.
func (set *ProfileSet) FindHives(hub string) ([]*Profile, error) {
	id, err := NormalizeHiveID(hub)
	if err != nil {
		return nil, err
	}
	var found []*Profile
	for i := range set.Profiles {
		candidate := &set.Profiles[i]
		candidateID, err := NormalizeHiveID(candidate.Hub)
		if err != nil || candidateID != id {
			continue
		}
		found = append(found, candidate)
	}
	sort.Slice(found, func(i, j int) bool { return found[i].Name < found[j].Name })
	return found, nil
}

// FindPreferredHive resolves a hive origin to the profile a discovery flow
// should display and reuse: the ACTIVE profile when it targets that origin, else
// the first by name. It returns (nil, nil) when nothing targets the origin.
// Unlike FindHive it never refuses because a second instance of the same hive
// exists, which is a supported shape now: hub listing, adoption review and
// refresh must not fail because a contributor runs two instances.
// Identity-sensitive flows still use FindHive.
func (set *ProfileSet) FindPreferredHive(hub string) (*Profile, error) {
	matches, err := set.FindHives(hub)
	if err != nil || len(matches) == 0 {
		return nil, err
	}
	if active := set.ActiveProfile(); active != nil {
		for _, candidate := range matches {
			if candidate.Name == active.Name {
				return candidate, nil
			}
		}
	}
	return matches[0], nil
}

// EnsureHive gives preset/hub onboarding set semantics. An existing subscription
// is returned unchanged, including its endpoint, token and personal consent.
// Callers merge reviewed recommendations explicitly, never by overwriting it
// with a publisher's profile. A different origin needs its own registration.
// Add remains available for intentionally distinct legacy contributor identities.
func (set *ProfileSet) EnsureHive(profile Profile, activate bool) (target *Profile, added bool, err error) {
	existing, err := set.FindHive(profile.Hub)
	if err != nil {
		return nil, false, err
	}
	if existing != nil {
		if activate {
			set.Active = existing.Name
		}
		return existing, false, nil
	}
	if err := profile.Selection.Validate(); err != nil {
		return nil, false, err
	}
	if err := set.Add(profile, activate); err != nil {
		return nil, false, err
	}
	return &set.Profiles[len(set.Profiles)-1], true, nil
}
