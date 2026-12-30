package hivectl

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Named hive profiles (#8097).
//
// Before this file, the set of hives a contributor lends a CLI to lived in
// `~/.config/hive/contributor.env` as three comma-separated, POSITION-ALIGNED
// lists — HIVE_HUB, HIVE_REGISTRATION_TOKEN, CONTRIBUTOR_ID — paired by index
// (bin/contributor-relay.js). That representation has no names, and one
// hand-edit that drops a single field transposes every hub/token pair after
// it: the relay's `FATAL: HIVE_HUB lists N hub(s) but HIVE_REGISTRATION_TOKEN
// lists M token(s)` refusal exists precisely because the format cannot detect
// a subtler misalignment, and the Justfile's MULTI-HUB PRESERVATION block
// refuses to append to a file whose lists already disagree.
//
// profiles.yml is the named, structured source of truth. contributor.env
// becomes a GENERATED PROJECTION of it (WriteEnvProjection), so nothing
// downstream — relay, container launch path, contribute-k8s — has to change:
// the relay keeps reading the same three variables, and a file this code wrote
// is aligned by construction.
//
// The active profile is projected FIRST in each list. The relay starts at
// activeHubIndex 0, so "first" is "the hub it solicits from when it starts" —
// which is what `hivectl hives use` needs to mean until the relay grows a
// live switch (phase 2 of #8097).

const (
	// ProfilesVersion is the schema version written into profiles.yml. A
	// reader that finds a HIGHER version refuses rather than guessing: the
	// file holds live registration tokens the hub will never reprint, so a
	// partial parse that then round-trips through Save would silently drop
	// fields an older binary does not know about.
	//
	// Within one version the schema only grows: a new optional field whose
	// absence means the old behaviour keeps the version, and every struct
	// below carries an inline Unknown map so an older hivectl's Save writes
	// such a field back untouched. A renamed or removed field, a changed
	// meaning, or a field whose absence an older reader would misread bumps
	// this constant instead (docs/contributor-relay.md#profilesyml-schema-policy).
	ProfilesVersion = 1

	CommonsStrategyRanked   = "ranked"
	CommonsStrategySpread   = "spread"
	CommonsStrategyNeediest = "neediest"
	CommonsStrategyShares   = "shares"

	profilesFileName       = "profiles.yml"
	contributorEnvFileName = "contributor.env"
	relayPIDFileName       = "contributor-relay.pid"
	hubsSeenFileName       = "hubs-seen.json"

	// profilesFileMode is asserted by tests, not merely applied: profiles.yml
	// carries HIVE_REGISTRATION_TOKEN for every hive, the sole long-lived
	// bearer credential for the contributor WebSocket. It matches the 0600 of
	// its siblings (contributor.env, gh-auth.env).
	profilesFileMode = os.FileMode(0o600)
	profilesDirMode  = os.FileMode(0o700)
)

// ErrNoProfiles reports that no profiles.yml exists and there was no legacy
// contributor.env to migrate from — the "you have not run contribute-setup
// yet" case, which callers turn into setup guidance rather than a stack trace.
var ErrNoProfiles = errors.New("no hive profiles configured")

// ErrProfileNotFound reports that no profile carries the requested name.
var ErrProfileNotFound = errors.New("no such hive profile")

// ErrHubNotFound reports that no tracked hub carries the requested name.
var ErrHubNotFound = errors.New("no such tracked hub")

// Profile is one named hive a contributor lends a CLI to.
//
// RegistrationToken is a secret. It is present in the struct because it is
// what the projection needs, and it is deliberately NOT tagged for JSON: the
// `hivectl hives` commands render profiles through the shared printer, and a
// json/yaml `-o` on `hives list` must not spray live tokens across a terminal
// or a CI log. Redacted() is what the commands print.
type Profile struct {
	// Disabled pauses new work without forgetting credentials. Omitted means enabled.
	// AuditLevel is the relay's local audit level (#13456); empty means lifecycle.
	Disabled          bool   `yaml:"disabled,omitempty" json:"disabled"`
	Name              string `yaml:"name" json:"name"`
	Hub               string `yaml:"hub" json:"hub"`
	ContributorID     string `yaml:"contributor_id,omitempty" json:"contributor_id,omitempty"`
	RegistrationToken string `yaml:"registration_token" json:"-"`
	Session           string `yaml:"session,omitempty" json:"session,omitempty"`
	Backend           string `yaml:"backend,omitempty" json:"backend,omitempty"`
	Model             string `yaml:"model,omitempty" json:"model,omitempty"`
	// Effort is the reasoning effort this profile's relay launches with
	// (AGENT_REASONING_EFFORT). Two profiles may target the SAME hive as
	// separate instances (different model or effort, same contributor), so this
	// selection lives on the profile rather than in shared shell state.
	Effort       string       `yaml:"effort,omitempty" json:"effort,omitempty"`
	QuotaReserve QuotaReserve `yaml:"quota_reserve,omitempty" json:"quota_reserve,omitzero"`
	// AutoUpdate is this hive's own relay image auto-update choice (#28142):
	// true keeps the contributor image current, false pins it, and nil keeps
	// whatever the launching environment sets (HIVE_RELAY_AUTO_UPDATE).
	AutoUpdate *bool  `yaml:"auto_update,omitempty" json:"auto_update,omitempty"`
	AuditLevel string `yaml:"audit_level,omitempty" json:"audit_level,omitempty"`
	// Shares is this hive's weight under the `shares` Commons strategy
	// (#24846 H7); 0 means unset, which counts as DefaultHiveShares.
	Shares    int                  `yaml:"shares,omitempty" json:"shares,omitempty"`
	AddedAt   time.Time            `yaml:"added_at,omitempty" json:"added_at,omitempty"`
	Selection *RepositorySelection `yaml:"selection,omitempty" json:"-"`
	// Relays are extra named relays on this hive (#24315), each with its own
	// backend, model and effort. They share this profile's registration and
	// repository selection; see relays.go.
	Relays []Relay `yaml:"relays,omitempty" json:"relays,omitempty"`
	// Unknown keeps keys this hivectl does not recognise, so a save never drops
	// a field a newer hivectl added within the same schema version
	// (docs/contributor-relay.md#profilesyml-schema-policy).
	Unknown map[string]yaml.Node `yaml:",inline" json:"-"`
}

// ProfileSet is the whole file: every hive, plus which one is active.
type ProfileSet struct {
	Version          int                `yaml:"version"`
	Active           string             `yaml:"active,omitempty"`
	CommonsStrategy  string             `yaml:"commons_strategy,omitempty"`
	Profiles         []Profile          `yaml:"profiles"`
	Presets          []PresetProvenance `yaml:"presets,omitempty" json:"-"`
	Hubs             []HubEntry         `yaml:"hubs,omitempty" json:"-"`
	RepoScopeVersion uint64             `yaml:"repo_scope_version,omitempty" json:"-"`
	// Unknown keeps keys this hivectl does not recognise, so a save never drops
	// a field a newer hivectl added within the same schema version
	// (docs/contributor-relay.md#profilesyml-schema-policy).
	Unknown map[string]yaml.Node `yaml:",inline" json:"-"`

	// revision is the content hash of the profiles.yml this set was read
	// from or last written to; "" for a set that never touched the file.
	// See Revision and ProfileStore.CommitExpecting.
	revision string
}

// Hub follow policies. Off requires confirmation for new Hives; current
// snapshots their repositories, and current-and-future-repos also records
// future repository following for newly enrolled Hives.
const (
	HubFollowOff                   = "off"
	HubFollowCurrent               = "current"
	HubFollowCurrentAndFutureRepos = "current-and-future-repos"
)

// HubEntry is a tracked hub: a federation endpoint whose advertised Hives can
// be discovered. It stores no credentials; each Hive still needs its own
// profile to contribute. Reviewed is the last normalized Hive set the
// contributor accepted as the hub's current advertisement.
type HubEntry struct {
	Name     string   `yaml:"name" json:"name"`
	URL      string   `yaml:"url" json:"url"`
	Follow   string   `yaml:"follow,omitempty" json:"follow"`
	Reviewed []string `yaml:"reviewed,omitempty" json:"reviewed,omitempty"`
	// Unknown keeps keys this hivectl does not recognise, so a save never drops
	// a field a newer hivectl added within the same schema version
	// (docs/contributor-relay.md#profilesyml-schema-policy).
	Unknown map[string]yaml.Node `yaml:",inline" json:"-"`
}

// EffectiveFollow reports the follow policy, treating an unset value as off.
func (h HubEntry) EffectiveFollow() string {
	if h.Follow == "" {
		return HubFollowOff
	}
	return h.Follow
}

// ValidateHubFollow accepts the documented hub follow policies; empty means off.
func ValidateHubFollow(follow string) error {
	switch follow {
	case "", HubFollowOff, HubFollowCurrent, HubFollowCurrentAndFutureRepos:
		return nil
	default:
		return fmt.Errorf("hub follow policy %q must be one of %s, %s or %s", follow, HubFollowOff, HubFollowCurrent, HubFollowCurrentAndFutureRepos)
	}
}

// FindHub returns the tracked hub with the given name (case-insensitive) and
// its index.
func (set *ProfileSet) FindHub(name string) (*HubEntry, int) {
	for i := range set.Hubs {
		if strings.EqualFold(set.Hubs[i].Name, name) {
			return &set.Hubs[i], i
		}
	}
	return nil, -1
}

// AddHub tracks a hub for discovery. Names are unique case-insensitively and
// URLs are unique by NormalizeHiveID origin.
func (set *ProfileSet) AddHub(entry HubEntry) error {
	if entry.Follow == "" {
		entry.Follow = HubFollowOff
	}
	if err := validateHubEntry(entry); err != nil {
		return err
	}
	if existing, _ := set.FindHub(entry.Name); existing != nil {
		return fmt.Errorf("hub %q is already tracked", existing.Name)
	}
	id, _ := NormalizeHiveID(entry.URL)
	for _, h := range set.Hubs {
		if other, err := NormalizeHiveID(h.URL); err == nil && other == id {
			return fmt.Errorf("hub URL %s is already tracked as %q", id, h.Name)
		}
	}
	set.Hubs = append(set.Hubs, entry)
	return nil
}

// RemoveHub stops tracking a hub. Profiles of its Hives are untouched.
func (set *ProfileSet) RemoveHub(name string) (HubEntry, error) {
	entry, i := set.FindHub(name)
	if entry == nil {
		return HubEntry{}, fmt.Errorf("%w: %q", ErrHubNotFound, name)
	}
	removed := *entry
	set.Hubs = append(set.Hubs[:i], set.Hubs[i+1:]...)
	if len(set.Hubs) == 0 {
		set.Hubs = nil
	}
	return removed, nil
}

func validateHubEntry(entry HubEntry) error {
	if err := ValidateProfileName(entry.Name); err != nil {
		return fmt.Errorf("hub: %w", err)
	}
	if err := ValidateHubURL(entry.URL); err != nil {
		return fmt.Errorf("hub %q: %w", entry.Name, err)
	}
	if _, err := NormalizeHiveID(entry.URL); err != nil {
		return fmt.Errorf("hub %q: %w", entry.Name, err)
	}
	if err := ValidateHubFollow(entry.Follow); err != nil {
		return fmt.Errorf("hub %q: %w", entry.Name, err)
	}
	reviewed := map[string]struct{}{}
	for _, id := range entry.Reviewed {
		normalized, err := NormalizeHiveID(id)
		if err != nil {
			return fmt.Errorf("hub %q reviewed Hive %q: %w", entry.Name, id, err)
		}
		if _, duplicate := reviewed[normalized]; duplicate {
			return fmt.Errorf("hub %q reviews Hive %q more than once", entry.Name, normalized)
		}
		reviewed[normalized] = struct{}{}
	}
	return nil
}

// ProfileStore reads and writes profiles.yml and its contributor.env
// projection, both inside one config directory.
type ProfileStore struct {
	dir string
}

// NewProfileStore builds a store over an explicit config directory. Tests use
// this to stay off the developer's real credentials; production callers use
// DefaultProfileStore.
func NewProfileStore(dir string) *ProfileStore { return &ProfileStore{dir: dir} }

// DefaultProfileStore places the profiles beside the contributor credentials
// they describe: $HOME/.config/hive. HIVE_CONTRIBUTOR_CONFIG_DIR selects an
// isolated instance directory for relay management commands.
//
// This deliberately does NOT honour XDG_CONFIG_HOME the way DefaultSessionStore
// does. contributor.env's location is hard-coded to $HOME/.config/hive by the
// Justfile (`config_dir := env("HOME") + "/.config/hive"`), by
// src/compose-contributor.yaml's bind mount, and by the docs. profiles.yml is
// the source that file is generated FROM; putting the two in different
// directories on a machine that exports XDG_CONFIG_HOME would mean writing a
// projection the relay never reads.
func DefaultProfileStore() (*ProfileStore, error) {
	if dir := os.Getenv("HIVE_CONTRIBUTOR_CONFIG_DIR"); dir != "" {
		return NewProfileStore(dir), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("locate home directory for the hive profiles file: %w", err)
	}
	return NewProfileStore(filepath.Join(home, ".config", "hive")), nil
}

// ProjectProfile writes a one-profile runtime config under
// instances/<lowercased name>. Profile names are unique case-insensitively, so
// every spelling of one profile shares one instance identity, matching the
// launcher's container and tmux names. It deliberately excludes every other
// profile and projects the selected profile's backend/model so concurrent
// relays cannot share Hive credentials or selection state.
//
// name may also be a relay (#24315). A relay projects its hive's profile with
// the relay's own backend, model and effort, and its instance name as the
// session label, so two relays on one hive hold separate task slots on the
// hub.
func (s *ProfileStore) ProjectProfile(name string) (string, error) {
	set, _, err := s.LoadOrMigrate()
	if err != nil {
		return "", err
	}
	profile, relay := set.FindInstance(name)
	if profile == nil {
		return "", fmt.Errorf("%w: %q", ErrProfileNotFound, name)
	}
	if profile.Name == "." || profile.Name == ".." {
		return "", fmt.Errorf("hive profile name %q cannot be used as an instance directory; rename the profile first", profile.Name)
	}
	instanceName := profile.Name
	selected := *profile
	selected.Relays = nil
	effort := profile.Effort
	var budget RelayBudget
	var modelServer ModelServer
	if relay != nil {
		instanceName = relay.Name
		selected.Backend, selected.Model, effort = relay.Backend, relay.Model, relay.Effort
		selected.QuotaReserve = relay.QuotaReserve
		selected.AutoUpdate = relay.AutoUpdate
		budget = relay.Budget.WithModelServer(relay.ModelServer)
		modelServer = relay.ModelServer
		selected.Session = InstanceName(relay.Name)
	}
	sourceEnv, err := readEnvFile(s.EnvPath())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read source backend configuration: %w", err)
	}
	projected := &ProfileSet{
		Version:          ProfilesVersion,
		Active:           profile.Name,
		CommonsStrategy:  set.CommonsStrategy,
		RepoScopeVersion: set.RepoScopeVersion,
		Profiles:         []Profile{selected},
	}
	dir := s.InstanceDir(instanceName)
	instance := NewProfileStore(dir)
	if err := os.MkdirAll(dir, profilesDirMode); err != nil {
		return "", fmt.Errorf("create isolated hive config dir %s: %w", dir, err)
	}
	if err := os.Chmod(dir, profilesDirMode); err != nil {
		return "", fmt.Errorf("restrict isolated hive config dir %s: %w", dir, err)
	}
	if err := instance.Save(projected); err != nil {
		return "", fmt.Errorf("write isolated hive profile: %w", err)
	}
	// Instance projections must not retain an earlier profile's token in the
	// generated env or its backup when a named profile is repurposed.
	for _, path := range []string{instance.EnvPath(), instance.EnvPath() + ".bak"} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("remove stale isolated contributor environment %s: %w", path, err)
		}
	}
	if err := instance.WriteEnvProjection(projected); err != nil {
		return "", fmt.Errorf("write isolated contributor environment: %w", err)
	}
	env, err := readEnvFile(instance.EnvPath())
	if err != nil {
		return "", fmt.Errorf("read isolated contributor environment: %w", err)
	}
	// Copy only the setup-owned provider setting, not the source Hive
	// credentials or its backend/model overrides. An address in the caller's
	// environment wins over the saved one, because the inference key comes from
	// that environment too and the two belong together.
	endpoint, err := callerLiteLLMEndpoint()
	if err != nil {
		return "", err
	}
	if endpoint == "" && sourceEnv != nil {
		endpoint = sourceEnv.value(liteLLMEndpointEnv)
	}
	if endpoint != "" {
		env.set(liteLLMEndpointEnv, endpoint)
	}
	// Project only the selected instance's launch settings.
	for key, value := range map[string]string{
		"AGENT_BACKEND":          selected.Backend,
		"AGENT_MODEL":            selected.Model,
		"AGENT_REASONING_EFFORT": effort,
		"HIVE_CONTRIBUTOR_QUOTA_MIN_REMAINING_PCT":        selected.QuotaReserve.MinRemainingPct,
		"HIVE_CONTRIBUTOR_QUOTA_SHORT_MIN_REMAINING_PCT":  selected.QuotaReserve.ShortMinRemainingPct,
		"HIVE_CONTRIBUTOR_QUOTA_WEEKLY_MIN_REMAINING_PCT": selected.QuotaReserve.WeeklyMinRemainingPct,
		envBudgetKind:       budget.Kind,
		envBudgetMonthlyCap: budgetCapEnv(budget),
		envModelServerURL:   modelServer.URL,
		envModelServerKey:   modelServer.KeyEnv,
	} {
		if value == "" {
			env.unset(key)
		} else {
			env.set(key, value)
		}
	}
	// #28142: the saved auto-update choice reaches both launchers as the
	// variable the checkout's launcher already reads. Only a saved choice is
	// written: nil leaves the key out, so an operator's hand-set
	// HIVE_RELAY_AUTO_UPDATE keeps governing a relay whose choice was never
	// saved, while a saved choice (on or off) wins over it.
	switch {
	case selected.AutoUpdate == nil:
		env.unset(relayAutoUpdateEnv)
	case *selected.AutoUpdate:
		env.set(relayAutoUpdateEnv, "1")
	default:
		env.set(relayAutoUpdateEnv, "0")
	}
	if err := instance.writeFile(instance.EnvPath(), "contributor-*.env.tmp", env.render()); err != nil {
		return "", fmt.Errorf("write isolated launch settings: %w", err)
	}
	claudePath := filepath.Join(dir, "claude-config.json")
	claudeConfig, err := os.ReadFile(filepath.Join(s.dir, "claude-config.json"))
	if errors.Is(err, os.ErrNotExist) {
		if err := os.Remove(claudePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("remove stale isolated Claude configuration: %w", err)
		}
		return dir, nil
	}
	if err != nil {
		return "", fmt.Errorf("read source Claude configuration: %w", err)
	}
	if err := instance.writeFile(claudePath, "claude-config-*.json.tmp", claudeConfig); err != nil {
		return "", fmt.Errorf("write isolated Claude configuration: %w", err)
	}
	return dir, nil
}

// Path reports where profiles.yml lives, for messages that name what was
// written.
func (s *ProfileStore) Path() string { return filepath.Join(s.dir, profilesFileName) }

// EnvPath reports where the generated contributor.env projection lives.
func (s *ProfileStore) EnvPath() string { return filepath.Join(s.dir, contributorEnvFileName) }

// RelayPIDPath reports where a running contributor relay advertises its PID
// (or container identity) so `hivectl hives use` can ask it to reload.
func (s *ProfileStore) RelayPIDPath() string { return filepath.Join(s.dir, relayPIDFileName) }

// RelayPIDPaths lists every pid record in this profile's config dir: the default
// contributor-relay.pid first (the record a single unnamed relay has always
// written), then every per-instance contributor-relay.<instance>.pid in name
// order. One config dir can now hold several concurrent isolated relays
// (hivecommons/hive#24315), so callers that used to read the one record walk
// this whole set instead. The default path is listed even when it does not
// exist; readers skip os.ErrNotExist, and listing it first keeps the
// single-relay read path (and its stubs) unchanged.
func (s *ProfileStore) RelayPIDPaths() []string {
	paths := []string{s.RelayPIDPath()}
	matches, _ := filepath.Glob(filepath.Join(s.dir, "contributor-relay.*.pid"))
	sort.Strings(matches)
	for _, match := range matches {
		if match != s.RelayPIDPath() {
			paths = append(paths, match)
		}
	}
	return paths
}

// HubsSeenPath reports where the relay records the last time each hub
// authenticated or heartbeated successfully.
func (s *ProfileStore) HubsSeenPath() string { return filepath.Join(s.dir, hubsSeenFileName) }

// HubObservation is relay reachability plus per-contributor scope status.
// Old relays write a bare timestamp instead of this object.
type HubObservation struct {
	LastSeen      time.Time         `json:"last_seen"`
	Subscriptions map[string]string `json:"subscriptions,omitempty"`
}

func (s *ProfileStore) LoadHubObservations() (map[string]HubObservation, error) {
	data, err := os.ReadFile(s.HubsSeenPath())
	if errors.Is(err, os.ErrNotExist) {
		return map[string]HubObservation{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read hive last-seen file %s: %w", s.HubsSeenPath(), err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse hive last-seen file %s: %w", s.HubsSeenPath(), err)
	}
	seen := make(map[string]HubObservation, len(raw))
	for hub, value := range raw {
		var observation HubObservation
		var stamp string
		if err := json.Unmarshal(value, &stamp); err == nil {
			observation.LastSeen, err = time.Parse(time.RFC3339, stamp)
			if err != nil {
				return nil, fmt.Errorf("parse last-seen timestamp for %s in %s: %w", hub, s.HubsSeenPath(), err)
			}
		} else if err := json.Unmarshal(value, &observation); err != nil {
			return nil, fmt.Errorf("parse hive last-seen file %s: %w", s.HubsSeenPath(), err)
		}
		seen[hub] = observation
	}
	return seen, nil
}

// LoadHubsSeen reads both legacy timestamps and scope-aware observations.
func (s *ProfileStore) LoadHubsSeen() (map[string]time.Time, error) {
	observations, err := s.LoadHubObservations()
	if err != nil {
		return nil, err
	}
	seen := make(map[string]time.Time, len(observations))
	for hub, observation := range observations {
		seen[hub] = observation.LastSeen
	}
	return seen, nil
}

// Find returns the profile with the given name (case-insensitive, matching the
// uniqueness rule Validate enforces) and its index.
func (set *ProfileSet) Find(name string) (*Profile, int) {
	for i := range set.Profiles {
		if strings.EqualFold(set.Profiles[i].Name, name) {
			return &set.Profiles[i], i
		}
	}
	return nil, -1
}

// ActiveProfile returns the profile named by Active, or nil when the set is
// empty. A set with profiles but no Active resolves to the first one — the
// same hub the relay solicits from at activeHubIndex 0 — so "active" is never
// a lie about what a running relay is doing.
func (set *ProfileSet) ActiveProfile() *Profile {
	if len(set.Profiles) == 0 {
		return nil
	}
	if set.Active != "" {
		if p, _ := set.Find(set.Active); p != nil {
			return p
		}
	}
	return &set.Profiles[0]
}

// Ordered returns the profiles in projection order: the active one first, the
// rest in file order. This is the order WriteEnvProjection writes and the order
// `hivectl hives list` shows, so the list on screen matches the list the relay
// will walk.
func (set *ProfileSet) Ordered() []Profile {
	if len(set.Profiles) == 0 {
		return nil
	}
	active := set.ActiveProfile()
	out := make([]Profile, 0, len(set.Profiles))
	out = append(out, *active)
	for i := range set.Profiles {
		if strings.EqualFold(set.Profiles[i].Name, active.Name) {
			continue
		}
		out = append(out, set.Profiles[i])
	}
	return out
}

// Redacted returns a copy safe to print or serialize: the registration token is
// replaced by a fixed placeholder so `hives list -o json` never leaks it.
func (p Profile) Redacted() Profile {
	// Local consent and provenance are not portable profile exports.
	p.Selection = nil
	// Keys this hivectl does not know may be secrets a newer one added: never
	// print them.
	p.Unknown = nil
	if len(p.Relays) > 0 {
		relays := make([]Relay, len(p.Relays))
		for i, relay := range p.Relays {
			relay.Unknown = nil
			relays[i] = relay
		}
		p.Relays = relays
	}
	if p.RegistrationToken != "" {
		p.RegistrationToken = "(set)"
	}
	return p
}

// Validate enforces the invariants that make the projection safe to generate:
// every profile named and uniquely so, every hub a usable WebSocket/HTTP URL,
// and no field carrying a character that would break the comma-separated,
// shell-sourced env file the projection writes.
func (set *ProfileSet) Validate() error {
	if set.Version > ProfilesVersion {
		return fmt.Errorf("profiles file is version %d, but this hivectl understands up to version %d — upgrade hivectl rather than letting it rewrite a file it cannot fully read", set.Version, ProfilesVersion)
	}
	seen := map[string]string{}
	for i := range set.Profiles {
		p := &set.Profiles[i]
		if err := ValidateProfileName(p.Name); err != nil {
			return err
		}
		key := strings.ToLower(p.Name)
		if prev, dup := seen[key]; dup {
			return fmt.Errorf("duplicate hive profile name %q (already used by %q); names must be unique, case-insensitively", p.Name, prev)
		}
		seen[key] = p.Name
		if err := ValidateHubURL(p.Hub); err != nil {
			return fmt.Errorf("profile %q: %w", p.Name, err)
		}
		if err := p.Selection.Validate(); err != nil {
			return fmt.Errorf("profile %q: %w", p.Name, err)
		}
		if p.Selection != nil {
			if _, err := NormalizeHiveID(p.Hub); err != nil {
				return fmt.Errorf("profile %q: %w", p.Name, err)
			}
		}
		if err := validateEnvValue("registration_token", p.RegistrationToken); err != nil {
			return fmt.Errorf("profile %q: %w", p.Name, err)
		}
		for field, value := range map[string]string{"session": p.Session, "backend": p.Backend, "model": p.Model, "effort": p.Effort} {
			if value == "" {
				continue
			}
			if err := validateEnvValue(field, value); err != nil {
				return fmt.Errorf("profile %q: %w", p.Name, err)
			}
		}
		if err := p.QuotaReserve.Validate(); err != nil {
			return fmt.Errorf("profile %q: %w", p.Name, err)
		}
		if err := validateEnvValue("contributor_id", p.ContributorID); err != nil {
			return fmt.Errorf("profile %q: %w", p.Name, err)
		}
		if p.AuditLevel != "" {
			if err := ValidateAuditLevel(p.AuditLevel); err != nil {
				return fmt.Errorf("profile %q: %w", p.Name, err)
			}
		}
		if err := ValidateHiveShares(p.Shares); err != nil {
			return fmt.Errorf("profile %q: %w", p.Name, err)
		}
	}
	// Relay names share the profiles' namespace: both name a directory under
	// instances/, so a relay may not reuse a profile's or another relay's name.
	for _, p := range set.Profiles {
		for _, r := range p.Relays {
			if err := ValidateRelay(r); err != nil {
				return fmt.Errorf("profile %q: %w", p.Name, err)
			}
			key := strings.ToLower(r.Name)
			if prev, dup := seen[key]; dup {
				return fmt.Errorf("relay %q of profile %q reuses the instance name %q; relay and profile names must be unique, case-insensitively", r.Name, p.Name, prev)
			}
			seen[key] = r.Name
		}
	}
	presetIDs := map[string]bool{}
	for _, preset := range set.Presets {
		if err := ValidateProfileName(preset.ID); err != nil {
			return fmt.Errorf("preset: %w", err)
		}
		key := strings.ToLower(preset.ID)
		if presetIDs[key] {
			return fmt.Errorf("duplicate preset id %q", preset.ID)
		}
		presetIDs[key] = true
		if strings.TrimSpace(preset.Source) == "" || strings.TrimSpace(preset.ReviewedRevision) == "" {
			return fmt.Errorf("preset %q requires source and reviewed_revision", preset.ID)
		}
	}
	hubNames := map[string]bool{}
	hubIDs := map[string]string{}
	for _, hub := range set.Hubs {
		if err := validateHubEntry(hub); err != nil {
			return err
		}
		key := strings.ToLower(hub.Name)
		if hubNames[key] {
			return fmt.Errorf("duplicate hub name %q", hub.Name)
		}
		hubNames[key] = true
		id, _ := NormalizeHiveID(hub.URL)
		if prev, dup := hubIDs[id]; dup {
			return fmt.Errorf("hub %q duplicates the URL of hub %q (%s)", hub.Name, prev, id)
		}
		hubIDs[id] = hub.Name
	}
	if set.Active != "" {
		if p, _ := set.Find(set.Active); p == nil {
			return fmt.Errorf("active hive %q is not one of the configured profiles", set.Active)
		}
	}
	if err := ValidateCommonsStrategy(set.CommonsStrategy); err != nil {
		return err
	}
	return nil
}

func ValidateCommonsStrategy(strategy string) error {
	switch strings.ToLower(strings.TrimSpace(strategy)) {
	case "", CommonsStrategyRanked, CommonsStrategySpread, CommonsStrategyNeediest, CommonsStrategyShares:
		return nil
	default:
		return fmt.Errorf("commons strategy %q must be one of %s, %s, %s or %s", strategy, CommonsStrategyRanked, CommonsStrategySpread, CommonsStrategyNeediest, CommonsStrategyShares)
	}
}

func (set *ProfileSet) EffectiveCommonsStrategy() string {
	strategy := strings.ToLower(strings.TrimSpace(set.CommonsStrategy))
	if strategy == "" {
		return CommonsStrategyRanked
	}
	return strategy
}

// ValidateProfileName accepts the names that are safe to type, to match
// case-insensitively, and to embed in a shell-sourced file.
func ValidateProfileName(name string) error {
	if strings.TrimSpace(name) != name || name == "" {
		return fmt.Errorf("hive profile name %q must be non-empty and free of leading/trailing whitespace", name)
	}
	if len(name) > 64 {
		return fmt.Errorf("hive profile name %q is longer than 64 characters", name)
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '-', r == '_', r == '.':
		default:
			return fmt.Errorf("hive profile name %q may use only letters, digits, '-', '_' and '.'", name)
		}
	}
	return nil
}

// ValidateHubURL accepts the hub spellings the relay accepts, and rejects the
// ones the projection cannot represent.
//
// The comma check is not cosmetic: the projection joins hubs with commas and
// the relay splits on them, so a comma inside a single URL would silently
// become two hubs and misalign every pair after it.
func ValidateHubURL(hub string) error {
	if strings.TrimSpace(hub) != hub || hub == "" {
		return fmt.Errorf("hub URL %q must be non-empty and free of surrounding whitespace", hub)
	}
	if err := validateEnvValue("hub", hub); err != nil {
		return err
	}
	u, err := url.Parse(hub)
	if err != nil {
		return fmt.Errorf("hub URL %q is not a valid URL: %w", hub, err)
	}
	switch strings.ToLower(u.Scheme) {
	case "ws", "wss", "http", "https":
	default:
		return fmt.Errorf("hub URL %q must use ws://, wss://, http:// or https:// (got %q)", hub, u.Scheme)
	}
	if u.Host == "" {
		return fmt.Errorf("hub URL %q has no host", hub)
	}
	return nil
}

// validateEnvValue rejects values that cannot survive a round trip through the
// comma-separated, shell-sourced contributor.env projection.
func validateEnvValue(field, value string) error {
	if strings.ContainsRune(value, ',') {
		return fmt.Errorf("%s may not contain a comma — the generated contributor.env separates hubs, tokens and ids with commas", field)
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%s may not contain control characters", field)
		}
		switch r {
		case ' ', '\t', '"', '\'', '$', '`', '\\', '\n', '\r':
			return fmt.Errorf("%s may not contain %q — the generated contributor.env is sourced by a shell", field, string(r))
		}
	}
	return nil
}

// ProfileNameFromHub derives a default profile name from a hub URL: the first
// label of its host, which is the part that actually distinguishes one hive
// from another ("acme" out of wss://acme.hive.hivecommons.dev/contribute).
//
// The result is a SUGGESTION. Callers that may produce several names from one
// list must pass them through uniqueProfileName, because two hives under
// different domains can share a first label.
func ProfileNameFromHub(hub string) string {
	u, err := url.Parse(hub)
	host := ""
	if err == nil {
		host = u.Hostname()
	}
	if host == "" {
		host = hub
	}
	host = strings.ToLower(host)
	if label, _, ok := strings.Cut(host, "."); ok && label != "" {
		host = label
	}
	cleaned := make([]rune, 0, len(host))
	for _, r := range host {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
			cleaned = append(cleaned, r)
		default:
			cleaned = append(cleaned, '-')
		}
	}
	name := strings.Trim(string(cleaned), "-")
	if name == "" {
		return "hive"
	}
	if len(name) > 64 {
		name = name[:64]
	}
	return name
}

// uniqueProfileName appends a numeric suffix until the name is unused.
func uniqueProfileName(base string, taken map[string]struct{}) string {
	candidate := base
	for n := 2; ; n++ {
		if _, clash := taken[strings.ToLower(candidate)]; !clash {
			taken[strings.ToLower(candidate)] = struct{}{}
			return candidate
		}
		candidate = fmt.Sprintf("%s-%d", base, n)
	}
}

// Load reads profiles.yml. A missing file yields (nil, nil) so callers can
// decide between migrating and reporting ErrNoProfiles; an unreadable or
// invalid one is an error, never an empty set — the file holds tokens the hub
// will never reprint, and silently treating a corrupt file as "no hives" would
// invite the next Save to overwrite it with nothing.
func (s *ProfileStore) Load() (*ProfileSet, error) {
	data, err := os.ReadFile(s.Path())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read hive profiles %s: %w", s.Path(), err)
	}
	var set ProfileSet
	if err := yaml.Unmarshal(data, &set); err != nil {
		return nil, fmt.Errorf("hive profiles %s is not valid YAML: %w", s.Path(), err)
	}
	if err := set.Validate(); err != nil {
		return nil, fmt.Errorf("hive profiles %s: %w", s.Path(), err)
	}
	set.revision = profilesRevision(data)
	return &set, nil
}

// Save validates and writes profiles.yml with owner-only permissions, through
// a same-directory temp file and a rename so a crash mid-write cannot leave a
// half-written set of credentials and so the file is 0600 from its first byte.
func (s *ProfileStore) Save(set *ProfileSet) error {
	if set == nil {
		return errors.New("refusing to write a nil hive profile set")
	}
	if set.Version == 0 {
		set.Version = ProfilesVersion
	}
	if err := set.Validate(); err != nil {
		return err
	}
	data, err := yaml.Marshal(set)
	if err != nil {
		return fmt.Errorf("encode hive profiles: %w", err)
	}
	header := "# Named hive profiles for the Hive contributor relay (hivectl hives).\n" +
		"# Holds live registration tokens — keep this file mode 0600.\n" +
		"# contributor.env in this directory is GENERATED from this file.\n"
	content := append([]byte(header), data...)
	if err := s.writeFile(s.Path(), "profiles-*.yml.tmp", content); err != nil {
		return err
	}
	set.revision = profilesRevision(content)
	return nil
}

// LoadForReview reads profiles or legacy configuration without writing either
// file. Consent-gated onboarding must not migrate credentials before approval.
func (s *ProfileStore) LoadForReview() (*ProfileSet, error) {
	set, err := s.Load()
	if err != nil || set != nil {
		return set, err
	}
	return s.migrateFromEnv()
}

// LoadOrMigrate returns the profile set, migrating a legacy positional
// contributor.env the first time it is called on a machine that has one.
//
// Migration does NOT rewrite contributor.env. A contributor who merely RUNS a
// `hivectl hives` command must end up with a profiles.yml and a byte-identical
// relay configuration; the projection is written only when a command actually
// changes which hives exist or which one is active.
//
// migrated reports whether a legacy file was converted, so the caller can say
// so once instead of on every subsequent run.
func (s *ProfileStore) LoadOrMigrate() (set *ProfileSet, migrated bool, err error) {
	existing, err := s.Load()
	if err != nil {
		return nil, false, err
	}
	if existing != nil {
		return existing, false, nil
	}
	converted, err := s.migrateFromEnv()
	if err != nil {
		return nil, false, err
	}
	if converted == nil {
		return nil, false, ErrNoProfiles
	}
	if err := s.Save(converted); err != nil {
		return nil, false, err
	}
	return converted, true, nil
}

// migrateFromEnv builds a profile set from the legacy positional
// contributor.env, or returns nil when there is no such file to convert.
func (s *ProfileStore) migrateFromEnv() (*ProfileSet, error) {
	env, err := readEnvFile(s.EnvPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	hubs := splitList(env.value("HIVE_HUB"))
	tokens := splitList(env.value("HIVE_REGISTRATION_TOKEN"))
	ids := splitList(env.value("CONTRIBUTOR_ID"))
	if len(hubs) == 0 {
		return nil, nil
	}
	if len(tokens) != len(hubs) {
		// The exact misalignment the relay refuses to start on. Migrating it
		// would have to guess which token belongs to which hub, and guessing
		// wrong points a live credential at the wrong hive.
		return nil, fmt.Errorf(
			"%s lists %d hub(s) but %d registration token(s) — the positional lists are misaligned, so they cannot be migrated without guessing which token belongs to which hub; fix the file (one token per hub, same order) or re-run 'just contribute-setup' for the hive whose credential is missing, then try again",
			s.EnvPath(), len(hubs), len(tokens))
	}
	if len(ids) != 0 && len(ids) != len(hubs) {
		return nil, fmt.Errorf(
			"%s lists %d hub(s) but %d contributor id(s) — the positional lists are misaligned; fix the file (one id per hub, same order) or remove the CONTRIBUTOR_ID line, then try again",
			s.EnvPath(), len(hubs), len(ids))
	}
	addedAt := time.Time{}
	if info, statErr := os.Stat(s.EnvPath()); statErr == nil {
		// The env file's mtime is the closest thing to "when this contributor
		// registered" that survives on disk. Better than stamping every
		// migrated hive with the moment of migration.
		addedAt = info.ModTime().UTC().Truncate(time.Second)
	}
	session := env.value("HIVE_SESSION")
	taken := map[string]struct{}{}
	set := &ProfileSet{Version: ProfilesVersion}
	for i, hub := range hubs {
		if err := ValidateHubURL(hub); err != nil {
			return nil, fmt.Errorf("%s: %w", s.EnvPath(), err)
		}
		p := Profile{
			Name:              uniqueProfileName(ProfileNameFromHub(hub), taken),
			Hub:               hub,
			RegistrationToken: tokens[i],
			Session:           session,
			AddedAt:           addedAt,
		}
		if i < len(ids) {
			p.ContributorID = ids[i]
		}
		set.Profiles = append(set.Profiles, p)
	}
	// The relay starts at activeHubIndex 0, so the first hub in the legacy
	// list is the one it currently solicits from. Preserving that as the
	// active profile is what makes migration a no-op for a running relay.
	set.Active = set.Profiles[0].Name
	if err := set.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", s.EnvPath(), err)
	}
	return set, nil
}

// WriteEnvProjection regenerates contributor.env from the profile set.
//
// The three managed keys are replaced in place, preserving their position and
// every other line in the file — HIVE_LITELLM_ENDPOINT, CONTRIBUTOR_USERNAME,
// AGENT_BACKEND and any key a future setup adds are carried across rather than
// dropped, the same contract `just contribute-move` offers. The previous file
// is kept at contributor.env.bak, matching what contribute-setup does, because
// the values being replaced are credentials the hub will never reprint.
//
// An empty set truncates the three lists rather than deleting the file: a relay
// pointed at an empty HIVE_HUB fails loudly at startup, where a missing file
// would silently fall back to the public hub default.
func (s *ProfileStore) WriteEnvProjection(set *ProfileSet) error {
	if set == nil {
		return errors.New("refusing to project a nil hive profile set")
	}
	if err := set.Validate(); err != nil {
		return err
	}
	ordered := set.Ordered()
	hubs := make([]string, 0, len(ordered))
	tokens := make([]string, 0, len(ordered))
	ids := make([]string, 0, len(ordered))
	disabled := make([]string, 0, len(ordered))
	for _, p := range ordered {
		hubs = append(hubs, p.Hub)
		tokens = append(tokens, p.RegistrationToken)
		ids = append(ids, p.ContributorID)
		disabled = append(disabled, fmt.Sprint(p.Disabled))
	}

	env, err := readEnvFile(s.EnvPath())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if env == nil {
		env = &envFile{}
	}
	env.set("HIVE_REGISTRATION_TOKEN", strings.Join(tokens, ","))
	env.set("HIVE_HUB", strings.Join(hubs, ","))
	env.set("CONTRIBUTOR_ID", strings.Join(ids, ","))
	// Keep the credential lists intact and aligned, even when every hive is disabled.
	env.set("HIVE_HUB_DISABLED", strings.Join(disabled, ","))
	// The session label is per-profile from here on; project the active one so
	// a single-session contributor keeps the behaviour they had.
	if active := set.ActiveProfile(); active != nil && active.Session != "" {
		env.set("HIVE_SESSION", active.Session)
	} else {
		env.unset("HIVE_SESSION")
	}
	env.set("HIVE_COMMONS_STRATEGY", set.EffectiveCommonsStrategy())
	projectAuditLevels(env, ordered)
	projectHiveShares(env, ordered)
	scopes, err := set.RepositoryScopes()
	if err != nil {
		return err
	}
	// Semicolons separate repositories, so quote this value for shell sourcing.
	// Canonical IDs cannot contain quotes or shell expansions.
	env.set("HIVE_REPO_SCOPE", "'"+strings.Join(scopes, ",")+"'")
	env.set("HIVE_REPO_SCOPE_VERSION", fmt.Sprint(set.RepoScopeVersion))

	if _, statErr := os.Stat(s.EnvPath()); statErr == nil {
		if err := s.backupEnv(); err != nil {
			return err
		}
	}
	return s.writeFile(s.EnvPath(), "contributor-*.env.tmp", env.render())
}

func (s *ProfileStore) backupEnv() error {
	data, err := os.ReadFile(s.EnvPath())
	if err != nil {
		return fmt.Errorf("read %s before regenerating it: %w", s.EnvPath(), err)
	}
	return s.writeFile(s.EnvPath()+".bak", "contributor-*.env.bak.tmp", data)
}

func (s *ProfileStore) writeFile(path, pattern string, data []byte) error {
	if err := os.MkdirAll(s.dir, profilesDirMode); err != nil {
		return fmt.Errorf("create hive config dir %s: %w", s.dir, err)
	}
	tmp, err := os.CreateTemp(s.dir, pattern)
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	tmpName := tmp.Name()
	// CreateTemp already opens 0600; Chmod pins it against a future change to
	// that default, so the credential never exists on disk world-readable.
	if err := tmp.Chmod(profilesFileMode); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("restrict permissions on %s: %w", path, err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// envFile is a line-preserving view of a KEY=VALUE file. Comments, blank lines,
// unknown keys and their original order all survive a read/modify/write cycle;
// only the keys the projection owns are rewritten.
type envFile struct {
	lines []string
}

func readEnvFile(path string) (*envFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	text := strings.TrimSuffix(string(data), "\n")
	if text == "" {
		return &envFile{}, nil
	}
	return &envFile{lines: strings.Split(text, "\n")}, nil
}

func (f *envFile) value(key string) string {
	prefix := key + "="
	for _, line := range f.lines {
		if strings.HasPrefix(strings.TrimSpace(line), prefix) {
			return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), prefix))
		}
	}
	return ""
}

// set replaces the first assignment of key, or appends one when the key is
// absent. Later duplicate assignments of the same key are dropped: a shell
// sourcing the file would let the last one win, so leaving a stale duplicate
// behind would mean the projection had no effect.
func (f *envFile) set(key, value string) {
	prefix := key + "="
	replaced := false
	out := make([]string, 0, len(f.lines)+1)
	for _, line := range f.lines {
		if strings.HasPrefix(strings.TrimSpace(line), prefix) {
			if replaced {
				continue
			}
			out = append(out, prefix+value)
			replaced = true
			continue
		}
		out = append(out, line)
	}
	if !replaced {
		out = append(out, prefix+value)
	}
	f.lines = out
}

func (f *envFile) unset(key string) {
	prefix := key + "="
	out := make([]string, 0, len(f.lines))
	for _, line := range f.lines {
		if strings.HasPrefix(strings.TrimSpace(line), prefix) {
			continue
		}
		out = append(out, line)
	}
	f.lines = out
}

func (f *envFile) render() []byte {
	if len(f.lines) == 0 {
		return nil
	}
	return []byte(strings.Join(f.lines, "\n") + "\n")
}

func splitList(value string) []string {
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// HubHTTPBase converts a contributor hub WebSocket URL into the HTTP base its
// REST endpoints live under, the same transformation `just contribute-setup`
// does in shell: wss->https, ws->http, and drop the trailing /contribute path.
func HubHTTPBase(hub string) (string, error) {
	if err := ValidateHubURL(hub); err != nil {
		return "", err
	}
	u, err := url.Parse(hub)
	if err != nil {
		return "", fmt.Errorf("hub URL %q is not a valid URL: %w", hub, err)
	}
	switch strings.ToLower(u.Scheme) {
	case "wss":
		u.Scheme = "https"
	case "ws":
		u.Scheme = "http"
	}
	u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/contribute")
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/"), nil
}
