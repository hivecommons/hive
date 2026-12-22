package theme

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const (
	DefaultDarkID      = "hive"
	DefaultLightID     = "hive-light"
	CustomID           = "custom"
	MaxCustomCSSBytes  = 32 * 1024
	MaxBackgroundBytes = 256 * 1024
	HoneycombDataURI   = "data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' width='56' height='97' viewBox='0 0 56 97'%3E%3Cpath d='M28 1l27 15.5v31L28 63 1 47.5v-31zM28 34l27 15.5v31L28 96 1 80.5v-31z' fill='none' stroke='%23e0a33a' stroke-opacity='.09'/%3E%3C/svg%3E"
)

const (
	defaultBackgroundOpacity    = 0.08
	defaultBackgroundScope      = "page"
	defaultBackgroundPosition   = "center"
	defaultBackgroundSize       = "cover"
	defaultBackgroundAttachment = "fixed"
	backgroundCardOpacityRatio  = 0.6
	// The watermark sits at z-index -1 inside body's own stacking context
	// (body is isolated), so it paints above body's background and below all
	// page content without giving body's children a stacking context. A
	// `body>*{z-index}` rule trapped modal overlays inside their wrappers and
	// let later siblings (agent cards) paint over the Settings modal.
	backgroundLayerZIndex = "-1"
)

const (
	backgroundCardSelectors       = ".agent-card,.repo-card,.card-inset,.card-tile,.row-card,.campaigns-card,.nous-card,.kb-setup-card"
	backgroundCardBeforeSelectors = ".agent-card::before,.repo-card::before,.card-inset::before,.card-tile::before,.row-card::before,.campaigns-card::before,.nous-card::before,.kb-setup-card::before"
	backgroundCardRaisedSelectors = ".agent-card:hover,.agent-card:focus-within,.repo-card:hover,.repo-card:focus-within,.card-inset:hover,.card-inset:focus-within,.card-tile:hover,.card-tile:focus-within,.row-card:hover,.row-card:focus-within,.campaigns-card:hover,.campaigns-card:focus-within,.nous-card:hover,.nous-card:focus-within,.kb-setup-card:hover,.kb-setup-card:focus-within"
)

// canvasCSS pins the page canvas (the body background behind the sidebar and
// the content cards) to the skin's own surface token. It is emitted after the
// skin's custom CSS, so a literal `body{background:#fff}` in a one-palette
// skin cannot paint a light canvas in dark mode.
//
// The selector is scoped to :not(.light-mode) on purpose. In light mode the
// dashboard's own body.light-mode rule already carries the light canvas at a
// higher specificity, and a skin that deliberately styles body.light-mode
// keeps winning; in dark mode the page canvas is always the dark surface the
// palette resolves to, including the derived dark palette a light-only skin
// (dark: false) falls back to (see darkModeTokens).
const canvasCSS = "body:not(.light-mode){background:var(--surface-0);}\n"

const layoutGuardCSS = `/* hive dashboard theme layout guard: themes may skin tokens, not structural chrome */
body #oc-topbar.oc-topbar{--topbar-grid-columns:auto minmax(var(--topbar-center-min,0px),1fr) auto!important;position:fixed!important;left:var(--sidebar-w)!important;right:auto!important;display:grid!important;grid-template-columns:var(--topbar-grid-columns)!important;width:100%!important;max-width:calc(100% - var(--sidebar-w))!important;box-sizing:border-box!important;}
body #oc-topbar.oc-topbar>.oc-topbar-left{justify-self:start!important;justify-content:flex-start!important;text-align:left!important;display:flex!important;max-width:100%!important;min-width:0!important;}
body #oc-topbar.oc-topbar>.oc-topbar-center{justify-self:stretch!important;justify-content:safe center!important;text-align:left!important;display:flex!important;max-width:100%!important;min-width:0!important;overflow:hidden!important;z-index:1!important;}
body #oc-topbar.oc-topbar>.oc-topbar-right{justify-self:end!important;justify-content:flex-end!important;text-align:left!important;display:flex!important;max-width:100%!important;min-width:0!important;flex-wrap:nowrap!important;z-index:2!important;}
body #oc-topbar.oc-topbar #oc-project-name.oc-project-title{text-align:left!important;justify-self:start!important;}
body #repos.repo-grid .repo-card .repo-name{display:flex!important;align-items:center!important;gap:var(--sp-2) var(--sp-3)!important;flex-wrap:wrap!important;min-width:0!important;max-width:100%!important;justify-content:flex-start!important;justify-items:stretch!important;text-align:left!important;}
body #repos.repo-grid .repo-card .repo-name>a{flex:1 1 12rem!important;min-width:0!important;max-width:100%!important;text-align:left!important;justify-self:start!important;white-space:normal!important;overflow-wrap:anywhere!important;}
body #repos.repo-grid .repo-card .repo-name .repo-header-badges{flex:0 0 auto!important;justify-self:start!important;text-align:left!important;}
body #repos.repo-grid .repo-card .repo-name .repo-automerge-toggle{margin:0 0 0 auto!important;flex:0 0 auto!important;}
body .oc-version-hive{--oc-version-hive-size:28px!important;--oc-version-bee-size:16px!important;--oc-version-bee-radius:9px!important;}
body .oc-version-hive>svg{width:var(--oc-version-hive-size)!important;height:var(--oc-version-hive-size)!important;}
body .oc-version-hive .oc-version-bee-orbit{width:var(--oc-version-hive-size)!important;height:var(--oc-version-hive-size)!important;overflow:visible!important;}
body .oc-version-hive .oc-version-bee{width:var(--oc-version-bee-size)!important;height:calc(var(--oc-version-bee-size) * 0.667)!important;transform:translate3d(-50%,-50%,0) translate3d(var(--oc-version-bee-radius),0,0) rotate(90deg)!important;}
/* below 1025px the sidebar is an off-canvas drawer (index.html), so the topbar must not reserve --sidebar-w */
@media (max-width:1024px){body #oc-topbar.oc-topbar{left:var(--sp-0)!important;right:auto!important;width:100%!important;max-width:100%!important;}}
@media (max-width:768px){body #oc-topbar.oc-topbar>.oc-topbar-center{display:none!important;}}
`

const (
	derivedFallbackAccent = "#80bfff"

	derivedLightSurface0Base   = "#f8fafc"
	derivedLightSurface1Base   = "#eef2f7"
	derivedLightSurface2Base   = "#ffffff"
	derivedLightSurface3Base   = "#e5ebf2"
	derivedLightTerminal       = "#1d2430"
	derivedLightLineSubtleBase = "#d9e0e8"
	derivedLightLineStrongBase = "#aeb9c7"
	derivedLightText           = "#111827"
	derivedLightTextMuted      = "#4b5563"
	derivedLightTextFaint      = "#64748b"
	derivedLightOverlayScrim   = "rgba(17, 24, 39, 0.36)"
	derivedLightShadowCard     = "0 1px 2px rgba(15, 23, 42, 0.08)"
	derivedLightShadowRaised   = "0 4px 16px rgba(15, 23, 42, 0.12)"
	derivedLightShadowModal    = "0 20px 60px rgba(15, 23, 42, 0.15)"

	derivedDarkSurface0Base = "#080b0f"
	derivedDarkSurface1Base = "#0d1218"
	derivedDarkSurface2Base = "#121922"
	derivedDarkSurface3Base = "#17212d"
	derivedDarkTerminal     = "#05070a"
	derivedDarkLineBase     = "#263545"
	derivedDarkText         = "#f6f8fb"
	derivedDarkTextMuted    = "#a8b3c2"
	derivedDarkTextFaint    = "color-mix(in srgb, #a8b3c2 70%, transparent)"
	derivedDarkOverlayScrim = "rgba(0, 0, 0, 0.55)"
	derivedDarkShadowCard   = "0 1px 2px rgba(0, 0, 0, 0.18)"
	derivedDarkShadowRaised = "0 4px 16px rgba(0, 0, 0, 0.45)"
	derivedDarkShadowModal  = "0 20px 60px rgba(0, 0, 0, 0.5)"

	derivedLightSurface0AccentRatio   = 0.06
	derivedLightSurface1AccentRatio   = 0.07
	derivedLightSurface2AccentRatio   = 0.03
	derivedLightSurface3AccentRatio   = 0.10
	derivedLightLineSubtleAccentRatio = 0.10
	derivedLightLineStrongAccentRatio = 0.12
	derivedDarkSurface0AccentRatio    = 0.10
	derivedDarkSurface1AccentRatio    = 0.10
	derivedDarkSurface2AccentRatio    = 0.11
	derivedDarkSurface3AccentRatio    = 0.12
	derivedDarkLineSubtleAccentRatio  = 0.10
	derivedDarkLineStrongAccentRatio  = 0.14
)

type Theme struct {
	ID          string            `yaml:"id" json:"id"`
	Name        string            `yaml:"name" json:"name"`
	Description string            `yaml:"description" json:"description"`
	Author      string            `yaml:"author,omitempty" json:"author,omitempty"`
	Scopes      []string          `yaml:"scopes,omitempty" json:"scopes,omitempty"`
	Dark        bool              `yaml:"dark" json:"dark"`
	Tokens      map[string]string `yaml:"tokens" json:"tokens"`
	LightTokens map[string]string `yaml:"light_tokens,omitempty" json:"light_tokens,omitempty"`
	Fonts       ThemeFonts        `yaml:"fonts" json:"fonts"`
	Background  *ThemeBackground  `yaml:"background,omitempty" json:"background,omitempty"`
	CustomCSS   string            `yaml:"custom_css,omitempty" json:"custom_css,omitempty"`
}

type ThemeFonts struct {
	UI   string `yaml:"ui" json:"ui"`
	Mono string `yaml:"mono" json:"mono"`
}

type ThemeBackground struct {
	Image      string  `yaml:"image,omitempty" json:"image,omitempty"`
	Scope      string  `yaml:"scope,omitempty" json:"scope,omitempty"`
	Position   string  `yaml:"position,omitempty" json:"position,omitempty"`
	Size       string  `yaml:"size,omitempty" json:"size,omitempty"`
	Opacity    float64 `yaml:"opacity,omitempty" json:"opacity,omitempty"`
	Attachment string  `yaml:"attachment,omitempty" json:"attachment,omitempty"`
}

type Overrides struct {
	Tokens map[string]string `yaml:"tokens,omitempty" json:"tokens,omitempty"`
	// LightTokens are layered on the light-mode palette the selected theme
	// emits under body.light-mode: its own light_tokens when it has them,
	// otherwise the palette derived from its tokens. Without them, overrides
	// of derived tokens (surfaces, lines, text) only reach dark mode.
	LightTokens map[string]string `yaml:"light_tokens,omitempty" json:"light_tokens,omitempty"`
	Fonts       ThemeFonts        `yaml:"fonts,omitempty" json:"fonts,omitempty"`
	Background  *ThemeBackground  `yaml:"background,omitempty" json:"background,omitempty"`
	CustomCSS   string            `yaml:"custom_css,omitempty" json:"custom_css,omitempty"`
}

var publicTokenAllowList = map[string]struct{}{
	"--accent": {}, "--acmm-level-1": {}, "--acmm-level-2": {}, "--acmm-level-3": {}, "--acmm-level-4": {}, "--acmm-level-5": {}, "--acmm-level-6": {}, "--amber": {}, "--badge-count-min-w": {}, "--badge-min-h": {}, "--badge-pad-x": {}, "--badge-pad-y": {}, "--bg": {}, "--bg-soft": {}, "--blue": {}, "--border": {}, "--bottom-bar-h": {}, "--brand": {}, "--btn-pad-x": {}, "--btn-pad-y": {}, "--btn-sm-pad-x": {}, "--btn-sm-pad-y": {}, "--card-bg": {}, "--cc-amber": {}, "--chat-fab-clearance": {}, "--chat-fab-inset": {}, "--chat-fab-size": {}, "--chart-1": {}, "--chart-2": {}, "--chart-3": {}, "--chart-4": {}, "--chart-5": {}, "--chart-6": {}, "--chart-7": {}, "--chart-8": {}, "--chart-axis": {}, "--chart-fill-opacity": {}, "--chart-grid": {}, "--chart-stroke-w": {}, "--component-border": {}, "--component-border-emphasis": {}, "--component-fill-hover": {}, "--component-status": {}, "--component-tint": {}, "--component-tint-soft": {}, "--component-tint-strong": {}, "--control-compact-min-h": {}, "--control-min-h": {}, "--cyan": {}, "--duration-fast": {}, "--duration-status-pulse": {}, "--empty-state-pad-y": {}, "--fg": {}, "--focus-ring-width": {}, "--font-mono": {}, "--font-ui": {}, "--fs-2xl": {}, "--fs-2xs": {}, "--fs-3xl": {}, "--fs-base": {}, "--fs-lg": {}, "--fs-md": {}, "--fs-sm": {}, "--fs-xl": {}, "--fs-xs": {}, "--full-size": {}, "--fw-bold": {}, "--fw-medium": {}, "--fw-semibold": {}, "--green": {}, "--ham-gutter": {}, "--ham-move-ease": {}, "--ham-move-enter-ms": {}, "--ham-move-exit-ms": {}, "--ham-move-flash-count": {}, "--ham-move-flash-gap-ms": {}, "--ham-move-flash-ms": {}, "--ham-move-ms": {}, "--ham-move-tint": {}, "--ham-move-tint-soft": {}, "--ham-odo-summary-fs": {}, "--ham-phone-act-fs": {}, "--ham-phone-action-gap": {}, "--ham-phone-action-h": {}, "--ham-phone-action-h-comfortable": {}, "--ham-phone-age-ink": {}, "--ham-phone-body-fs": {}, "--ham-phone-body-fs-comfortable": {}, "--ham-phone-chip-fs": {}, "--ham-phone-chip-pad-x": {}, "--ham-phone-chip-pad-y": {}, "--ham-phone-meta-ink": {}, "--ham-phone-pill-scale": {}, "--ham-phone-row-gap": {}, "--ham-phone-row-pad-y": {}, "--ham-phone-row-pad-y-comfortable": {}, "--ham-phone-soft-bg": {}, "--ham-phone-soft-ink": {}, "--ham-phone-soft-line": {}, "--ham-phone-state-action-gap": {}, "--ham-phone-tap-target": {}, "--ham-phone-text-floor": {}, "--ham-phone-title-clamp": {}, "--ham-phone-title-fs": {}, "--ham-phone-title-fs-comfortable": {}, "--ham-phone-title-lh": {}, "--ham-phone-warn-bg": {}, "--ham-phone-warn-ink": {}, "--ham-phone-warn-line": {}, "--ham-repo-tint-0": {}, "--ham-repo-tint-1": {}, "--ham-repo-tint-2": {}, "--ham-repo-tint-3": {}, "--ham-repo-tint-4": {}, "--ham-repo-tint-5": {}, "--ham-row-flash-ms": {}, "--ham-row-hold-ms": {}, "--ham-skeleton-cycle": {}, "--ham-skeleton-lead-w": {}, "--ham-tool-fade-ms": {}, "--ham-tool-rest-opacity": {}, "--ham-tool-size": {}, "--indigo": {}, "--inbox-grab-bar-focus-ring": {}, "--inbox-grab-bar-w": {}, "--inbox-grab-grip-h": {}, "--inbox-grab-grip-w": {}, "--inbox-private-border": {}, "--inbox-private-tint": {}, "--inbox-private-watermark-ink": {}, "--inbox-watermark-content-z": {}, "--inbox-watermark-offset": {}, "--inbox-watermark-rotate": {}, "--inbox-watermark-tracking": {}, "--inbox-watermark-z": {}, "--infra-copy-max": {}, "--infra-logo-card-max-w": {}, "--infra-logo-chip-bg": {}, "--infra-logo-chip-border": {}, "--infra-logo-chip-fg": {}, "--infra-logo-chip-note-fg": {}, "--infra-logo-max-w": {}, "--lh-control": {}, "--lh-tight": {}, "--line": {}, "--line-strong": {}, "--line-subtle": {}, "--line-width": {}, "--metric-tile-min": {}, "--modal-scroll-fade": {}, "--modal-scroll-fade-h": {}, "--modal-scrollbar-w": {}, "--modal-sheet-close-glyph": {}, "--modal-sheet-close-size": {}, "--muted": {}, "--nav-chip-border": {}, "--nav-chip-font-size": {}, "--nav-chip-font-weight": {}, "--nav-chip-gap": {}, "--nav-chip-h": {}, "--nav-chip-icon": {}, "--nav-chip-max": {}, "--nav-chip-px": {}, "--nav-chip-radius": {}, "--oc-accent": {}, "--opacity-disabled": {}, "--orange": {}, "--overlay-scrim": {}, "--panel": {}, "--panel-strong": {}, "--preview-column-min": {}, "--purple": {}, "--r": {}, "--r-lg": {}, "--r-pill": {}, "--r-sm": {}, "--radius": {}, "--radius-lg": {}, "--radius-sm": {}, "--red": {}, "--safe-area-bottom": {}, "--safe-area-left": {}, "--safe-area-right": {}, "--safe-area-top": {}, "--shadow-bar": {}, "--shadow-card": {}, "--shadow-modal": {}, "--shadow-raised": {}, "--shadow-status-pulse-active": {}, "--shadow-status-pulse-rest": {}, "--sp-0": {}, "--sp-1": {}, "--sp-2": {}, "--sp-3": {}, "--sp-4": {}, "--sp-5": {}, "--sp-6": {}, "--sp-7": {}, "--sp-8": {}, "--sp-9": {}, "--status-attention": {}, "--status-dot-size": {}, "--status-error": {}, "--status-info": {}, "--status-neutral": {}, "--status-ok": {}, "--status-warn": {}, "--surface": {}, "--surface-0": {}, "--surface-1": {}, "--surface-2": {}, "--surface-3": {}, "--surface-terminal": {}, "--table-cell-pad-x": {}, "--table-cell-pad-y": {}, "--terminal-bg": {}, "--terminal-cyan": {}, "--text": {}, "--text-faint": {}, "--text-muted": {}, "--tracking-eyebrow": {}, "--tv-focus-ring-w": {}, "--tv-root-font-size": {}, "--tv-safe-inset": {}, "--tv-type-scale": {}, "--vendor-anthropic": {}, "--vendor-google": {}, "--vendor-openai": {}, "--yellow": {}, "--z-sticky": {},
}

var legacyTokenAllowList = map[string]struct{}{
	"--green-bg": {}, "--green-border": {}, "--oc-accent-light": {}, "--red-bg": {}, "--red-border": {}, "--sidebar-w": {}, "--terminal-fg": {}, "--terminal-line": {}, "--terminal-muted": {},
}

var legacyAliases = map[string]string{
	"--amber":         "--brand",
	"--bg":            "--surface-0",
	"--bg-soft":       "--surface-1",
	"--blue":          "--status-info",
	"--border":        "--line-subtle",
	"--card-bg":       "--surface-2",
	"--cyan":          "--acmm-level-2",
	"--fg":            "--text",
	"--green":         "--status-ok",
	"--indigo":        "--acmm-level-4",
	"--line":          "--line-subtle",
	"--muted":         "--text-muted",
	"--oc-accent":     "--status-error",
	"--orange":        "--status-attention",
	"--panel":         "--surface-2",
	"--panel-strong":  "--surface-3",
	"--purple":        "--acmm-level-5",
	"--radius":        "--r",
	"--radius-lg":     "--r-lg",
	"--radius-sm":     "--r-sm",
	"--red":           "--status-error",
	"--surface":       "--surface-2",
	"--terminal-bg":   "--surface-terminal",
	"--terminal-cyan": "--acmm-level-2",
	"--yellow":        "--status-warn",
}

var tokenAllowList = buildTokenAllowList()

func buildTokenAllowList() map[string]struct{} {
	out := make(map[string]struct{}, len(publicTokenAllowList)+len(legacyTokenAllowList))
	for k := range publicTokenAllowList {
		out[k] = struct{}{}
	}
	for k := range legacyTokenAllowList {
		out[k] = struct{}{}
	}
	return out
}

func TokenAllowList() map[string]struct{} {
	out := make(map[string]struct{}, len(tokenAllowList))
	for k, v := range tokenAllowList {
		out[k] = v
	}
	return out
}

func Builtin(id string) (Theme, bool) {
	id = canonicalThemeID(id)
	for _, th := range Catalog() {
		if th.ID == id {
			return th, true
		}
	}
	return Theme{}, false
}

func ValidateSelection(id string, overrides Overrides) error {
	id = strings.TrimSpace(id)
	if id == "" {
		id = DefaultDarkID
	}
	id = canonicalThemeID(id)
	if id != CustomID {
		if _, ok := Builtin(id); !ok {
			return fmt.Errorf("dashboard.theme %q is not a built-in theme id or %q", id, CustomID)
		}
	}
	return ValidateOverrides(overrides)
}

func ValidateOverrides(overrides Overrides) error {
	if err := validateOverrideTokens("tokens", overrides.Tokens); err != nil {
		return err
	}
	if err := validateOverrideTokens("light_tokens", overrides.LightTokens); err != nil {
		return err
	}
	if len([]byte(overrides.CustomCSS)) > MaxCustomCSSBytes {
		return fmt.Errorf("dashboard.theme_overrides.custom_css exceeds %d bytes", MaxCustomCSSBytes)
	}
	if _, err := SanitizeCSS(overrides.CustomCSS); err != nil {
		return fmt.Errorf("dashboard.theme_overrides.custom_css: %w", err)
	}
	if overrides.Background != nil {
		if err := ValidateBackground(*overrides.Background); err != nil {
			return fmt.Errorf("dashboard.theme_overrides.background: %w", err)
		}
	}
	return nil
}

func validateOverrideTokens(field string, tokens map[string]string) error {
	for token, value := range tokens {
		if _, ok := tokenAllowList[token]; !ok {
			return fmt.Errorf("dashboard.theme_overrides.%s contains unsupported token %q", field, token)
		}
		if strings.ContainsAny(value, "<>") || strings.Contains(strings.ToLower(value), "</style") {
			return fmt.Errorf("dashboard.theme_overrides.%s[%s] contains unsafe CSS characters", field, token)
		}
	}
	return nil
}

func Effective(id string, overrides Overrides) (Theme, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		id = DefaultDarkID
	}
	id = canonicalThemeID(id)
	var th Theme
	if id == CustomID {
		th = Theme{ID: CustomID, Name: "Custom", Description: "Operator-defined dashboard theme", Dark: true, Tokens: map[string]string{}}
	} else {
		var ok bool
		th, ok = Builtin(id)
		if !ok {
			return Theme{}, fmt.Errorf("unknown dashboard theme %q", id)
		}
	}
	return applyOverrides(th, overrides)
}

// applyOverrides layers operator overrides on a resolved base theme without
// mutating the base's token maps.
func applyOverrides(th Theme, overrides Overrides) (Theme, error) {
	th.Tokens = cloneMap(th.Tokens)
	th.LightTokens = cloneMap(th.LightTokens)
	for k, v := range overrides.Tokens {
		th.Tokens[k] = strings.TrimSpace(v)
	}
	if strings.TrimSpace(overrides.Fonts.UI) != "" {
		th.Fonts.UI = strings.TrimSpace(overrides.Fonts.UI)
		th.Tokens["--font-ui"] = th.Fonts.UI
	}
	if strings.TrimSpace(overrides.Fonts.Mono) != "" {
		th.Fonts.Mono = strings.TrimSpace(overrides.Fonts.Mono)
		th.Tokens["--font-mono"] = th.Fonts.Mono
	}
	if len(overrides.LightTokens) > 0 {
		// A theme without light_tokens derives its light palette from tokens,
		// so pin that palette first (after the dark-side overrides above) and
		// override on top of it instead of replacing the whole light block.
		if len(th.LightTokens) == 0 {
			th.LightTokens = lightModeTokens(th)
		}
		for k, v := range compileTokens(overrides.LightTokens) {
			th.LightTokens[k] = v
		}
	}
	if overrides.Background != nil {
		bg := *overrides.Background
		th.Background = &bg
	}
	css, err := SanitizeCSS(overrides.CustomCSS)
	if err != nil {
		return Theme{}, err
	}
	baseCSS, err := SanitizeCSS(th.CustomCSS)
	if err != nil {
		return Theme{}, err
	}
	if strings.TrimSpace(css) != "" && strings.TrimSpace(baseCSS) != "" {
		th.CustomCSS = baseCSS + "\n" + css
	} else if strings.TrimSpace(css) != "" {
		th.CustomCSS = css
	} else {
		th.CustomCSS = baseCSS
	}
	if err := ValidateTheme(th); err != nil {
		return Theme{}, err
	}
	return th, nil
}

func ValidateTheme(th Theme) error {
	if strings.TrimSpace(th.ID) == "" {
		return fmt.Errorf("theme id is required")
	}
	for token, value := range th.Tokens {
		if err := validateTokenValue("theme "+th.ID, "token", token, value); err != nil {
			return err
		}
	}
	for token, value := range th.LightTokens {
		if err := validateTokenValue("theme "+th.ID, "light token", token, value); err != nil {
			return err
		}
	}
	if len(th.Scopes) > 0 {
		seenScopes := map[string]bool{}
		for _, scope := range th.Scopes {
			scope = strings.TrimSpace(scope)
			if scope != "dashboard" && scope != "contributor" {
				return fmt.Errorf("theme %s has unsupported scope %q", th.ID, scope)
			}
			if seenScopes[scope] {
				return fmt.Errorf("theme %s repeats scope %q", th.ID, scope)
			}
			seenScopes[scope] = true
		}
	}
	if len([]byte(th.CustomCSS)) > MaxCustomCSSBytes {
		return fmt.Errorf("theme %s custom CSS exceeds %d bytes", th.ID, MaxCustomCSSBytes)
	}
	if _, err := SanitizeCSS(th.CustomCSS); err != nil {
		return fmt.Errorf("theme %s custom CSS: %w", th.ID, err)
	}
	if th.Background != nil {
		if err := ValidateBackground(*th.Background); err != nil {
			return fmt.Errorf("theme %s background: %w", th.ID, err)
		}
	}
	return nil
}

func ValidateCatalog() error {
	if err := CatalogError(); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, th := range Catalog() {
		if seen[th.ID] {
			return fmt.Errorf("duplicate theme id %q", th.ID)
		}
		seen[th.ID] = true
		if err := ValidateTheme(th); err != nil {
			return err
		}
	}
	return nil
}

func validateTokenValue(context, label, token, value string) error {
	if _, ok := tokenAllowList[token]; !ok {
		return fmt.Errorf("%s uses unsupported %s %q", context, label, token)
	}
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("%s %s %q is empty", context, label, token)
	}
	if strings.ContainsAny(value, "<>{};") || strings.Contains(strings.ToLower(value), "</style") {
		// A custom property value is written inside one declaration, so a
		// brace or semicolon would end it and start new CSS. Tokens are
		// values, never rules.
		return fmt.Errorf("%s %s %q contains unsafe CSS characters", context, label, token)
	}
	return nil
}

func CSS(th Theme) (string, error) {
	return css(th)
}

func PreviewCSS(th Theme) (string, error) {
	return css(th)
}

func css(th Theme) (string, error) {
	if err := ValidateTheme(th); err != nil {
		return "", err
	}
	rootTokens := darkModeTokens(th)
	var b strings.Builder
	b.WriteString("/* hive dashboard theme: ")
	b.WriteString(th.ID)
	b.WriteString(" */\n:root{\n")
	writeTokenBlock(&b, rootTokens)
	writeContributorAliases(&b)
	b.WriteString("}\nbody.light-mode{\n")
	writeTokenBlock(&b, lightModeTokens(th))
	writeContributorAliases(&b)
	b.WriteString("}\n")
	if th.Background != nil && strings.TrimSpace(th.Background.Image) != "" {
		opacity := th.Background.Opacity
		if opacity <= 0 || opacity > 1 {
			opacity = defaultBackgroundOpacity
		}
		scope := defaultString(th.Background.Scope, defaultBackgroundScope)
		pos := defaultString(th.Background.Position, defaultBackgroundPosition)
		size := defaultString(th.Background.Size, defaultBackgroundSize)
		attach := defaultString(th.Background.Attachment, defaultBackgroundAttachment)
		if scope == "page" || scope == "both" {
			b.WriteString("body{isolation:isolate;}body::before{content:\"\";position:fixed;inset:0;pointer-events:none;z-index:")
			b.WriteString(backgroundLayerZIndex)
			b.WriteString(";background-image:url(\"")
			b.WriteString(th.Background.Image)
			b.WriteString("\");background-position:")
			b.WriteString(pos)
			b.WriteString(";background-size:")
			b.WriteString(size)
			b.WriteString(";background-repeat:repeat;background-attachment:")
			b.WriteString(attach)
			b.WriteString(";opacity:")
			b.WriteString(fmt.Sprintf("%.3g", opacity))
			b.WriteString(";}\n")
		}
		if scope == "cards" || scope == "both" {
			cardOpacity := opacity * backgroundCardOpacityRatio
			b.WriteString(backgroundCardSelectors)
			b.WriteString("{position:relative;isolation:isolate;}")
			b.WriteString(backgroundCardRaisedSelectors)
			b.WriteString("{z-index:1;}")
			b.WriteString(backgroundCardBeforeSelectors)
			b.WriteString("{content:\"\";position:absolute;inset:0;pointer-events:none;z-index:")
			b.WriteString(backgroundLayerZIndex)
			b.WriteString(";border-radius:inherit;background-image:url(\"")
			b.WriteString(th.Background.Image)
			b.WriteString("\");background-repeat:repeat;opacity:")
			b.WriteString(fmt.Sprintf("%.3g", cardOpacity))
			b.WriteString(";}\n")
		}
	}
	if th.CustomCSS != "" {
		b.WriteString(th.CustomCSS)
		if !strings.HasSuffix(th.CustomCSS, "\n") {
			b.WriteByte('\n')
		}
	}
	b.WriteString(canvasCSS)
	b.WriteString(layoutGuardCSS)
	return b.String(), nil
}

func darkModeTokens(th Theme) map[string]string {
	tokens := compileTokens(th.Tokens)
	if th.Dark {
		return tokens
	}
	return deriveModeTokens(tokens, false)
}

func lightModeTokens(th Theme) map[string]string {
	if len(th.LightTokens) > 0 {
		return compileTokens(th.LightTokens)
	}
	tokens := compileTokens(th.Tokens)
	if !th.Dark {
		return tokens
	}
	return deriveModeTokens(tokens, true)
}

// ModeTokens returns th's effective token map for one mode — the same values
// theme.CSS writes under :root (dark) and body.light-mode — so surfaces that
// render the look outside the dashboard document (the Übersicht widget's
// /api/widget/skin, RFC #22969 S-51) resolve identical colours.
func ModeTokens(th Theme, light bool) map[string]string {
	if light {
		return lightModeTokens(th)
	}
	return darkModeTokens(th)
}

func deriveModeTokens(tokens map[string]string, light bool) map[string]string {
	out := cloneMap(tokens)
	accent := firstColor(tokens["--accent"], tokens["--brand"], tokens["--status-info"])
	if accent == "" {
		accent = derivedFallbackAccent
	}
	if light {
		out["--surface-0"] = mixHex(derivedLightSurface0Base, accent, derivedLightSurface0AccentRatio)
		out["--surface-1"] = mixHex(derivedLightSurface1Base, accent, derivedLightSurface1AccentRatio)
		out["--surface-2"] = mixHex(derivedLightSurface2Base, accent, derivedLightSurface2AccentRatio)
		out["--surface-3"] = mixHex(derivedLightSurface3Base, accent, derivedLightSurface3AccentRatio)
		out["--surface-terminal"] = derivedLightTerminal
		out["--line-subtle"] = mixHex(derivedLightLineSubtleBase, accent, derivedLightLineSubtleAccentRatio)
		out["--line-strong"] = mixHex(derivedLightLineStrongBase, accent, derivedLightLineStrongAccentRatio)
		out["--text"] = derivedLightText
		out["--text-muted"] = derivedLightTextMuted
		out["--text-faint"] = derivedLightTextFaint
		out["--overlay-scrim"] = derivedLightOverlayScrim
		out["--shadow-card"] = derivedLightShadowCard
		out["--shadow-raised"] = derivedLightShadowRaised
		out["--shadow-modal"] = derivedLightShadowModal
		// Dark-leaning skins carry bright label colours that wash out on the
		// light surfaces. Darken those foreground tokens until they read on
		// every light surface; --accent is left alone (it is the skin's identity).
		surfaces := []string{out["--surface-0"], out["--surface-1"], out["--surface-2"], out["--surface-3"]}
		for _, token := range lightLegibleLabelTokens {
			if value, ok := out[token]; ok {
				out[token] = legibleOnLight(value, surfaces)
			}
		}
		return out
	}
	out["--surface-0"] = mixHex(derivedDarkSurface0Base, accent, derivedDarkSurface0AccentRatio)
	out["--surface-1"] = mixHex(derivedDarkSurface1Base, accent, derivedDarkSurface1AccentRatio)
	out["--surface-2"] = mixHex(derivedDarkSurface2Base, accent, derivedDarkSurface2AccentRatio)
	out["--surface-3"] = mixHex(derivedDarkSurface3Base, accent, derivedDarkSurface3AccentRatio)
	out["--surface-terminal"] = derivedDarkTerminal
	out["--line-subtle"] = mixHex(derivedDarkLineBase, accent, derivedDarkLineSubtleAccentRatio)
	out["--line-strong"] = mixHex(derivedDarkLineBase, accent, derivedDarkLineStrongAccentRatio)
	out["--text"] = derivedDarkText
	out["--text-muted"] = derivedDarkTextMuted
	out["--text-faint"] = derivedDarkTextFaint
	out["--overlay-scrim"] = derivedDarkOverlayScrim
	out["--shadow-card"] = derivedDarkShadowCard
	out["--shadow-raised"] = derivedDarkShadowRaised
	out["--shadow-modal"] = derivedDarkShadowModal
	return out
}

// lightLegibleLabelTokens are the foreground label colours that a dark-leaning
// skin's light-mode palette must darken to stay readable on light surfaces.
var lightLegibleLabelTokens = []string{
	"--brand", "--status-ok", "--status-warn", "--status-attention",
	"--status-error", "--status-info", "--acmm-level-2", "--acmm-level-5",
}

// lightLegibleMinRatio is the WCAG AA contrast floor for label text.
const lightLegibleMinRatio = 4.5

// legibleOnLight returns color, darkened toward derivedLightText in small
// steps, until it reaches lightLegibleMinRatio against every surface. Values
// that are not hex colours are returned unchanged. If no step reaches the
// floor, derivedLightText is returned; it clears the floor on every derived
// light surface of every dark skin (TestLightLegibleFallbackMeetsFloor).
func legibleOnLight(color string, surfaces []string) string {
	if _, ok := parseHexColor(color); !ok {
		return color
	}
	const steps = 20
	for step := 0; step <= steps; step++ {
		candidate := mixHex(color, derivedLightText, float64(step)/steps)
		if minLegibilityRatio(candidate, surfaces) >= lightLegibleMinRatio {
			return candidate
		}
	}
	return derivedLightText
}

// minLegibilityRatio is the lowest WCAG contrast ratio of fg against bgs.
func minLegibilityRatio(fg string, bgs []string) float64 {
	lowest := math.Inf(1)
	for _, bg := range bgs {
		if _, ok := parseHexColor(bg); !ok {
			continue
		}
		hi, lo := legibilityLuminance(fg), legibilityLuminance(bg)
		if hi < lo {
			hi, lo = lo, hi
		}
		if ratio := (hi + 0.05) / (lo + 0.05); ratio < lowest {
			lowest = ratio
		}
	}
	return lowest
}

// legibilityLuminance is the WCAG relative luminance of a hex colour.
func legibilityLuminance(value string) float64 {
	rgb, _ := parseHexColor(value)
	channel := func(v int) float64 {
		c := float64(v) / 255
		if c <= 0.03928 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	return 0.2126*channel(rgb[0]) + 0.7152*channel(rgb[1]) + 0.0722*channel(rgb[2])
}

func firstColor(values ...string) string {
	for _, value := range values {
		value = strings.TrimSpace(value)
		if _, ok := parseHexColor(value); ok {
			return value
		}
	}
	return ""
}

func mixHex(base, accent string, accentRatio float64) string {
	br, bg, bb, ok := hexRGB(base)
	if !ok {
		return base
	}
	ar, ag, ab, ok := hexRGB(accent)
	if !ok {
		return base
	}
	if accentRatio < 0 {
		accentRatio = 0
	}
	if accentRatio > 1 {
		accentRatio = 1
	}
	// Integer fixed-point mixing. The float form
	// base*baseRatio+accent*accentRatio is exactly the expression the Go
	// spec lets a compiler contract into a fused multiply-add, and gc does
	// so on arm64 but not on amd64 — the derived light-mode colours (and
	// every ETag and skin sidecar over them) came out one channel value
	// apart depending on the CPU that built the binary. Whole per-mille
	// arithmetic cannot contract and is exact on every architecture.
	accentPermille := int(accentRatio*mixPermille + 0.5)
	mixChannel := func(base, accent int) int {
		return (base*(mixPermille-accentPermille) + accent*accentPermille + mixPermille/2) / mixPermille
	}
	return fmt.Sprintf("#%02x%02x%02x", mixChannel(br, ar), mixChannel(bg, ag), mixChannel(bb, ab))
}

// mixPermille is the fixed-point scale mixHex mixes at: one part in a
// thousand, well under the 1/255 channel granularity the result rounds to.
const mixPermille = 1000

func hexRGB(value string) (int, int, int, bool) {
	rgb, ok := parseHexColor(value)
	return rgb[0], rgb[1], rgb[2], ok
}

func parseHexColor(value string) ([3]int, bool) {
	var rgb [3]int
	value = strings.TrimSpace(value)
	if len(value) != 7 || value[0] != '#' {
		return rgb, false
	}
	for i := 0; i < 3; i++ {
		component, err := strconv.ParseUint(value[1+i*2:3+i*2], 16, 8)
		if err != nil {
			return rgb, false
		}
		rgb[i] = int(component)
	}
	return rgb, true
}

func compileTokens(tokens map[string]string) map[string]string {
	out := make(map[string]string, len(tokens)+len(legacyAliases))
	for token, value := range tokens {
		value = strings.TrimSpace(value)
		if _, deprecated := legacyAliases[token]; !deprecated {
			out[token] = value
		}
	}
	for token, value := range tokens {
		canonical, deprecated := legacyAliases[token]
		if !deprecated {
			continue
		}
		if _, canonicalSet := out[canonical]; !canonicalSet {
			out[canonical] = strings.TrimSpace(value)
		}
	}
	return out
}

func writeTokenBlock(b *strings.Builder, tokens map[string]string) {
	for _, k := range keysFor(tokens) {
		b.WriteString("  ")
		b.WriteString(k)
		b.WriteString(": ")
		b.WriteString(tokens[k])
		b.WriteString(";\n")
	}
	for _, legacy := range legacyAliasKeysFor(tokens) {
		b.WriteString("  ")
		b.WriteString(legacy)
		b.WriteString(": var(")
		b.WriteString(legacyAliases[legacy])
		b.WriteString(");\n")
	}
}

func ETag(th Theme) (string, error) {
	css, err := CSS(th)
	if err != nil {
		return "", err
	}
	return cssETag(css), nil
}

func PreviewETag(th Theme) (string, error) {
	css, err := PreviewCSS(th)
	if err != nil {
		return "", err
	}
	return cssETag(css), nil
}

func cssETag(css string) string {
	sum := sha256.Sum256([]byte(css))
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

var cssURLRe = regexp.MustCompile(`(?is)(@import\s+)(?:url\()?['"]?([^'"\)\s;]+)|url\(\s*['"]?([^'"\)]+)['"]?\s*\)`)

func SanitizeCSS(css string) (string, error) {
	if len([]byte(css)) > MaxCustomCSSBytes {
		return "", fmt.Errorf("exceeds %d bytes", MaxCustomCSSBytes)
	}
	css = strings.ReplaceAll(css, "</style", "/style")
	css = strings.ReplaceAll(css, "<", "")
	css = strings.ReplaceAll(css, ">", "")
	for _, m := range cssURLRe.FindAllStringSubmatch(css, -1) {
		raw := m[2]
		if raw == "" {
			raw = m[3]
		}
		if err := validateCSSURL(raw); err != nil {
			return "", err
		}
	}
	return css, nil
}

func ValidateBackground(bg ThemeBackground) error {
	if bg.Scope != "" && bg.Scope != "page" && bg.Scope != "cards" && bg.Scope != "both" {
		return fmt.Errorf("scope must be page, cards, or both")
	}
	if strings.TrimSpace(bg.Image) == "" {
		return nil
	}
	if len([]byte(bg.Image)) > MaxBackgroundBytes {
		return fmt.Errorf("image exceeds %d bytes", MaxBackgroundBytes)
	}
	if err := validateCSSURL(bg.Image); err != nil {
		return fmt.Errorf("image: %w", err)
	}
	if bg.Opacity < 0 || bg.Opacity > 1 {
		return fmt.Errorf("opacity must be between 0 and 1")
	}
	if bg.Attachment != "" && bg.Attachment != "fixed" && bg.Attachment != "scroll" && bg.Attachment != "local" {
		return fmt.Errorf("attachment must be fixed, scroll, or local")
	}
	return nil
}

func validateCSSURL(raw string) error {
	raw = strings.TrimSpace(strings.Trim(raw, "'\""))
	if raw == "" {
		return nil
	}
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "data:") {
		if len([]byte(raw)) > MaxBackgroundBytes {
			return fmt.Errorf("data URI exceeds %d bytes", MaxBackgroundBytes)
		}
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return fmt.Errorf("url %q must be absolute https or data URI", raw)
	}
	if u.Scheme != "https" {
		return fmt.Errorf("url %q must use https", raw)
	}
	return nil
}

func cloneMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func writeContributorAliases(b *strings.Builder) {
	b.WriteString("  --cc-bg: var(--surface-0);\n")
	b.WriteString("  --cc-bg-deep: var(--surface-1);\n")
	b.WriteString("  --cc-surface: var(--surface-2);\n")
	b.WriteString("  --cc-border: var(--line-subtle);\n")
	b.WriteString("  --cc-border-2: var(--line-strong);\n")
	b.WriteString("  --cc-text: var(--text);\n")
	b.WriteString("  --cc-text-2: var(--text);\n")
	b.WriteString("  --cc-muted: var(--text-muted);\n")
	b.WriteString("  --cc-muted-2: var(--text-muted);\n")
	b.WriteString("  --cc-code-bg: var(--surface-1);\n")
	b.WriteString("  --cc-accent: var(--accent);\n")
	b.WriteString("  --cc-accent-2: var(--status-info);\n")
	b.WriteString("  --cc-accent-fg: var(--accent);\n")
	b.WriteString("  --cc-green: var(--status-ok);\n")
	b.WriteString("  --cc-amber: var(--brand);\n")
	b.WriteString("  --cc-red: var(--status-error);\n")
	b.WriteString("  --cc-pink: var(--acmm-level-5);\n")
	b.WriteString("  --cc-purple: var(--acmm-level-5);\n")
}

func keysFor(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func legacyAliasKeysFor(tokens map[string]string) []string {
	keys := make([]string, 0, len(legacyAliases))
	for legacy, canonical := range legacyAliases {
		if _, ok := tokens[canonical]; ok {
			keys = append(keys, legacy)
		}
	}
	sort.Strings(keys)
	return keys
}

func defaultString(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return strings.TrimSpace(v)
}
