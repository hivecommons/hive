package config

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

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

// Onboarding steps the getting-started gate may require (dashboard.onboarding
// .required_steps); the ids are the welcome checklist steps in
// static-src/js/welcome.js.
const (
	OnboardingStepGitHubApp = "github-app"
	OnboardingStepLogins    = "logins"
)

// defaultOnboardingRequiredSteps is dashboard.onboarding.required_steps when
// the operator leaves it unset (RFC #22969: the forge app and one provider
// login).
var defaultOnboardingRequiredSteps = []string{OnboardingStepGitHubApp, OnboardingStepLogins}

// onboardingSteps lists every step dashboard.onboarding.required_steps may
// name.
var onboardingSteps = []string{
	"github-app", "logins", "methods", "models", "repos", "cadences", "add-agent", "acmm",
}

// DashboardSkinsConfig is dashboard.skins: the skin policy an owner sets for
// the hive (RFC #22969). Every field resolves through an ...OrDefault
// accessor so a partially-specified block keeps the documented defaults.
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
}

// DashboardOnboardingConfig is dashboard.onboarding: the getting-started
// gate policy (RFC #22969 phase 5). The gate itself is presentation only; it
// never changes permissions.
type DashboardOnboardingConfig struct {
	// Gate shows only setup until the required steps are done; false turns
	// the gate off. Default on.
	Gate *bool `yaml:"gate,omitempty" json:"gate,omitempty"`
	// RequiredSteps lists the welcome steps that must be done before the
	// full dashboard shows. Default: github-app and logins.
	RequiredSteps []string `yaml:"required_steps,omitempty" json:"required_steps,omitempty"`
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

// GateEnabled is the effective dashboard.onboarding.gate (default on).
func (d DashboardOnboardingConfig) GateEnabled() bool {
	return d.Gate == nil || *d.Gate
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
