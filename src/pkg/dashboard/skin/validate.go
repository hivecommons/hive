package skin

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/dashboard/theme"
)

var (
	idRe        = regexp.MustCompile(idPattern)
	semverRe    = regexp.MustCompile(semverPattern)
	remixRe     = regexp.MustCompile(remixPattern)
	assetNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
)

// Validate returns nil for a usable skin, otherwise a *ValidationError
// listing every problem Check found.
func Validate(s *Skin) error {
	if ps := Check(s); len(ps) > 0 {
		return &ValidationError{Problems: ps}
	}
	return nil
}

// Check returns every problem with s in a stable order; nil means valid.
func Check(s *Skin) []Problem {
	if s == nil {
		s = &Skin{}
	}
	c := &checker{}
	c.document(s)
	c.metadata(s.Metadata)
	c.theme(&s.Spec)
	c.feel(s.Spec.Feel)
	c.layouts(s.Spec.Layouts)
	c.charts(s.Spec.Charts)
	c.assets(s.Spec.Assets)
	c.bundle(s)
	return c.problems
}

type checker struct {
	problems []Problem
}

func (c *checker) add(code, field, message, fix string) {
	c.problems = append(c.problems, Problem{Code: code, Field: field, Message: message, Fix: fix})
}

func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}

func (c *checker) document(s *Skin) {
	if s.APIVersion != APIVersion {
		c.add(CodeAPIVersion, "apiVersion",
			fmt.Sprintf("The apiVersion is %s, but this hive reads %s skins.", shown(s.APIVersion), APIVersion),
			"Set apiVersion to "+APIVersion+".")
	}
	switch s.Kind {
	case KindSkin:
		if s.Metadata.Layer != "" {
			c.add(CodeKindLayerOnSkin, "metadata.layer",
				fmt.Sprintf("metadata.layer is set to %s, but only a SkinLayer document names a layer.", shown(s.Metadata.Layer)),
				"Remove metadata.layer, or set kind to SkinLayer if this is a layer.")
		}
	case KindSkinLayer:
		if !slices.Contains(layerKinds, s.Metadata.Layer) {
			c.add(CodeKindLayer, "metadata.layer",
				fmt.Sprintf("A SkinLayer must name its layer in metadata.layer, but it is %s.", shown(s.Metadata.Layer)),
				"Set metadata.layer to "+list(layerKinds, "or")+".")
		}
	default:
		c.add(CodeKind, "kind",
			fmt.Sprintf("The kind is %s, but a skin document must be Skin or SkinLayer.", shown(s.Kind)),
			"Set kind to Skin.")
	}
}

func (c *checker) metadata(m Metadata) {
	switch {
	case strings.TrimSpace(m.ID) == "":
		c.add(CodeIDMissing, "metadata.id", "The skin has no id in metadata.id.",
			"Add an id in the form owner/name, for example clubanderson/honey-amp.")
	case !idRe.MatchString(m.ID):
		c.add(CodeIDFormat, "metadata.id",
			fmt.Sprintf("The id %q in metadata.id is not in the form owner/name, with an owner of 1 to 39 and a name of 2 to 48 lowercase letters, digits or dashes.", m.ID),
			"Use your GitHub login, a slash and a short lowercase name, for example clubanderson/honey-amp.")
	}
	if strings.TrimSpace(m.Name) == "" {
		c.add(CodeName, "metadata.name", "The skin has no display name in metadata.name.",
			"Add a short name people will see in the skin list, for example Honey Amp.")
	}
	if !semverRe.MatchString(m.Version) {
		c.add(CodeVersion, "metadata.version",
			fmt.Sprintf("The version in metadata.version is %s, which is not a version number like 1.2.0.", shown(m.Version)),
			"Set metadata.version to three numbers separated by dots, for example 1.0.0.")
	}
	if m.License != "" && !slices.Contains(licenses, m.License) {
		c.add(CodeLicense, "metadata.license",
			fmt.Sprintf("The license %q in metadata.license is not one Hive accepts for shared skins.", m.License),
			"Use one of "+list(licenses, "or")+".")
	}
	for i, sfc := range m.Surfaces {
		if !slices.Contains(surfaces, sfc) {
			c.add(CodeSurface, fmt.Sprintf("metadata.surfaces[%d]", i),
				fmt.Sprintf("The surface %s in metadata.surfaces is not a place a skin can apply.", shown(sfc)),
				"Use "+list(surfaces, "or")+".")
		}
	}
	if m.RemixOf != "" && !remixRe.MatchString(m.RemixOf) {
		c.add(CodeRemixOf, "metadata.remix_of",
			fmt.Sprintf("metadata.remix_of is %q, but it must name a skin and its version.", m.RemixOf),
			"Write the original skin's id, an @ and its version, for example hive/cyberpunk@1.0.0.")
	}
}

func (c *checker) theme(spec *Spec) {
	th := spec.Theme
	if th.Base != "" {
		if _, ok := theme.Builtin(th.Base); !ok {
			c.add(CodeThemeBase, "spec.theme.base",
				fmt.Sprintf("The base theme %q in spec.theme.base is not one of the built-in themes.", th.Base),
				"Pick a built-in theme such as hive, nord or cyberpunk, or remove spec.theme.base.")
		}
	}
	allow := theme.TokenAllowList()
	c.tokens("spec.theme.tokens", th.Tokens, allow)
	c.tokens("spec.theme.light_tokens", th.LightTokens, allow)
	if th.Background != nil {
		c.background(*th.Background, spec.Assets)
	}
	c.customCSS(th.CustomCSS)
}

func (c *checker) tokens(path string, tokens map[string]string, allow map[string]struct{}) {
	for _, name := range sortedKeys(tokens) {
		field := path + "." + name
		if _, ok := allow[name]; !ok {
			c.add(CodeThemeToken, field,
				fmt.Sprintf("The token %s in %s is not one a skin may set.", name, path),
				"Use a token from the dashboard token list, such as --brand or --surface-0, or remove it.")
			continue
		}
		v := tokens[name]
		if strings.TrimSpace(v) == "" || strings.ContainsAny(v, "<>{};") {
			c.add(CodeThemeTokenValue, field,
				fmt.Sprintf("The value of %s in %s is empty or contains < or >, which a style value cannot hold.", name, path),
				"Give it a plain CSS value, for example #f4c75f.")
		}
	}
}

func (c *checker) background(bg theme.ThemeBackground, assets map[string]string) {
	if name, ok := strings.CutPrefix(strings.TrimSpace(bg.Image), "asset:"); ok {
		if _, found := assets[name]; !found {
			c.add(CodeAssetMissing, "spec.theme.background.image",
				fmt.Sprintf("The background image points to the asset %q, but spec.assets has no file by that name.", name),
				"Add the file to spec.assets under that name, or point the image at an asset that exists.")
		}
		// The asset itself is checked with the other assets; keep the
		// remaining background rules (scope, opacity, attachment) in play.
		bg.Image = "data:,"
	}
	if err := theme.ValidateBackground(bg); err != nil {
		c.add(CodeThemeBackground, "spec.theme.background",
			fmt.Sprintf("The background in spec.theme.background cannot be used: %v.", err),
			"Use scope page, cards or both, an opacity between 0 and 1, attachment fixed, scroll or local, and an https, data or asset: image.")
	}
}

func (c *checker) customCSS(css string) {
	const field = "spec.theme.custom_css"
	if n := len(css); n > MaxCustomCSSBytes {
		c.add(CodeCSSSize, field,
			fmt.Sprintf("The custom CSS in %s is %s, more than the %s limit.", field, size(n), size(MaxCustomCSSBytes)),
			"Remove unused rules, or move colours into spec.theme.tokens, until it is under "+size(MaxCustomCSSBytes)+".")
		return
	}
	if _, err := theme.SanitizeCSS(css); err != nil {
		c.add(CodeCSSUnsafe, field,
			fmt.Sprintf("The custom CSS in %s cannot be used: %v.", field, err),
			"Load images and fonts only from https addresses or data URIs.")
	}
	for _, d := range deepSelectors(css, MaxSelectorDepth) {
		c.add(CodeCSSDepth, field,
			fmt.Sprintf("The selector %q in %s is %d levels deep; the limit is %d.", d.selector, field, d.depth, MaxSelectorDepth),
			fmt.Sprintf("Shorten it to at most %d parts, for example by targeting a class directly instead of its parents.", MaxSelectorDepth))
	}
}

func (c *checker) feel(f *Feel) {
	if f == nil {
		return
	}
	c.choice("spec.feel.density", f.Density, densities)
	c.choice("spec.feel.corners", f.Corners, corners)
	c.choice("spec.feel.shadows", f.Shadows, shadows)
	c.choice("spec.feel.motion", f.Motion, motions)
	c.choice("spec.feel.sound", f.Sound, sounds)
	if f.TypeScale != 0 && (f.TypeScale < MinTypeScale || f.TypeScale > MaxTypeScale) {
		c.add(CodeFeelTypeScale, "spec.feel.type_scale",
			fmt.Sprintf("The text size scale in spec.feel.type_scale is %g, outside the allowed %g to %g.", f.TypeScale, MinTypeScale, MaxTypeScale),
			fmt.Sprintf("Pick a value between %g and %g; 1.0 is the normal size.", MinTypeScale, MaxTypeScale))
	}
}

func (c *checker) choice(field, v string, allowed []string) {
	if v == "" || slices.Contains(allowed, v) {
		return
	}
	c.add(CodeFeelChoice, field,
		fmt.Sprintf("The value %q in %s is not one of the choices %s.", v, field, list(allowed, "or")),
		fmt.Sprintf("Set %s to %s, or remove it to keep the default.", field, list(allowed, "or")))
}

func (c *checker) layouts(ls Layouts) {
	for _, sfc := range sortedKeys(ls) {
		if !slices.Contains(layoutSurfaces, sfc) {
			c.add(CodeLayoutSurface, "spec.layouts."+sfc,
				fmt.Sprintf("spec.layouts has a layout for %q, which is not a surface with sections to arrange.", sfc),
				"Use "+list(layoutSurfaces, "or")+".")
			continue
		}
		for _, ff := range sortedKeys(ls[sfc]) {
			path := "spec.layouts." + sfc + "." + ff
			if !slices.Contains(formFactors, ff) {
				c.add(CodeLayoutFormFactor, path,
					fmt.Sprintf("The layout %s is for %q, which is not a screen size Hive knows.", path, ff),
					"Use "+list(formFactors, "or")+".")
				continue
			}
			c.layout(path, ls[sfc][ff])
		}
	}
}

func (c *checker) layout(path string, l Layout) {
	seen := map[string]bool{}
	for i, id := range l.Order {
		if seen[id] {
			c.add(CodeLayoutOrderDup, fmt.Sprintf("%s.order[%d]", path, i),
				fmt.Sprintf("The section %q is listed more than once in %s.order.", id, path),
				"Keep only the first mention of each section.")
		}
		seen[id] = true
	}
	for i, id := range l.Hide {
		field := fmt.Sprintf("%s.hide[%d]", path, i)
		switch {
		case slices.Contains(hideDenylist, id):
			c.add(CodeLayoutHideDenied, field,
				fmt.Sprintf("%s.hide tries to hide %q, but the overview section always shows.", path, id),
				fmt.Sprintf("Remove %q from the hide list; collapse it instead if it takes too much room.", id))
		case slices.Contains(alwaysVisible, id):
			c.add(CodeLayoutHideAlways, field,
				fmt.Sprintf("%s.hide tries to hide %q, which stays visible so people always see notices, security prompts, help and work waiting on them.", path, id),
				fmt.Sprintf("Remove %q from the hide list.", id))
		}
	}
	seenPin := map[string]bool{}
	for i, id := range l.Pin {
		field := fmt.Sprintf("%s.pin[%d]", path, i)
		switch {
		case seenPin[id]:
			c.add(CodeLayoutPinDup, field,
				fmt.Sprintf("The section %q is listed more than once in %s.pin.", id, path),
				"Keep only the first mention of each section.")
		case slices.Contains(l.Hide, id):
			c.add(CodeLayoutPinHide, field,
				fmt.Sprintf("%s both pins and hides %q, and one layout cannot do both.", path, id),
				fmt.Sprintf("Remove %q from the hide list, or from the pin list.", id))
		}
		seenPin[id] = true
	}
	for _, id := range sortedKeys(l.Spans) {
		if v := l.Spans[id]; !slices.Contains(spans, v) {
			c.add(CodeLayoutSpan, path+".spans."+id,
				fmt.Sprintf("The width %s for %s in %s.spans is not a width Hive knows.", shown(v), id, path),
				"Use "+list(spans, "or")+".")
		}
	}
	for _, r := range sortedKeys(l.Regions) {
		if !slices.Contains(regions, r) {
			c.add(CodeLayoutRegion, path+".regions."+r,
				fmt.Sprintf("%s.regions names the region %q, which no screen has.", path, r),
				"Use "+list(regions, "or")+".")
		}
	}
	c.widgets(path, l.Widgets)
}

// widgetKeyRe bounds a widget key to a section id or "<section>.<slot>".
var widgetKeyRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,63}$`)

// tileRe bounds one widget tile id.
var tileRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

func (c *checker) widgets(path string, ws map[string]Widget) {
	if len(ws) > MaxWidgetsPerLayout {
		c.add(CodeWidget, path+".widgets",
			fmt.Sprintf("%s.widgets has %d widgets, more than the limit of %d.", path, len(ws), MaxWidgetsPerLayout),
			"Remove widget choices you do not use.")
	}
	for _, key := range sortedKeys(ws) {
		field := path + ".widgets." + key
		if !widgetKeyRe.MatchString(key) {
			c.add(CodeWidget, field,
				fmt.Sprintf("The widget key %q in %s is not a section id or a section and slot.", key, path),
				"Use a dashboard section id such as overview-section, or section.slot such as overview.kpis.")
		}
		w := ws[key]
		if len(w.Tiles) > MaxTilesPerWidget {
			c.add(CodeWidget, field+".tiles",
				fmt.Sprintf("The widget %q lists %d tiles, more than the limit of %d.", key, len(w.Tiles), MaxTilesPerWidget),
				"Keep the tiles people see first and remove the rest.")
		}
		for i, tile := range w.Tiles {
			if !tileRe.MatchString(tile) {
				c.add(CodeWidget, fmt.Sprintf("%s.tiles[%d]", field, i),
					fmt.Sprintf("The tile %q in %s is not a tile id.", tile, field),
					"Use lowercase letters, digits or dashes, for example prs-open.")
			}
		}
		c.widgetChoice(field+".chart", w.Chart, chartKinds)
		c.widgetChoice(field+".range", w.Range, chartRanges)
	}
}

func (c *checker) widgetChoice(field, v string, allowed []string) {
	if v == "" || slices.Contains(allowed, v) {
		return
	}
	c.add(CodeWidgetChoice, field,
		fmt.Sprintf("The value %q in %s is not one of the choices %s.", v, field, list(allowed, "or")),
		fmt.Sprintf("Set %s to %s, or remove it.", field, list(allowed, "or")))
}

func (c *checker) charts(ch *Charts) {
	if ch == nil {
		return
	}
	for _, slot := range sortedKeys(ch.Defaults) {
		field := "spec.charts.defaults." + slot
		if !slices.Contains(chartSlots, slot) {
			c.add(CodeChart, field,
				fmt.Sprintf("The chart slot %q in spec.charts.defaults is not a slot Hive draws.", slot),
				"Use "+list(chartSlots, "or")+".")
			continue
		}
		c.widgetChoice(field, ch.Defaults[slot], chartKinds)
	}
	if len(ch.Palette) > 8 {
		c.add(CodeChartPalette, "spec.charts.palette",
			fmt.Sprintf("The chart palette lists %d tokens, more than the limit of 8.", len(ch.Palette)),
			"Keep at most eight --chart-N tokens.")
	}
	allow := theme.TokenAllowList()
	for i, tok := range ch.Palette {
		field := fmt.Sprintf("spec.charts.palette[%d]", i)
		if _, ok := allow[tok]; !ok {
			c.add(CodeChartPalette, field,
				fmt.Sprintf("The palette entry %q in %s is not a chart token a skin may set.", tok, field),
				"Use --chart-1 through --chart-8.")
		}
	}
	c.widgetChoice("spec.charts.gridlines", ch.Gridlines, chartGridlines)
	c.widgetChoice("spec.charts.curve", ch.Curve, chartCurves)
}

func (c *checker) assets(assets map[string]string) {
	if n := len(assets); n > MaxAssets {
		c.add(CodeAssetCount, "spec.assets",
			fmt.Sprintf("The skin has %d files in spec.assets, more than the limit of %d.", n, MaxAssets),
			"Remove files you do not use, or combine small icons into one SVG.")
	}
	for _, name := range sortedKeys(assets) {
		field := "spec.assets." + name
		if !assetNameRe.MatchString(name) {
			c.add(CodeAssetName, field,
				fmt.Sprintf("The asset name %q in spec.assets is not a simple file name.", name),
				"Use lowercase letters, digits, dots, dashes or underscores, for example logo.svg.")
		}
		v := assets[name]
		lower := strings.ToLower(v)
		if !(strings.HasPrefix(lower, "data:image/") || strings.HasPrefix(lower, "data:font/")) || !strings.Contains(v, ",") {
			c.add(CodeAssetKind, field,
				fmt.Sprintf("The asset %q in spec.assets is not an inline image or font.", name),
				"Embed the file as a data URI that starts with data:image/ or data:font/.")
		}
		if n := len(v); n > MaxAssetBytes {
			c.add(CodeAssetSize, field,
				fmt.Sprintf("The asset %q in spec.assets is %s, more than the %s limit for one file.", name, size(n), size(MaxAssetBytes)),
				"Compress or resize the file until it is under "+size(MaxAssetBytes)+".")
		}
	}
}

func (c *checker) bundle(s *Skin) {
	b, err := Canonical(s)
	if err != nil {
		return
	}
	if n := len(b); n > MaxBundleBytes {
		c.add(CodeBundleSize, "",
			fmt.Sprintf("The whole skin is %s, more than the %s limit.", size(n), size(MaxBundleBytes)),
			"Make the assets smaller or remove some, since they are usually most of the size.")
	}
	if s.Digest != "" {
		if digestOf(b) != s.Digest {
			c.add(CodeDigest, "digest",
				"The digest does not match the skin's contents, so the file may have been changed or damaged.",
				"Download the skin again, or remove the digest line so Hive computes a new one.")
		}
	}
}
