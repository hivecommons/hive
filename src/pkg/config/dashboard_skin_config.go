package config

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
	dashboardtheme "github.com/hivecommons/hive/pkg/dashboard/theme"
)

// dashboard.skin, dashboard.skins and dashboard.onboarding (RFC #22969,
// ADR-0102). dashboard.theme stays as a back-compat alias: an empty
// dashboard.skin keeps deriving the default skin from the theme selection
// exactly as before the skin keys existed, and a dashboard.skin that names a
// built-in skin (hive/<id>) or the operator palette (local/overrides) is
// folded into the theme selection so /api/theme.css, /api/config/dashboard/
// theme and the Appearance tab keep describing the same look.

// Reserved skin id prefixes. hive/ is the built-in owner, local/ names the
// operator palette a theme_overrides selection already builds, and me/ is
// reserved for the hub-account pick (RFC #22969 phase 7).
const (
	skinBuiltinOwner = "hive"
	skinLocalOwner   = "local"
	skinMeOwner      = "me"
	// DashboardSkinOverridesRef names the operator palette a theme_overrides
	// selection builds: the default skin when the owner customised the theme.
	DashboardSkinOverridesRef = "local/overrides"
	skinBuiltinVersion        = "1.0.0"
)

// skinRefPattern matches an installed skin reference: <owner>/<slug> with an
// optional @semver pin. Built-in refs (hive/<id>) match too and are checked
// against the embedded catalog separately.
var skinRefPattern = regexp.MustCompile(`^[a-z0-9-]{1,39}/[a-z0-9-]{2,48}(@[0-9A-Za-z.-]+)?$`)

// Dashboard skin sources (dashboard.skins.allowed_sources).
const (
	SkinSourceBuiltin     = "built-in"
	SkinSourceInstalled   = "installed"
	SkinSourceMarketplace = "marketplace"
)

// Dashboard skin tiers (dashboard.skins.min_tier).
const (
	SkinTierCommunity = "community"
	SkinTierCurated   = "curated"
	SkinTierFeatured  = "featured"
	SkinTierBuiltin   = "built-in"
)

// Dashboard skin release channels (dashboard.skins.channel).
const (
	SkinChannelStable    = "stable"
	SkinChannelCandidate = "candidate"
	SkinChannelEdge      = "edge"
)

// Dashboard skin auto-update scopes (dashboard.skins.auto_update).
const (
	SkinAutoUpdateNone  = "none"
	SkinAutoUpdatePatch = "patch"
	SkinAutoUpdateMinor = "minor"
)

// Dashboard PWA display modes (dashboard.pwa_display, RFC #22969 S-19).
const (
	PWADisplayBrowser    = "browser"
	PWADisplayStandalone = "standalone"
)

// Onboarding steps the getting-started gate may require (dashboard.onboarding
// .required_steps); the ids are the welcome checklist steps in
// static-src/js/welcome.js.
const (
	OnboardingStepGitHubApp = "github-app"
	// OnboardingStepMethods covers the first-time skin's second condition:
	// every available agent has a concrete method (backend) AND a concrete
	// model. It is one step on purpose — "pick methods and models for the
	// agents" is the owner's condition, and splitting it would make the gate
	// wait twice for one sitting.
	OnboardingStepMethods = "methods"
	OnboardingStepLogins  = "logins"
)

// defaultOnboardingRequiredSteps is dashboard.onboarding.required_steps when
// the operator leaves it unset: the first-time skin's three conditions (forge
// app, agent methods/models, one AI-provider login).
var defaultOnboardingRequiredSteps = []string{OnboardingStepGitHubApp, OnboardingStepMethods, OnboardingStepLogins}

// onboardingSteps lists every step dashboard.onboarding.required_steps may
// name.
var onboardingSteps = []string{
	"github-app", "logins", "methods", "models", "repos", "cadences", "add-agent", "acmm",
}

// MaxDashboardSkins bounds how many skin documents one hive stores. Saved
// skins are small (text and tokens); the cap keeps hive.yaml readable and
// every config write bounded.
const MaxDashboardSkins = 64

// MaxDashboardSkinsTotalBytes bounds the whole saved collection, so the
// per-document 1 MiB limit cannot multiply into a 64 MiB hive.yaml.
const MaxDashboardSkinsTotalBytes = 2 << 20

// skinDeviceKeys are the per-device selection keys the dashboard may write.
// They match skin.FormFactorLayouts minus base, which means "every screen".
var skinDeviceKeys = []string{"phone", "tablet", "desktop", "wide", "tv"}

// DashboardSkinsConfig is dashboard.skins (RFC #22969, issues #22993 and
// #23000-#23003): the skin policy an owner sets for the hive — viewer
// choice, allowed sources, tiers, channel and auto-update — plus the look
// layer's saved skin documents and the hive, per-person and per-device
// selections. Every policy field resolves through an ...OrDefault accessor
// so a partially-specified block keeps the documented defaults. The zero
// value changes nothing: no documents, no selection, today's look.
//
// Selection is never a style string. It names a validated document; the
// spoke always re-renders CSS from the document server side, so a stored
// choice cannot smuggle CSS into a browser.
type DashboardSkinsConfig struct {
	// ViewerChoice lets each viewer pick their own skin (per device); false
	// locks everyone to the hive default. Default true.
	ViewerChoice *bool `yaml:"viewer_choice,omitempty" json:"viewer_choice,omitempty"`
	// AllowedSources lists where a viewer may pick a skin from. Default: all
	// three sources.
	AllowedSources []string `yaml:"allowed_sources,omitempty" json:"allowed_sources,omitempty"`
	// MinTier is the lowest catalogue tier a viewer may apply. Default
	// community.
	MinTier string `yaml:"min_tier,omitempty" json:"min_tier,omitempty"`
	// LockLayout hides the layout grips so viewers cannot reorder sections.
	// Default false.
	LockLayout bool `yaml:"lock_layout,omitempty" json:"lock_layout,omitempty"`
	// Channel is the release channel installed skins update from. Default
	// stable.
	Channel string `yaml:"channel,omitempty" json:"channel,omitempty"`
	// AutoUpdate is how far an installed skin may update itself: none, patch
	// or minor. Default none until the marketplace update path ships.
	AutoUpdate string `yaml:"auto_update,omitempty" json:"auto_update,omitempty"`
	// ReportUsage counts anonymous skin usage for the Skin Coach and the
	// catalogue ranking. Default true.
	ReportUsage *bool `yaml:"report_usage,omitempty" json:"report_usage,omitempty"`
	// MarketplaceURL overrides the hub origin the catalogue is fetched from;
	// empty uses hub.url. Optional http(s) URL.
	MarketplaceURL string `yaml:"marketplace_url,omitempty" json:"marketplace_url,omitempty"`
	// Selection is the hive-wide look layer selection: the id of a saved
	// skin document (or a built-in) every viewer falls back to when they
	// have no personal or device choice. Empty defers to the owner's default
	// skin (dashboard.skin, else the theme keys).
	Selection string `yaml:"selection,omitempty" json:"selection,omitempty"`
	// ByUser maps an identity key (the X-Hive-User value, or "local") to a
	// skin id. It is the per-person choice and wins over ByDevice.
	ByUser map[string]string `yaml:"by_user,omitempty" json:"by_user,omitempty"`
	// ByDevice maps a form factor to a skin id for people who have no
	// personal choice. It is the per-device fallback.
	ByDevice map[string]string `yaml:"by_device,omitempty" json:"by_device,omitempty"`
	// Documents are the saved skin documents. Each is validated by the skin
	// package on load and on every save.
	Documents []skin.Skin `yaml:"documents,omitempty" json:"documents,omitempty"`
}

// DashboardOnboardingConfig is dashboard.onboarding: the getting-started
// gate policy (RFC #22969 phase 5). The gate itself is presentation only; it
// never changes permissions.
type DashboardOnboardingConfig struct {
	// Gate shows only setup until the required steps are done; false turns
	// the gate off. Default on.
	Gate *bool `yaml:"gate,omitempty" json:"gate,omitempty"`
	// RequiredSteps lists the welcome steps that must be done before the
	// full dashboard shows. Default: github-app, methods and logins.
	RequiredSteps []string `yaml:"required_steps,omitempty" json:"required_steps,omitempty"`
	// ReclaimDeadline is the RFC3339 instant after which a hub-provisioned
	// hive in its first-run window is reclaimed. It is set by the provisioner
	// (or the hub), never by the browser; the spoke only renders it. Empty
	// means this hive is not on a reclaim clock and no countdown shows. The
	// authoritative fallback is HIVE_PROVISIONED_AT + the 24h first-run TTL
	// (see FirstTimeReclaimDeadline).
	ReclaimDeadline string `yaml:"reclaim_deadline,omitempty" json:"reclaim_deadline,omitempty"`
}

// ViewerChoiceEnabled is the effective dashboard.skins.viewer_choice
// (default true).
func (d DashboardSkinsConfig) ViewerChoiceEnabled() bool {
	return d.ViewerChoice == nil || *d.ViewerChoice
}

// AllowedSourcesOrDefault is the effective dashboard.skins.allowed_sources.
func (d DashboardSkinsConfig) AllowedSourcesOrDefault() []string {
	if len(d.AllowedSources) > 0 {
		return d.AllowedSources
	}
	return []string{SkinSourceBuiltin, SkinSourceInstalled, SkinSourceMarketplace}
}

// AllowsSource reports whether a viewer may pick a skin from source.
func (d DashboardSkinsConfig) AllowsSource(source string) bool {
	return slices.Contains(d.AllowedSourcesOrDefault(), source)
}

// MinTierOrDefault is the effective dashboard.skins.min_tier.
func (d DashboardSkinsConfig) MinTierOrDefault() string {
	if strings.TrimSpace(d.MinTier) != "" {
		return strings.TrimSpace(d.MinTier)
	}
	return SkinTierCommunity
}

// ChannelOrDefault is the effective dashboard.skins.channel.
func (d DashboardSkinsConfig) ChannelOrDefault() string {
	if strings.TrimSpace(d.Channel) != "" {
		return strings.TrimSpace(d.Channel)
	}
	return SkinChannelStable
}

// AutoUpdateOrDefault is the effective dashboard.skins.auto_update.
func (d DashboardSkinsConfig) AutoUpdateOrDefault() string {
	if strings.TrimSpace(d.AutoUpdate) != "" {
		return strings.TrimSpace(d.AutoUpdate)
	}
	return SkinAutoUpdateNone
}

// ReportUsageEnabled is the effective dashboard.skins.report_usage
// (default true).
func (d DashboardSkinsConfig) ReportUsageEnabled() bool {
	return d.ReportUsage == nil || *d.ReportUsage
}

// Document returns the saved document with id, if any.
func (c *DashboardSkinsConfig) Document(id string) (*skin.Skin, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, false
	}
	for i := range c.Documents {
		if c.Documents[i].Metadata.ID == id {
			return &c.Documents[i], true
		}
	}
	return nil, false
}

// Resolve returns the skin id a person on a device should get and where the
// choice came from: person, device, hive or default. A selection that names
// no saved document is ignored, so a deleted or hand-edited id falls back
// instead of breaking the dashboard.
func (c DashboardSkinsConfig) Resolve(user, device string) (id, source string) {
	if !c.ViewerChoiceEnabled() {
		return c.existing(c.Selection, "hive")
	}
	if v := strings.TrimSpace(c.ByUser[strings.TrimSpace(user)]); v != "" {
		if id, source = c.existing(v, "person"); id != "" {
			return id, source
		}
	}
	if v := strings.TrimSpace(c.ByDevice[strings.TrimSpace(device)]); v != "" {
		if id, source = c.existing(v, "device"); id != "" {
			return id, source
		}
	}
	return c.existing(c.Selection, "hive")
}

func (c *DashboardSkinsConfig) existing(candidate, source string) (string, string) {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" {
		return "", "default"
	}
	if !c.skinExists(candidate) {
		return "", "default"
	}
	return candidate, source
}

// skinExists reports whether id names a saved document or a built-in skin.
// Built-ins (hive/<theme>) are selectable but never editable in place; a
// person duplicates one to change it.
func (c *DashboardSkinsConfig) skinExists(id string) bool {
	if _, ok := c.Document(id); ok {
		return true
	}
	_, ok := skin.Builtin(id)
	return ok
}

// Validate refuses a skins block whose documents do not validate, whose ids
// repeat, or whose selections name a document that is not saved.
func (c *DashboardSkinsConfig) Validate() error {
	if len(c.Documents) > MaxDashboardSkins {
		return fmt.Errorf("dashboard.skins.documents has %d skins, more than the limit of %d", len(c.Documents), MaxDashboardSkins)
	}
	seen := map[string]bool{}
	total := 0
	for i := range c.Documents {
		doc := &c.Documents[i]
		if err := skin.Validate(doc); err != nil {
			return fmt.Errorf("dashboard.skins.documents[%d] (%s): %w", i, doc.Metadata.ID, err)
		}
		if strings.HasPrefix(doc.Metadata.ID, skin.BuiltinOwner+"/") {
			return fmt.Errorf("dashboard.skins.documents stores %s under the reserved %s/ owner", doc.Metadata.ID, skin.BuiltinOwner)
		}
		if seen[doc.Metadata.ID] {
			return fmt.Errorf("dashboard.skins.documents lists %s more than once", doc.Metadata.ID)
		}
		seen[doc.Metadata.ID] = true
		if canonical, err := skin.Canonical(doc); err == nil {
			total += len(canonical)
		}
	}
	if total > MaxDashboardSkinsTotalBytes {
		return fmt.Errorf("dashboard.skins.documents holds %d bytes, more than the limit of %d", total, MaxDashboardSkinsTotalBytes)
	}
	check := func(field, id string) error {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil
		}
		if !seen[id] {
			if _, builtin := skin.Builtin(id); !builtin {
				return fmt.Errorf("%s names the skin %q, which is neither saved nor built in", field, id)
			}
		}
		return nil
	}
	if err := check("dashboard.skins.selection", c.Selection); err != nil {
		return err
	}
	for _, user := range sortedSkinKeys(c.ByUser) {
		if err := check("dashboard.skins.by_user."+user, c.ByUser[user]); err != nil {
			return err
		}
	}
	for _, device := range sortedSkinKeys(c.ByDevice) {
		if !slices.Contains(skinDeviceKeys, device) {
			return fmt.Errorf("dashboard.skins.by_device names %q; use %s", device, strings.Join(skinDeviceKeys, ", "))
		}
		if err := check("dashboard.skins.by_device."+device, c.ByDevice[device]); err != nil {
			return err
		}
	}
	return nil
}

func sortedSkinKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// SetSelection records one selection and reports where it went. scope is
// "person" (the default), "device" or "hive". An empty skin id clears that
// selection. The caller persists the config.
func (c *DashboardSkinsConfig) SetSelection(scope, user, device, skinID string) error {
	skinID = strings.TrimSpace(skinID)
	if skinID != "" && !c.skinExists(skinID) {
		return fmt.Errorf("no saved or built-in skin has the id %q", skinID)
	}
	switch scope {
	case "", "person":
		user = strings.TrimSpace(user)
		if user == "" {
			return fmt.Errorf("a personal skin choice needs a signed-in user")
		}
		c.ByUser = setSkinMap(c.ByUser, user, skinID)
	case "device":
		device = strings.TrimSpace(device)
		if !slices.Contains(skinDeviceKeys, device) {
			return fmt.Errorf("a device skin choice names one of %s", strings.Join(skinDeviceKeys, ", "))
		}
		c.ByDevice = setSkinMap(c.ByDevice, device, skinID)
	case "hive":
		c.Selection = skinID
	default:
		return fmt.Errorf("skin selection scope %q is not person, device or hive", scope)
	}
	return nil
}

func setSkinMap(m map[string]string, key, value string) map[string]string {
	if value == "" {
		delete(m, key)
		if len(m) == 0 {
			return nil
		}
		return m
	}
	if m == nil {
		m = map[string]string{}
	}
	m[key] = value
	return m
}

// Upsert saves or replaces a document by id. The caller validates and
// persists; this only keeps the slice consistent.
func (c *DashboardSkinsConfig) Upsert(doc skin.Skin) {
	for i := range c.Documents {
		if c.Documents[i].Metadata.ID == doc.Metadata.ID {
			c.Documents[i] = doc
			return
		}
	}
	c.Documents = append(c.Documents, doc)
}

// Remove deletes a document and every selection that named it. It reports
// whether the document existed.
func (c *DashboardSkinsConfig) Remove(id string) bool {
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	out := c.Documents[:0]
	found := false
	for _, doc := range c.Documents {
		if doc.Metadata.ID == id {
			found = true
			continue
		}
		out = append(out, doc)
	}
	if !found {
		return false
	}
	c.Documents = out
	if c.Selection == id {
		c.Selection = ""
	}
	for k, v := range c.ByUser {
		if v == id {
			delete(c.ByUser, k)
		}
	}
	for k, v := range c.ByDevice {
		if v == id {
			delete(c.ByDevice, k)
		}
	}
	if len(c.ByUser) == 0 {
		c.ByUser = nil
	}
	if len(c.ByDevice) == 0 {
		c.ByDevice = nil
	}
	return true
}

// GateEnabled is the effective dashboard.onboarding.gate (default on).
func (d DashboardOnboardingConfig) GateEnabled() bool {
	return d.Gate == nil || *d.Gate
}

// PWADisplayOrDefault is the effective dashboard.pwa_display (default
// browser, the pre-option behaviour).
func PWADisplayOrDefault(d DashboardConfig) string {
	if v := strings.TrimSpace(d.PWADisplay); v != "" {
		return v
	}
	return PWADisplayBrowser
}

// ValidateDashboardPWADisplay validates dashboard.pwa_display.
func ValidateDashboardPWADisplay(raw string) error {
	switch strings.TrimSpace(raw) {
	case "", PWADisplayBrowser, PWADisplayStandalone:
		return nil
	default:
		return fmt.Errorf("dashboard.pwa_display %q: must be %s or %s", raw, PWADisplayBrowser, PWADisplayStandalone)
	}
}

// RequiredStepsOrDefault is the effective dashboard.onboarding.required_steps.
func (d DashboardOnboardingConfig) RequiredStepsOrDefault() []string {
	if len(d.RequiredSteps) > 0 {
		return d.RequiredSteps
	}
	return append([]string(nil), defaultOnboardingRequiredSteps...)
}

// DashboardSkinRef returns the hive's default skin reference: dashboard.skin
// when set, else the skin the dashboard.theme selection maps onto —
// local/overrides for a customised theme, hive/<theme id> otherwise. An
// explicitly set dashboard.skin is returned trimmed but otherwise as written
// so serve-time resolution (which knows the library) stays honest.
func DashboardSkinRef(d DashboardConfig) string {
	if ref := strings.TrimSpace(d.Skin); ref != "" {
		return ref
	}
	return DerivedDashboardSkinRef(d)
}

// DerivedDashboardSkinRef names the look the legacy dashboard.theme keys map
// onto when dashboard.skin is unset (the back-compat alias).
func DerivedDashboardSkinRef(d DashboardConfig) string {
	id := strings.TrimSpace(d.Theme)
	if id == "" {
		id = DefaultDashboardThemeID()
	}
	id = CanonicalDashboardThemeID(id)
	if id == DashboardThemeCustomID || themeOverridesSet(d.ThemeOverrides) {
		return DashboardSkinOverridesRef
	}
	return skinBuiltinOwner + "/" + id
}

// DashboardSkinBuiltinThemeID maps a default skin reference that the config
// itself can resolve onto a theme selection: hive/<id>[@1.0.0] (with legacy
// aliases) to <id>, local/overrides to the custom palette. It returns ok for
// a reference that names an installed skin only after the caller resolves it
// through the library, which the config package cannot see.
func DashboardSkinBuiltinThemeID(ref string) (string, bool) {
	ref = strings.TrimSpace(ref)
	if ref == DashboardSkinOverridesRef {
		return DashboardThemeCustomID, true
	}
	id, version, _ := strings.Cut(ref, "@")
	if version != "" && version != skinBuiltinVersion {
		return "", false
	}
	owner, slug, hasOwner := strings.Cut(id, "/")
	if !hasOwner || owner != skinBuiltinOwner {
		return "", false
	}
	th, ok := DashboardThemeBuiltin(slug)
	if !ok {
		return "", false
	}
	return th.ID, true
}

// IsDashboardSkinReservedOwner reports whether owner is one of the reserved
// skin id prefixes an imported skin may not carry.
func IsDashboardSkinReservedOwner(owner string) bool {
	switch owner {
	case skinBuiltinOwner, skinLocalOwner, skinMeOwner:
		return true
	}
	return false
}

// ValidateDashboardSkinRef validates a default skin reference the way
// dashboard.skin is validated at config load: empty, local/overrides, a
// known built-in hive/<id>[@1.0.0], or a well-formed installed-skin
// reference under a non-reserved owner. Installed skins are resolved against
// the library by the config API, not at load time, so a hive whose library
// file is removed still boots.
func ValidateDashboardSkinRef(ref string) error {
	ref = strings.TrimSpace(ref)
	if ref == "" || ref == DashboardSkinOverridesRef {
		return nil
	}
	if _, ok := DashboardSkinBuiltinThemeID(ref); ok {
		return nil
	}
	if !skinRefPattern.MatchString(ref) {
		return fmt.Errorf("dashboard.skin %q: must be local/overrides, a built-in hive/<id>[@1.0.0] or an installed <owner>/<slug>[@version]", ref)
	}
	id, _, _ := strings.Cut(ref, "@")
	owner, _, _ := strings.Cut(id, "/")
	if IsDashboardSkinReservedOwner(owner) {
		return fmt.Errorf("dashboard.skin %q: %q is a reserved skin owner", ref, owner)
	}
	return nil
}

// ValidateDashboardSkinsPolicy validates dashboard.skins.
func ValidateDashboardSkinsPolicy(p DashboardSkinsConfig) error {
	for _, src := range p.AllowedSources {
		if src != SkinSourceBuiltin && src != SkinSourceInstalled && src != SkinSourceMarketplace {
			return fmt.Errorf("dashboard.skins.allowed_sources: %q is not %s, %s or %s", src, SkinSourceBuiltin, SkinSourceInstalled, SkinSourceMarketplace)
		}
	}
	switch strings.TrimSpace(p.MinTier) {
	case "", SkinTierCommunity, SkinTierCurated, SkinTierFeatured, SkinTierBuiltin:
	default:
		return fmt.Errorf("dashboard.skins.min_tier: %q is not %s, %s, %s or %s", p.MinTier, SkinTierCommunity, SkinTierCurated, SkinTierFeatured, SkinTierBuiltin)
	}
	switch strings.TrimSpace(p.Channel) {
	case "", SkinChannelStable, SkinChannelCandidate, SkinChannelEdge:
	default:
		return fmt.Errorf("dashboard.skins.channel: %q is not %s, %s or %s", p.Channel, SkinChannelStable, SkinChannelCandidate, SkinChannelEdge)
	}
	switch strings.TrimSpace(p.AutoUpdate) {
	case "", SkinAutoUpdateNone, SkinAutoUpdatePatch, SkinAutoUpdateMinor:
	default:
		return fmt.Errorf("dashboard.skins.auto_update: %q is not %s, %s or %s", p.AutoUpdate, SkinAutoUpdateNone, SkinAutoUpdatePatch, SkinAutoUpdateMinor)
	}
	if raw := strings.TrimSpace(p.MarketplaceURL); raw != "" {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("dashboard.skins.marketplace_url %q: must be an absolute http(s) URL or empty", raw)
		}
	}
	return nil
}

// ValidateDashboardOnboarding validates dashboard.onboarding.
func ValidateDashboardOnboarding(o DashboardOnboardingConfig) error {
	for _, step := range o.RequiredSteps {
		if !slices.Contains(onboardingSteps, step) {
			return fmt.Errorf("dashboard.onboarding.required_steps: %q is not a welcome step (%s)", step, strings.Join(onboardingSteps, ", "))
		}
	}
	if raw := strings.TrimSpace(o.ReclaimDeadline); raw != "" {
		if _, err := time.Parse(time.RFC3339, raw); err != nil {
			return fmt.Errorf("dashboard.onboarding.reclaim_deadline %q: must be an RFC3339 timestamp or empty", raw)
		}
	}
	return nil
}

// themeOverridesSet reports whether the operator layered anything on the
// selected built-in theme. It mirrors the dashboard's localOverridesSkinID
// derivation so config and API cannot disagree about when the default look
// is the operator palette.
func themeOverridesSet(o dashboardtheme.Overrides) bool {
	return len(o.Tokens) > 0 || len(o.LightTokens) > 0 ||
		strings.TrimSpace(o.Fonts.UI) != "" || strings.TrimSpace(o.Fonts.Mono) != "" ||
		o.Background != nil || strings.TrimSpace(o.CustomCSS) != ""
}
