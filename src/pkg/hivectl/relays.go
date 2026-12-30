package hivectl

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Relays (#24315).
//
// A relay is a named extra contributor relay on a hive the contributor has
// already registered with. It carries only what makes it different from its
// siblings — backend, model, effort and quota reserve — and borrows the hive's
// registration token and repository selection, so adding a second relay never
// registers again. Its name is an instance name: `just contribute-hive-instance
// <name>` projects it into instances/<lowercased name>, so relay names share
// one case-insensitive namespace with profile names (Validate).

// Relay is one named relay of a hive profile.
type Relay struct {
	Name    string `yaml:"name" json:"name"`
	Backend string `yaml:"backend" json:"backend"`
	Model   string `yaml:"model" json:"model"`
	// Effort is AGENT_REASONING_EFFORT; empty runs the backend's default.
	Effort       string       `yaml:"effort,omitempty" json:"effort,omitempty"`
	QuotaReserve QuotaReserve `yaml:"quota_reserve,omitempty" json:"quota_reserve,omitzero"`
	// Budget is what the relay's work costs the contributor (#25051 H20).
	Budget RelayBudget `yaml:"budget,omitempty" json:"budget,omitzero"`
	// ModelServer is a model server on the contributor's own machine or
	// network the relay uses instead of the provider (#25051 H19).
	ModelServer ModelServer `yaml:"model_server,omitempty" json:"model_server,omitzero"`
	// AutoUpdate is the launcher's image auto-update choice (#28142): true
	// keeps the relay's contributor image current, false pins it, and nil
	// keeps whatever the launching environment sets (HIVE_RELAY_AUTO_UPDATE),
	// the behaviour before the choice could be saved. A set choice replaces
	// the hive's own; nil does not inherit it — the launching environment's
	// variable governs, as it does for a relay with no hive-level choice.
	AutoUpdate *bool `yaml:"auto_update,omitempty" json:"auto_update,omitempty"`
	// Unknown keeps keys this hivectl does not recognise, so a save never drops
	// a field a newer hivectl added within the same schema version
	// (docs/contributor-relay.md#profilesyml-schema-policy).
	Unknown map[string]yaml.Node `yaml:",inline" json:"-"`
}

// ErrRelayNotFound reports that no relay carries the requested name.
var ErrRelayNotFound = errors.New("no such relay")

// ErrInstanceNameTaken reports that a profile or relay already uses the name.
var ErrInstanceNameTaken = errors.New("instance name already in use")

// ReasoningEfforts are the AGENT_REASONING_EFFORT levels a relay may record:
// the hub's effort ladder (config.ReasoningEffortLadder) plus muse's "ultra".
// pkg/hivectl does not import pkg/config, so the list is mirrored here.
var ReasoningEfforts = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"}

const checkedBackendsFileName = "checked-backends"

// InstanceName is the directory, container and tmux identity of a profile or
// relay name: names are unique case-insensitively, so every spelling of one
// name addresses one instance.
func InstanceName(name string) string { return strings.ToLower(name) }

// ValidateRelayName applies the profile name rules plus the instance
// directory rule: "." and ".." cannot name a directory under instances/.
func ValidateRelayName(name string) error {
	if err := ValidateProfileName(name); err != nil {
		return fmt.Errorf("relay %s", strings.TrimPrefix(err.Error(), "hive profile "))
	}
	if name == "." || name == ".." {
		return fmt.Errorf("relay name %q cannot be used as an instance directory", name)
	}
	return nil
}

// ValidateReasoningEffort accepts an empty effort (backend default) or one of
// ReasoningEfforts.
func ValidateReasoningEffort(effort string) error {
	if effort == "" {
		return nil
	}
	for _, level := range ReasoningEfforts {
		if effort == level {
			return nil
		}
	}
	return fmt.Errorf("effort %q must be one of %s, or empty for the backend's default", effort, strings.Join(ReasoningEfforts, ", "))
}

// BackendPicksModel reports whether backend picks its own model and takes
// none, so a relay may be saved without one.
func BackendPicksModel(backend string) bool { return backend == "bob" }

// ValidateRelay checks one relay on its own; Validate adds the uniqueness
// rule across the whole set.
func ValidateRelay(r Relay) error {
	if err := ValidateRelayName(r.Name); err != nil {
		return err
	}
	if r.Backend == "" {
		return fmt.Errorf("relay %q needs a backend", r.Name)
	}
	if r.Model == "" && !BackendPicksModel(r.Backend) {
		return fmt.Errorf("relay %q needs a model", r.Name)
	}
	for field, value := range map[string]string{"backend": r.Backend, "model": r.Model} {
		if err := validateEnvValue(field, value); err != nil {
			return fmt.Errorf("relay %q: %w", r.Name, err)
		}
	}
	if err := ValidateReasoningEffort(r.Effort); err != nil {
		return fmt.Errorf("relay %q: %w", r.Name, err)
	}
	if err := r.QuotaReserve.Validate(); err != nil {
		return fmt.Errorf("relay %q: %w", r.Name, err)
	}
	if err := r.Budget.Validate(); err != nil {
		return fmt.Errorf("relay %q: %w", r.Name, err)
	}
	if err := r.ModelServer.Validate(nil); err != nil {
		return fmt.Errorf("relay %q: %w", r.Name, err)
	}
	return nil
}

// FindRelay returns the relay with the given name (case-insensitive) and the
// profile it belongs to, or (nil, nil).
func (set *ProfileSet) FindRelay(name string) (*Profile, *Relay) {
	for i := range set.Profiles {
		p := &set.Profiles[i]
		for j := range p.Relays {
			if strings.EqualFold(p.Relays[j].Name, name) {
				return p, &p.Relays[j]
			}
		}
	}
	return nil, nil
}

// instanceNameClash describes the profile or relay already using name, or "".
func (set *ProfileSet) instanceNameClash(name string) string {
	if p, _ := set.Find(name); p != nil {
		return fmt.Sprintf("hive %q", p.Name)
	}
	if p, r := set.FindRelay(name); r != nil {
		return fmt.Sprintf("relay %q of hive %q", r.Name, p.Name)
	}
	return ""
}

// AddRelay appends a relay to the named hive.
func (set *ProfileSet) AddRelay(hive string, relay Relay) error {
	if err := ValidateRelay(relay); err != nil {
		return err
	}
	target, _ := set.Find(hive)
	if target == nil {
		return fmt.Errorf("%w: %q", ErrProfileNotFound, hive)
	}
	if clash := set.instanceNameClash(relay.Name); clash != "" {
		return fmt.Errorf("%w: %q is %s", ErrInstanceNameTaken, relay.Name, clash)
	}
	target.Relays = append(target.Relays, relay)
	return nil
}

// UpdateRelay replaces a relay's settings while preserving its name and instance directory.
func (set *ProfileSet) UpdateRelay(name string, next Relay) (Relay, error) {
	_, relay := set.FindRelay(name)
	if relay == nil {
		return Relay{}, fmt.Errorf("%w: %q", ErrRelayNotFound, name)
	}
	next.Name = relay.Name
	// Unknown carries over: a field a newer hivectl added is not ours to drop.
	next.Unknown = relay.Unknown
	if err := ValidateRelay(next); err != nil {
		return Relay{}, err
	}
	*relay = next
	return next, nil
}

// RemoveRelay drops a relay and returns it with the name of its hive.
func (set *ProfileSet) RemoveRelay(name string) (Relay, string, error) {
	profile, relay := set.FindRelay(name)
	if relay == nil {
		return Relay{}, "", fmt.Errorf("%w: %q", ErrRelayNotFound, name)
	}
	removed := *relay
	kept := profile.Relays[:0]
	for _, r := range profile.Relays {
		if !strings.EqualFold(r.Name, name) {
			kept = append(kept, r)
		}
	}
	profile.Relays = kept
	if len(profile.Relays) == 0 {
		profile.Relays = nil
	}
	return removed, profile.Name, nil
}

// InstanceDir is where a profile or relay named name is projected.
func (s *ProfileStore) InstanceDir(name string) string {
	return filepath.Join(s.dir, "instances", InstanceName(name))
}

// InstanceStore is the store over a profile's or relay's instance directory:
// its PID record, status and logs.
func (s *ProfileStore) InstanceStore(name string) *ProfileStore {
	return NewProfileStore(s.InstanceDir(name))
}

// ForgetInstanceCredentials deletes the credential copies a projection left
// in a removed relay's instance directory. Logs and audit files stay.
func (s *ProfileStore) ForgetInstanceCredentials(name string) error {
	instance := s.InstanceStore(name)
	for _, path := range []string{
		instance.Path(), instance.EnvPath(), instance.EnvPath() + ".bak",
		filepath.Join(instance.dir, "gh-auth.env"),
		filepath.Join(instance.dir, "contributor-gh-token.cache"),
		instance.githubHostsPath(),
	} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", path, err)
		}
	}
	_ = os.Remove(instance.GitHubSignInDir())
	return nil
}

// CheckedBackends lists the backends this machine has passed the
// contribute-check preflight for: the one contribute-setup configured
// (AGENT_BACKEND in contributor.env) and every name `just contribute-check`
// recorded in checked-backends. Order is first seen; duplicates are dropped.
func (s *ProfileStore) CheckedBackends() ([]string, error) {
	var out []string
	seen := map[string]bool{}
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] || validateEnvValue("backend", name) != nil {
			return
		}
		seen[name] = true
		out = append(out, name)
	}
	env, err := readEnvFile(s.EnvPath())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if env != nil {
		add(env.value("AGENT_BACKEND"))
	}
	f, err := os.Open(filepath.Join(s.dir, checkedBackendsFileName))
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read checked backends: %w", err)
	}
	defer func() { _ = f.Close() }()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		add(scanner.Text())
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read checked backends: %w", err)
	}
	return out, nil
}

// RequireCheckedBackend refuses a backend that hasn't passed local preflight.
// A nil reader means local preflight information isn't available.
func RequireCheckedBackend(readChecked func() ([]string, error), backend string) error {
	if readChecked == nil {
		return nil
	}
	checked, err := readChecked()
	if err != nil {
		return err
	}
	if slices.Contains(checked, backend) {
		return nil
	}
	detail := ""
	if len(checked) > 0 {
		detail = " (checked: " + strings.Join(checked, ", ") + ")"
	}
	return fmt.Errorf("backend %q has not passed the preflight on this machine%s; run 'just contribute-check %s' first", backend, detail, backend)
}

// CheckRelayAdmission returns an error if the hive refuses the relay.
// A failed probe is advisory: launch will check again. A successful probe
// can also return a note, for example when a contributor exception applies.
func CheckRelayAdmission(ctx context.Context, profile *Profile, relay Relay, probe func(context.Context, string, string, string, string, string) (AdmissionCheck, error)) (string, error) {
	if probe == nil {
		return "", nil
	}
	check, err := probe(ctx, profile.Hub, profile.RegistrationToken, relay.Backend, relay.Model, relay.Effort)
	if err != nil {
		return fmt.Sprintf("could not check %s's model rules (%v); the relay checks again at launch", profile.Name, err), nil
	}
	if !check.Allowed {
		return "", fmt.Errorf("hive %q would refuse relay %q: %s", profile.Name, relay.Name, check.Refusal())
	}
	if note := strings.TrimSpace(check.Note); note != "" {
		return profile.Name + ": " + note, nil
	}
	return "", nil
}

// AdmissionCheck is a hive's answer to GET /api/contribute/check: whether it
// would admit a relay with this backend, model and effort, and its published
// model allow-list and effort floor.
type AdmissionCheck struct {
	Allowed                   bool     `json:"allowed"`
	Reason                    string   `json:"reason,omitempty"`
	Note                      string   `json:"note,omitempty"`
	AcceptedModels            []string `json:"accepted_models,omitempty"`
	AcceptedModelsArePatterns bool     `json:"accepted_models_are_patterns,omitempty"`
	ModelRequestURL           string   `json:"model_request_url,omitempty"`
	MinReasoningEffort        string   `json:"min_reasoning_effort,omitempty"`
}

// Refusal renders a refused check as one message naming the hive's rules.
func (c AdmissionCheck) Refusal() string {
	msg := strings.TrimSpace(c.Reason)
	if msg == "" {
		msg = "the hive refuses this model or effort"
	}
	if len(c.AcceptedModels) > 0 {
		label := "accepted models"
		if c.AcceptedModelsArePatterns {
			label = "accepted model patterns"
		}
		msg += "; " + label + ": " + strings.Join(c.AcceptedModels, ", ")
	}
	if c.MinReasoningEffort != "" {
		msg += "; minimum effort: " + c.MinReasoningEffort
	}
	return msg
}

// CheckAdmission previews a hive's model and effort gates before a relay is
// saved or launched — the same endpoint `contributor-relay.js
// --check-admission` asks. The registration token lets the contributor's own
// model exception apply. The handshake still enforces; this only warns early.
func CheckAdmission(ctx context.Context, hub, token, backend, model, effort string, timeout time.Duration) (AdmissionCheck, error) {
	base, err := HubHTTPBase(hub)
	if err != nil {
		return AdmissionCheck{}, err
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	query := url.Values{"backend": {backend}, "model": {model}, "effort": {effort}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/contribute/check?"+query.Encode(), nil)
	if err != nil {
		return AdmissionCheck{}, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return AdmissionCheck{}, fmt.Errorf("ask %s for its model rules: %w", base, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return AdmissionCheck{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return AdmissionCheck{}, fmt.Errorf("%s answered its model check with HTTP %d", base, resp.StatusCode)
	}
	var check AdmissionCheck
	if err := json.Unmarshal(body, &check); err != nil {
		return AdmissionCheck{}, fmt.Errorf("%s returned a non-JSON model check: %s", base, truncateForMessage(string(body)))
	}
	return check, nil
}
