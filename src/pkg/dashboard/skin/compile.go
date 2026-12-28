package skin

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/dashboard/theme"
)

// Compiled is one skin resolved for a surface and a form factor: the CSS a
// browser injects, the layout JavaScript applies, and the chart choices the
// renderers read. The CSS is fully rendered server side from the validated
// document, so a browser never composes style values from untrusted input.
type Compiled struct {
	CSS    string
	Layout Layout
	Charts *Charts
	Digest string
}

// LayoutsByFormFactor is every layout a surface can use, resolved against
// the base block. The client keeps the map so a resize (phone to desktop)
// switches geometry without a round trip.
type LayoutsByFormFactor map[string]Layout

// Compile validates s and resolves it for one surface and form factor. A
// document that does not validate is refused; callers fall back to the
// default look rather than applying a half-valid skin.
func Compile(s *Skin, surface, formFactor string) (*Compiled, error) {
	if s == nil {
		return nil, fmt.Errorf("no skin document")
	}
	if err := Validate(s); err != nil {
		return nil, err
	}
	surface = strings.TrimSpace(surface)
	if surface == "" {
		surface = "spoke"
	}
	if !slices.Contains(layoutSurfaces, surface) {
		return nil, fmt.Errorf("surface %q is not one of %s", surface, list(layoutSurfaces, "or"))
	}
	formFactor = strings.TrimSpace(formFactor)
	if formFactor == "" {
		formFactor = "desktop"
	}
	if !slices.Contains(formFactors, formFactor) {
		return nil, fmt.Errorf("form factor %q is not one of %s", formFactor, list(formFactors, "or"))
	}
	th, err := skinTheme(s)
	if err != nil {
		return nil, err
	}
	css, err := theme.CSS(th)
	if err != nil {
		return nil, err
	}
	digest, err := Digest(s)
	if err != nil {
		return nil, err
	}
	return &Compiled{
		CSS:    css,
		Layout: ResolveLayout(s.Spec.Layouts[surface], formFactor),
		Charts: s.Spec.Charts,
		Digest: digest,
	}, nil
}

// CompileCSS renders s once and resolves every form factor. Colours and
// fonts are shared; only layout geometry differs by device.
func CompileCSS(s *Skin, surface string) (css string, layouts LayoutsByFormFactor, digest string, err error) {
	if s == nil {
		return "", nil, "", fmt.Errorf("no skin document")
	}
	if err := Validate(s); err != nil {
		return "", nil, "", err
	}
	surface = strings.TrimSpace(surface)
	if surface == "" {
		surface = "spoke"
	}
	if !slices.Contains(layoutSurfaces, surface) {
		return "", nil, "", fmt.Errorf("surface %q is not one of %s", surface, list(layoutSurfaces, "or"))
	}
	th, err := skinTheme(s)
	if err != nil {
		return "", nil, "", err
	}
	css, err = theme.CSS(th)
	if err != nil {
		return "", nil, "", err
	}
	digest, err = Digest(s)
	if err != nil {
		return "", nil, "", err
	}
	layouts = make(LayoutsByFormFactor, len(formFactors))
	for _, ff := range formFactors {
		layouts[ff] = ResolveLayout(s.Spec.Layouts[surface], ff)
	}
	return css, layouts, digest, nil
}

// skinTheme turns spec.theme and spec.feel into the theme the CSS renderer
// already owns. A built-in (no base, a complete preset in spec.theme) keeps
// exactly upstream skin.CSS bytes; a document with a base is resolved the
// same way skin.ResolvedTheme resolves it, then the feel tokens layer on top.
func skinTheme(s *Skin) (theme.Theme, error) {
	th, err := ResolvedTheme(*s)
	if err != nil {
		return theme.Theme{}, err
	}
	if strings.TrimSpace(s.Spec.Theme.Base) == "" &&
		len(s.Spec.Theme.Tokens) == 0 && len(s.Spec.Theme.LightTokens) == 0 &&
		strings.TrimSpace(s.Spec.Theme.Fonts.UI) == "" && strings.TrimSpace(s.Spec.Theme.Fonts.Mono) == "" &&
		s.Spec.Theme.Background == nil && strings.TrimSpace(s.Spec.Theme.CustomCSS) == "" {
		// A minimal document with no theme at all starts from the built-in
		// default, so Skin Studio can save before anyone picks a colour.
		th, err = ResolvedTheme(Skin{
			APIVersion: APIVersion,
			Kind:       KindSkin,
			Metadata:   Metadata{ID: BuiltinOwner + "/" + theme.DefaultDarkID, Name: s.Metadata.Name, Version: "1.0.0"},
			Spec:       Spec{Theme: ThemeSpec{Base: theme.DefaultDarkID}},
		})
		if err != nil {
			return theme.Theme{}, err
		}
	}
	th.Tokens = cloneTokens(th.Tokens)
	for k, v := range feelTokens(s.Spec.Feel) {
		th.Tokens[k] = v
	}
	th.Background = resolveBackground(th.Background, s.Spec.Assets)
	th.Name = s.Metadata.Name
	return th, nil
}

// resolveBackground turns an asset: reference into the inline data URI the
// theme renderer accepts. Validate already refused a dangling reference.
func resolveBackground(bg *theme.ThemeBackground, assets map[string]string) *theme.ThemeBackground {
	if bg == nil {
		return nil
	}
	out := *bg
	if name, ok := strings.CutPrefix(strings.TrimSpace(out.Image), "asset:"); ok {
		if data, found := assets[name]; found {
			out.Image = data
		}
	}
	return &out
}

func cloneTokens(in map[string]string) map[string]string {
	out := make(map[string]string, len(in)+24)
	for k, v := range in {
		out[k] = v
	}
	return out
}

// spacingBase is tokens.css's --sp-0..--sp-9 ladder. Density scales this
// ladder; every other spacing token aliases one of these.
var spacingBase = []string{"0px", "2px", "4px", "6px", "8px", "12px", "16px", "20px", "24px", "32px"}

// typeBase is tokens.css's --fs-2xs..--fs-3xl ladder in rem.
var typeBase = []string{"0.6", "0.68", "0.75", "0.82", "0.92", "1.05", "1.25", "1.5", "2"}

var typeTokenOrder = []string{"--fs-2xs", "--fs-xs", "--fs-sm", "--fs-base", "--fs-md", "--fs-lg", "--fs-xl", "--fs-2xl", "--fs-3xl"}

// feelTokens maps spec.feel to concrete token values. Only documented
// tokens are written, so Validate's allowlist stays authoritative.
func feelTokens(f *Feel) map[string]string {
	out := map[string]string{}
	if f == nil {
		return out
	}
	switch f.Density {
	case "compact":
		writeSpacing(out, 0.8)
	case "roomy":
		writeSpacing(out, 1.25)
	}
	switch f.Corners {
	case "sharp":
		out["--r-sm"], out["--r"], out["--r-lg"] = "0px", "2px", "4px"
	case "round":
		out["--r-sm"], out["--r"], out["--r-lg"] = "8px", "12px", "20px"
	}
	switch f.Shadows {
	case "flat":
		out["--shadow-card"], out["--shadow-raised"], out["--shadow-modal"] = "none", "none", "none"
	case "deep":
		out["--shadow-card"] = "0 2px 6px rgba(0, 0, 0, 0.35)"
		out["--shadow-raised"] = "0 10px 30px rgba(0, 0, 0, 0.55)"
		out["--shadow-modal"] = "0 26px 80px rgba(0, 0, 0, 0.65)"
	}
	switch f.Motion {
	case "none":
		out["--duration-fast"] = "0ms"
		out["--ham-move-ms"] = "0ms"
		out["--ham-move-enter-ms"] = "0ms"
		out["--ham-move-exit-ms"] = "0ms"
	case "full":
		out["--duration-fast"] = "200ms"
		out["--ham-move-ms"] = "420ms"
	}
	if f.TypeScale != 0 && f.TypeScale != 1 {
		for i, name := range typeTokenOrder {
			out[name] = scaledRem(typeBase[i], f.TypeScale)
		}
	}
	return out
}

func writeSpacing(out map[string]string, factor float64) {
	for i, v := range spacingBase {
		key := "--sp-" + strconv.Itoa(i)
		out[key] = scalePx(v, factor)
	}
}

// scalePx scales a px value and renders it without a trailing zero decimal.
func scalePx(v string, factor float64) string {
	raw := strings.TrimSuffix(strings.TrimSpace(v), "px")
	n, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return v
	}
	return trimNumber(n*factor) + "px"
}

// scaledRem multiplies a rem value and renders at most three decimals.
func scaledRem(v string, factor float64) string {
	n, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return v + "rem"
	}
	return trimNumber(n*factor) + "rem"
}

func trimNumber(n float64) string {
	return strings.TrimRight(strings.TrimRight(strconv.FormatFloat(n, 'f', 3, 64), "0"), ".")
}

// ResolveLayout returns the layout for one form factor on a surface. The
// form factor's block refines the base block: order and only replace, hide,
// collapse, pin, spans, regions and widgets merge.
func ResolveLayout(ffs FormFactorLayouts, formFactor string) Layout {
	if ffs == nil {
		return Layout{}
	}
	base := ffs["base"]
	ff := strings.TrimSpace(formFactor)
	if ff == "" || ff == "base" {
		return normalizeLayout(base)
	}
	return mergeLayouts(base, ffs[ff])
}

func mergeLayouts(base, over Layout) Layout {
	out := normalizeLayout(base)
	if len(over.Order) > 0 {
		out.Order = append([]string(nil), over.Order...)
	}
	out.Hide = unionStrings(out.Hide, over.Hide)
	out.Collapse = unionStrings(out.Collapse, over.Collapse)
	out.Pin = unionStrings(out.Pin, over.Pin)
	if over.Only {
		out.Only = true
	}
	out.Spans = mergeStringMap(out.Spans, over.Spans)
	out.Regions = mergeStringSliceMap(out.Regions, over.Regions)
	if len(over.Widgets) > 0 {
		if out.Widgets == nil {
			out.Widgets = map[string]Widget{}
		}
		for k, v := range over.Widgets {
			out.Widgets[k] = v
		}
	}
	return out
}

func normalizeLayout(l Layout) Layout {
	out := l
	out.Order = append([]string(nil), l.Order...)
	out.Hide = append([]string(nil), l.Hide...)
	out.Collapse = append([]string(nil), l.Collapse...)
	out.Pin = append([]string(nil), l.Pin...)
	out.Spans = mergeStringMap(nil, l.Spans)
	out.Regions = mergeStringSliceMap(nil, l.Regions)
	out.Widgets = mergeWidgets(nil, l.Widgets)
	return out
}

func unionStrings(a, b []string) []string {
	out := make([]string, 0, len(a)+len(b))
	seen := map[string]bool{}
	for _, v := range append(append([]string(nil), a...), b...) {
		if seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func mergeStringMap(a, b map[string]string) map[string]string {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	out := make(map[string]string, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

func mergeStringSliceMap(a, b map[string][]string) map[string][]string {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	out := make(map[string][]string, len(a)+len(b))
	for k, v := range a {
		out[k] = append([]string(nil), v...)
	}
	for k, v := range b {
		out[k] = append([]string(nil), v...)
	}
	return out
}

func mergeWidgets(a, b map[string]Widget) map[string]Widget {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	out := make(map[string]Widget, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}
