package skin

import (
	"fmt"
	"strings"
)

// Stable validation codes. A code never changes meaning once released; new
// rules get new codes.
const (
	CodeAPIVersion       = "SKIN-API-001"
	CodeKind             = "SKIN-KIND-001"
	CodeKindLayer        = "SKIN-KIND-002"
	CodeKindLayerOnSkin  = "SKIN-KIND-003"
	CodeIDMissing        = "SKIN-ID-001"
	CodeIDFormat         = "SKIN-ID-002"
	CodeName             = "SKIN-META-001"
	CodeVersion          = "SKIN-META-002"
	CodeLicense          = "SKIN-META-003"
	CodeSurface          = "SKIN-META-004"
	CodeRemixOf          = "SKIN-META-005"
	CodeThemeToken       = "SKIN-THEME-001" // #nosec G101 -- a validation message code, not a credential
	CodeThemeTokenValue  = "SKIN-THEME-002" // #nosec G101 -- a validation message code, not a credential
	CodeThemeBackground  = "SKIN-THEME-003"
	CodeThemeBase        = "SKIN-THEME-004"
	CodeCSSSize          = "SKIN-CSS-001"
	CodeCSSDepth         = "SKIN-CSS-002"
	CodeCSSUnsafe        = "SKIN-CSS-003"
	CodeLayoutSurface    = "SKIN-LAYOUT-001"
	CodeLayoutFormFactor = "SKIN-LAYOUT-002"
	CodeLayoutHideDenied = "SKIN-LAYOUT-003"
	CodeLayoutHideAlways = "SKIN-LAYOUT-004"
	CodeLayoutSpan       = "SKIN-LAYOUT-005"
	CodeLayoutOrderDup   = "SKIN-LAYOUT-006"
	CodeLayoutRegion     = "SKIN-LAYOUT-007"
	CodeLayoutPinDup     = "SKIN-LAYOUT-008"
	CodeLayoutPinHide    = "SKIN-LAYOUT-009"
	CodeWidget           = "SKIN-WIDGET-001"
	CodeWidgetChoice     = "SKIN-WIDGET-002"
	CodeChart            = "SKIN-CHART-001"
	CodeChartPalette     = "SKIN-CHART-002"
	CodeFeelChoice       = "SKIN-FEEL-001"
	CodeFeelTypeScale    = "SKIN-FEEL-002"
	CodeAssetCount       = "SKIN-ASSET-001"
	CodeAssetSize        = "SKIN-ASSET-002"
	CodeAssetName        = "SKIN-ASSET-003"
	CodeAssetKind        = "SKIN-ASSET-004"
	CodeAssetMissing     = "SKIN-ASSET-005"
	CodeBundleSize       = "SKIN-BUNDLE-001"
	CodeDigest           = "SKIN-DIGEST-001"
)

// Rule is one entry in the validation catalogue.
type Rule struct {
	Code    string `json:"code"`
	Field   string `json:"field"`
	Summary string `json:"summary"`
}

var catalogue = []Rule{
	{CodeAPIVersion, "apiVersion", "apiVersion must be " + APIVersion + "."},
	{CodeKind, "kind", "kind must be Skin or SkinLayer."},
	{CodeKindLayer, "metadata.layer", "A SkinLayer must name its layer: gate or experience."},
	{CodeKindLayerOnSkin, "metadata.layer", "Only a SkinLayer may set metadata.layer."},
	{CodeIDMissing, "metadata.id", "Every skin needs an id."},
	{CodeIDFormat, "metadata.id", "The id is owner/name: 1 to 39 then 2 to 48 lowercase letters, digits or dashes."},
	{CodeName, "metadata.name", "Every skin needs a display name."},
	{CodeVersion, "metadata.version", "The version is a semantic version such as 1.2.0."},
	{CodeLicense, "metadata.license", "The license is one of " + list(licenses, "or") + "."},
	{CodeSurface, "metadata.surfaces", "Each surface is one of " + list(surfaces, "or") + "."},
	{CodeRemixOf, "metadata.remix_of", "remix_of names a skin and version, such as hive/cyberpunk@1.0.0."},
	{CodeThemeToken, "spec.theme.tokens", "Only tokens on the dashboard token list may be set."},
	{CodeThemeTokenValue, "spec.theme.tokens", "Token values are non-empty and cannot contain <, >, braces or semicolons."},
	{CodeThemeBackground, "spec.theme.background", "The background follows the theme background rules."},
	{CodeThemeBase, "spec.theme.base", "base names a built-in theme."},
	{CodeCSSSize, "spec.theme.custom_css", "Custom CSS is at most 32 KiB."},
	{CodeCSSDepth, "spec.theme.custom_css", "Selectors are at most 4 levels deep."},
	{CodeCSSUnsafe, "spec.theme.custom_css", "Custom CSS loads only https and data addresses."},
	{CodeLayoutSurface, "spec.layouts", "Layouts exist for " + list(layoutSurfaces, "and") + " only."},
	{CodeLayoutFormFactor, "spec.layouts", "Layouts are for " + list(formFactors, "or") + "."},
	{CodeLayoutHideDenied, "spec.layouts", "The overview section cannot be hidden."},
	{CodeLayoutHideAlways, "spec.layouts", "Always-visible items cannot be hidden."},
	{CodeLayoutSpan, "spec.layouts", "A span is " + list(spans, "or") + "."},
	{CodeLayoutOrderDup, "spec.layouts", "A section appears in order at most once."},
	{CodeLayoutRegion, "spec.layouts", "Regions are " + list(regions, "or") + "."},
	{CodeLayoutPinDup, "spec.layouts", "A section appears in pin at most once."},
	{CodeLayoutPinHide, "spec.layouts", "A section cannot be both pinned and hidden in one layout."},
	{CodeWidget, "spec.layouts", "Widget choices name a widget key and at most " + fmt.Sprint(MaxWidgetsPerLayout) + " widgets."},
	{CodeWidgetChoice, "spec.layouts", "Widget charts and ranges use the listed choices."},
	{CodeChart, "spec.charts", "Chart defaults, gridlines and curve use the listed choices."},
	{CodeChartPalette, "spec.charts.palette", "The chart palette names --chart-N tokens, at most 8."},
	{CodeFeelChoice, "spec.feel", "Each feel setting uses one of its listed choices."},
	{CodeFeelTypeScale, "spec.feel.type_scale", "type_scale is between 0.85 and 1.4."},
	{CodeAssetCount, "spec.assets", "A skin carries at most 16 assets."},
	{CodeAssetSize, "spec.assets", "Each asset is at most 256 KiB."},
	{CodeAssetName, "spec.assets", "Asset names are simple lowercase file names."},
	{CodeAssetKind, "spec.assets", "Assets are inline image or font data URIs."},
	{CodeAssetMissing, "spec.theme.background.image", "An asset: reference names a file in spec.assets."},
	{CodeBundleSize, "", "The whole skin is at most 1 MiB."},
	{CodeDigest, "digest", "A digest, when present, matches the skin's contents."},
}

// Catalogue returns every validation rule, one per code.
func Catalogue() []Rule {
	return append([]Rule(nil), catalogue...)
}

func catalogued(code string) bool {
	for _, r := range catalogue {
		if r.Code == code {
			return true
		}
	}
	return false
}

// Problem is one validation result: a stable code, the field it concerns,
// one plain sentence and a suggested fix.
type Problem struct {
	Code    string `json:"code"`
	Field   string `json:"field,omitempty"`
	Message string `json:"message"`
	Fix     string `json:"fix"`
}

func (p Problem) String() string {
	return p.Code + " " + p.Message + " Fix: " + p.Fix
}

// ValidationError carries every problem Validate found.
type ValidationError struct {
	Problems []Problem
}

func (e *ValidationError) Error() string {
	parts := make([]string, len(e.Problems))
	for i, p := range e.Problems {
		parts[i] = p.String()
	}
	return strings.Join(parts, "\n")
}

// list renders choices for people: "a, b or c".
func list(items []string, conj string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " " + conj + " " + items[len(items)-1]
}

// shown quotes a value for a message, or says it is empty.
func shown(v string) string {
	if strings.TrimSpace(v) == "" {
		return "empty"
	}
	return fmt.Sprintf("%q", v)
}

// size renders a byte count as bytes, KiB or MiB.
func size(n int) string {
	var s string
	switch {
	case n >= 1<<20:
		s = fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		s = fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d bytes", n)
	}
	return strings.Replace(s, ".0 ", " ", 1)
}
