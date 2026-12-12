package config

import (
	"strings"
	"testing"
)

// The dashboard.theme alias (RFC #22969 S-05): an existing theme config keeps
// working and maps onto the skin selection, and a dashboard.skin that names a
// built-in skin or the operator palette maps back onto the theme.
func TestDashboardSkinRefThemeAliasRoundTrip(t *testing.T) {
	cases := []struct {
		name string
		cfg  DashboardConfig
		ref  string
	}{
		{"unset", DashboardConfig{}, "hive/hive"},
		{"plain theme", DashboardConfig{Theme: "nord"}, "hive/nord"},
		{"legacy alias", DashboardConfig{Theme: "openclaw"}, "hive/hive-dark"},
		{"custom palette", DashboardConfig{Theme: "custom"}, DashboardSkinOverridesRef},
		{"token override", DashboardConfig{
			Theme:          "nord",
			ThemeOverrides: DashboardThemeOverrides{Tokens: map[string]string{"--accent": "#e0a33a"}},
		}, DashboardSkinOverridesRef},
		{"skin wins over theme", DashboardConfig{Theme: "nord", Skin: "hive/cyberpunk"}, "hive/cyberpunk"},
		{"skin pinned", DashboardConfig{Skin: "hive/nord@1.0.0"}, "hive/nord@1.0.0"},
		{"skin operator palette", DashboardConfig{Theme: "nord", Skin: DashboardSkinOverridesRef}, DashboardSkinOverridesRef},
		{"skin installed", DashboardConfig{Skin: "clubanderson/honey-amp@1.2.0"}, "clubanderson/honey-amp@1.2.0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DashboardSkinRef(tc.cfg); got != tc.ref {
				t.Fatalf("DashboardSkinRef = %q, want %q", got, tc.ref)
			}
		})
	}
}

// dashboard.skin set to a built-in or the operator palette decides the
// effective theme; an installed reference cannot be resolved here and leaves
// the theme selection as the fallback.
func TestDashboardThemeEffectiveHonorsSkin(t *testing.T) {
	th, err := DashboardThemeEffective(DashboardConfig{Skin: "hive/nord", Theme: "cyberpunk"})
	if err != nil {
		t.Fatalf("effective: %v", err)
	}
	if th.ID != "nord" {
		t.Fatalf("effective theme = %q, want nord", th.ID)
	}

	th, err = DashboardThemeEffective(DashboardConfig{Skin: "hive/nord@1.0.0"})
	if err != nil || th.ID != "nord" {
		t.Fatalf("pinned builtin: %q %v", th.ID, err)
	}

	th, err = DashboardThemeEffective(DashboardConfig{Skin: DashboardSkinOverridesRef, ThemeOverrides: DashboardThemeOverrides{
		Tokens: map[string]string{"--accent": "#e0a33a"},
	}})
	if err != nil {
		t.Fatalf("operator palette: %v", err)
	}
	if th.ID != DashboardThemeCustomID || th.Tokens["--accent"] != "#e0a33a" {
		t.Fatalf("operator palette theme = %q with --accent %q", th.ID, th.Tokens["--accent"])
	}

	th, err = DashboardThemeEffective(DashboardConfig{Skin: "clubanderson/honey-amp", Theme: "nord"})
	if err != nil {
		t.Fatalf("installed skin: %v", err)
	}
	if th.ID != "nord" {
		t.Fatalf("installed skin falls back to theme selection, got %q", th.ID)
	}
}

func TestValidateDashboardSkinRef(t *testing.T) {
	for _, ref := range []string{"", "  ", DashboardSkinOverridesRef, "hive/nord", "hive/nord@1.0.0", "clubanderson/honey-amp", "clubanderson/honey-amp@1.2.0"} {
		if err := ValidateDashboardSkinRef(ref); err != nil {
			t.Errorf("ValidateDashboardSkinRef(%q) = %v, want nil", ref, err)
		}
	}
	for _, ref := range []string{"hive/no-such-theme", "hive/nord@2.0.0", "hive/nord/extra", "local/my-skin", "me/my-skin", "hive", "not-a-ref", "UPPER/slug"} {
		if err := ValidateDashboardSkinRef(ref); err == nil {
			t.Errorf("ValidateDashboardSkinRef(%q) = nil, want an error", ref)
		}
	}
}

func TestValidateDashboardSkinsPolicy(t *testing.T) {
	good := DashboardSkinsConfig{
		ViewerChoice:   skinTestBoolPtr(true),
		AllowedSources: []string{SkinSourceBuiltin, SkinSourceInstalled},
		MinTier:        SkinTierCurated,
		Channel:        SkinChannelCandidate,
		AutoUpdate:     SkinAutoUpdatePatch,
		ReportUsage:    skinTestBoolPtr(false),
		MarketplaceURL: "https://docs.hivecommons.dev/skins",
	}
	if err := ValidateDashboardSkinsPolicy(good); err != nil {
		t.Fatalf("valid policy rejected: %v", err)
	}
	bad := []func(DashboardSkinsConfig) DashboardSkinsConfig{
		func(p DashboardSkinsConfig) DashboardSkinsConfig { p.AllowedSources = []string{"friends"}; return p },
		func(p DashboardSkinsConfig) DashboardSkinsConfig { p.MinTier = "premium"; return p },
		func(p DashboardSkinsConfig) DashboardSkinsConfig { p.Channel = "beta"; return p },
		func(p DashboardSkinsConfig) DashboardSkinsConfig { p.AutoUpdate = "major"; return p },
		func(p DashboardSkinsConfig) DashboardSkinsConfig { p.MarketplaceURL = "ftp://skins.example"; return p },
	}
	for i, mutate := range bad {
		if err := ValidateDashboardSkinsPolicy(mutate(good)); err == nil {
			t.Errorf("mutated policy %d accepted", i)
		}
	}
}

func TestDashboardSkinsPolicyDefaults(t *testing.T) {
	var p DashboardSkinsConfig
	if !p.ViewerChoiceEnabled() {
		t.Error("viewer_choice defaults on")
	}
	if !p.AllowsSource(SkinSourceBuiltin) || !p.AllowsSource(SkinSourceInstalled) || !p.AllowsSource(SkinSourceMarketplace) {
		t.Error("allowed_sources defaults to every source")
	}
	if p.AllowsSource("elsewhere") {
		t.Error("AllowsSource must be exact")
	}
	if p.MinTierOrDefault() != SkinTierCommunity {
		t.Errorf("min_tier default = %q", p.MinTierOrDefault())
	}
	if p.ChannelOrDefault() != SkinChannelStable {
		t.Errorf("channel default = %q", p.ChannelOrDefault())
	}
	if p.AutoUpdateOrDefault() != SkinAutoUpdateNone {
		t.Errorf("auto_update default = %q", p.AutoUpdateOrDefault())
	}
	if !p.ReportUsageEnabled() {
		t.Error("report_usage defaults on")
	}
	var o DashboardOnboardingConfig
	if !o.GateEnabled() {
		t.Error("onboarding gate defaults on")
	}
	steps := strings.Join(o.RequiredStepsOrDefault(), ",")
	if steps != "github-app,methods,logins" {
		t.Errorf("required_steps default = %q", steps)
	}
}

func TestValidateDashboardOnboarding(t *testing.T) {
	if err := ValidateDashboardOnboarding(DashboardOnboardingConfig{RequiredSteps: []string{"github-app", "logins", "models", "repos", "cadences", "add-agent", "acmm", "methods"}}); err != nil {
		t.Fatalf("known steps rejected: %v", err)
	}
	if err := ValidateDashboardOnboarding(DashboardOnboardingConfig{RequiredSteps: []string{"github-app", "make-coffee"}}); err == nil {
		t.Fatal("unknown step accepted")
	}
}

func skinTestBoolPtr(v bool) *bool { return &v }

func TestPWADisplayOrDefaultAndValidate(t *testing.T) {
	var d DashboardConfig
	if PWADisplayOrDefault(d) != PWADisplayBrowser {
		t.Error("pwa_display defaults to browser")
	}
	d.PWADisplay = " standalone "
	if PWADisplayOrDefault(d) != PWADisplayStandalone {
		t.Error("pwa_display standalone resolves trimmed")
	}
	for _, raw := range []string{"", PWADisplayBrowser, PWADisplayStandalone} {
		if err := ValidateDashboardPWADisplay(raw); err != nil {
			t.Errorf("pwa_display %q rejected: %v", raw, err)
		}
	}
	for _, raw := range []string{"fullscreen", "minimal-ui"} {
		if err := ValidateDashboardPWADisplay(raw); err == nil {
			t.Errorf("pwa_display %q accepted", raw)
		}
	}
}
