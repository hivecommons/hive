// Package skin is the source of truth for Hive skins (RFC #22969, ADR-0102):
// the document types, Validate with coded plain-language problems, Digest
// over canonical JSON, and SchemaJSON, which `go generate` writes to
// skin.schema.json for browsers and hivecommons/docs. Spoke and hub always
// re-validate in Go; the schema is a convenience, not the gate.
//
// spec.theme is exactly today's theme.Theme (plus an optional base preset),
// so the theme package keeps owning tokens, fonts, backgrounds and CSS
// sanitising. This package adds nothing visible on its own (gate G1).
package skin

//go:generate go run ./gen -out skin.schema.json

import (
	"github.com/hivecommons/hive/pkg/dashboard/theme"
)

// APIVersion is the only apiVersion this hive reads.
const APIVersion = "skins.hivecommons.dev/v1"

// Document kinds.
const (
	KindSkin      = "Skin"
	KindSkinLayer = "SkinLayer"
)

// Limits from ADR-0102. Custom CSS and per-asset caps reuse the theme
// package's limits so a theme and a skin can never disagree.
const (
	MaxBundleBytes    = 1 << 20
	MaxCustomCSSBytes = theme.MaxCustomCSSBytes
	MaxAssets         = 16
	MaxAssetBytes     = theme.MaxBackgroundBytes
	MaxSelectorDepth  = 4
	MinTypeScale      = 0.85
	MaxTypeScale      = 1.4
)

const (
	idCore        = `[a-z0-9-]{1,39}/[a-z0-9-]{2,48}`
	semverCore    = `(0|[1-9][0-9]*)[.](0|[1-9][0-9]*)[.](0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?([+][0-9A-Za-z.-]+)?`
	idPattern     = `^` + idCore + `$`
	semverPattern = `^` + semverCore + `$`
	remixPattern  = `^` + idCore + `@` + semverCore + `$`
	digestPattern = `^sha256:[0-9a-f]{64}$`
)

var (
	kinds          = []string{KindSkin, KindSkinLayer}
	layerKinds     = []string{"gate", "experience"}
	licenses       = []string{"CC-BY-4.0", "CC-BY-SA-4.0", "CC0-1.0", "MIT", "Apache-2.0"}
	surfaces       = []string{"spoke", "hub", "contributor", "widget"}
	layoutSurfaces = []string{"spoke", "hub", "contributor"}
	formFactors    = []string{"base", "phone", "tablet", "desktop", "wide", "tv"}
	spans          = []string{"full", "half", "third"}
	regions        = []string{"main", "aside", "ticker"}
	densities      = []string{"compact", "cozy", "roomy"}
	corners        = []string{"sharp", "soft", "round"}
	shadows        = []string{"flat", "soft", "deep"}
	motions        = []string{"none", "subtle", "full"}
	sounds         = []string{"off", "default"}
	// chartKinds lists every chart kind js/charts.js renders (RFC #22969
	// S-12: the twelve kinds) plus table, the data-table-only view the skin
	// menu offers. skin.ChartKindNames mirrors this list to the browser
	// registry; the drift test keeps the two from parting.
	chartKinds     = []string{"sparkline", "line", "area", "bars", "step", "stacked-bar", "bar", "donut", "treemap", "arc", "number", "heat-strip", "table"}
	chartSlots     = []string{"series", "share", "gauge", "distribution"}
	chartRanges    = []string{"24h", "7d", "14d", "30d"}
	chartGridlines = []string{"none", "subtle", "strong"}
	chartCurves    = []string{"linear", "monotone", "step"}
)

// MaxWidgetsPerLayout bounds how many widget choices one layout may carry.
const MaxWidgetsPerLayout = 16

// MaxTilesPerWidget bounds a widget's tile list.
const MaxTilesPerWidget = 12

// hideDenylist mirrors DASHBOARD_HIDE_DENYLIST in static-src/js/layout.js:
// sections no skin or viewer may hide.
var hideDenylist = []string{"overview-section"}

// alwaysVisible lists the dashboard ids the RFC keeps on screen whatever the
// layers say: notices, security and auth banners, upgrade prompts, help and
// rows waiting on the viewer. A skin's hide list may not name them.
var alwaysVisible = []string{
	"dash-notices",
	"system-alerts-banner",
	"gh-auth-banner",
	"gh-app-install-banner",
	"writeback-banners",
	"repos-needs-human",
	"spoke-upgrade-btn",
	"oc-navbar-upgrade",
	"oc-help-menu",
}

// Skin is one skin or skin layer document. YAML is for authoring, canonical
// JSON (see Canonical) for the wire.
type Skin struct {
	APIVersion string   `json:"apiVersion" yaml:"apiVersion"`
	Kind       string   `json:"kind" yaml:"kind"`
	Metadata   Metadata `json:"metadata" yaml:"metadata"`
	Spec       Spec     `json:"spec" yaml:"spec"`
	// Digest, when present, is the sha256 of the canonical JSON without
	// this field. Validate refuses a skin whose digest does not match.
	Digest string `json:"digest,omitempty" yaml:"digest,omitempty"`
}

// Metadata identifies a skin and describes where it may apply.
type Metadata struct {
	ID          string    `json:"id" yaml:"id"`
	Name        string    `json:"name" yaml:"name"`
	Version     string    `json:"version" yaml:"version"`
	Description string    `json:"description,omitempty" yaml:"description,omitempty"`
	Author      string    `json:"author,omitempty" yaml:"author,omitempty"`
	License     string    `json:"license,omitempty" yaml:"license,omitempty"`
	Tags        []string  `json:"tags,omitempty" yaml:"tags,omitempty"`
	Surfaces    []string  `json:"surfaces,omitempty" yaml:"surfaces,omitempty"`
	Layer       string    `json:"layer,omitempty" yaml:"layer,omitempty"`
	Requires    *Requires `json:"requires,omitempty" yaml:"requires,omitempty"`
	RemixOf     string    `json:"remix_of,omitempty" yaml:"remix_of,omitempty"`
}

// Requires states the hive and skin API versions a skin needs.
type Requires struct {
	Hive    string `json:"hive,omitempty" yaml:"hive,omitempty"`
	SkinAPI int    `json:"skin_api,omitempty" yaml:"skin_api,omitempty"`
}

// Spec is everything a skin changes.
type Spec struct {
	Theme   ThemeSpec         `json:"theme" yaml:"theme"`
	Feel    *Feel             `json:"feel,omitempty" yaml:"feel,omitempty"`
	Layouts Layouts           `json:"layouts,omitempty" yaml:"layouts,omitempty"`
	Charts  *Charts           `json:"charts,omitempty" yaml:"charts,omitempty"`
	Assets  map[string]string `json:"assets,omitempty" yaml:"assets,omitempty"`
}

// ThemeSpec is today's theme.Theme with an optional built-in preset to start
// from, so every existing preset is already a valid spec.theme.
type ThemeSpec struct {
	Base        string `json:"base,omitempty" yaml:"base,omitempty"`
	theme.Theme `yaml:",inline"`
}

// Feel maps to spacing, radius, shadow, motion and type-size tokens.
type Feel struct {
	Density   string  `json:"density,omitempty" yaml:"density,omitempty"`
	Corners   string  `json:"corners,omitempty" yaml:"corners,omitempty"`
	Shadows   string  `json:"shadows,omitempty" yaml:"shadows,omitempty"`
	Motion    string  `json:"motion,omitempty" yaml:"motion,omitempty"`
	Sound     string  `json:"sound,omitempty" yaml:"sound,omitempty"`
	TypeScale float64 `json:"type_scale,omitempty" yaml:"type_scale,omitempty"`
}

// Layouts maps a surface (spoke, hub, contributor) to its per-form-factor
// layouts.
type Layouts map[string]FormFactorLayouts

// FormFactorLayouts maps base, phone, tablet, desktop, wide or tv to a
// layout. base applies everywhere; a form-factor block refines it.
type FormFactorLayouts map[string]Layout

// Layout arranges dashboard sections. order lists sections first; the rest
// keep template order unless only is true.
type Layout struct {
	Order    []string `json:"order,omitempty" yaml:"order,omitempty"`
	Hide     []string `json:"hide,omitempty" yaml:"hide,omitempty"`
	Collapse []string `json:"collapse,omitempty" yaml:"collapse,omitempty"`
	Only     bool     `json:"only,omitempty" yaml:"only,omitempty"`
	// Pin lists sections the skin keeps on screen past the experience
	// layer's level and tier matrix, so a skin that leads with a section
	// (basic-view leads with customers) shows it on every tier. It is
	// presentation only: the role and feature gates still decide whether a
	// pinned section's data is served at all.
	Pin     []string            `json:"pin,omitempty" yaml:"pin,omitempty"`
	Spans   map[string]string   `json:"spans,omitempty" yaml:"spans,omitempty"`
	Regions map[string][]string `json:"regions,omitempty" yaml:"regions,omitempty"`
	// Widgets picks the widgets a section shows, keyed by section or
	// "<section>.<slot>" (for example overview.kpis). It is presentation
	// only: a widget choice never changes what an agent may do.
	Widgets map[string]Widget `json:"widgets,omitempty" yaml:"widgets,omitempty"`
}

// Widget is one bounded widget choice inside a layout.
type Widget struct {
	Tiles []string `json:"tiles,omitempty" yaml:"tiles,omitempty"`
	Chart string   `json:"chart,omitempty" yaml:"chart,omitempty"`
	Range string   `json:"range,omitempty" yaml:"range,omitempty"`
}

// Charts is a skin's chart styling: which chart each generic slot uses, the
// token palette those charts draw from, and gridline/curve choices.
type Charts struct {
	Defaults  map[string]string `json:"defaults,omitempty" yaml:"defaults,omitempty"`
	Palette   []string          `json:"palette,omitempty" yaml:"palette,omitempty"`
	Gridlines string            `json:"gridlines,omitempty" yaml:"gridlines,omitempty"`
	Curve     string            `json:"curve,omitempty" yaml:"curve,omitempty"`
}
