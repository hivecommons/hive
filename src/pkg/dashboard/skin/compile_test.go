package skin

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/dashboard/theme"
)

// canvasRule is the page-canvas rule every compiled skin carries: the body
// background is the skin's own surface in dark mode, so the gap behind the
// sidebar and the content cards can never fall back to a light literal.
const canvasRule = "body:not(.light-mode){background:var(--surface-0);}"

// modeSurface returns the surface-0 the compiled CSS carries for one mode, so
// the tests assert against the palette the compiler resolved rather than a
// hard-coded colour.
func modeSurface(t *testing.T, s Skin, light bool) string {
	t.Helper()
	th, err := ResolvedTheme(s)
	if err != nil {
		t.Fatalf("ResolvedTheme(%s): %v", s.Metadata.ID, err)
	}
	v := theme.ModeTokens(th, light)["--surface-0"]
	if v == "" {
		t.Fatalf("theme %s carries no --surface-0", s.Metadata.ID)
	}
	return v
}

// cssBlock returns the declarations of the first rule whose selector is
// exactly selector, or "" when the sheet has no such rule.
func cssBlock(css, selector string) string {
	at := strings.Index(css, selector+"{")
	if at < 0 {
		return ""
	}
	rest := css[at+len(selector)+1:]
	end := strings.Index(rest, "}")
	if end < 0 {
		return rest
	}
	return rest[:end]
}

// A skin that defines a dark palette gets a dark page canvas in dark mode,
// and only a dark-mode selector may carry it: the light block stays intact.
func TestCompileDarkSkinEmitsDarkCanvas(t *testing.T) {
	sk, ok := Builtin("hive/nord")
	if !ok {
		t.Fatal("hive/nord is not a built-in skin")
	}
	css, err := CSS(sk)
	if err != nil {
		t.Fatalf("CSS: %v", err)
	}
	dark := modeSurface(t, sk, false)
	light := modeSurface(t, sk, true)
	if dark == light {
		t.Fatalf("fixture is not a two-palette skin: both modes resolve --surface-0 %s", dark)
	}
	if root := cssBlock(css, ":root"); !strings.Contains(root, "--surface-0: "+dark+";") {
		t.Fatalf(":root does not carry the dark surface %s:\n%s", dark, root)
	}
	if !strings.Contains(css, canvasRule) {
		t.Fatalf("compiled CSS has no page-canvas rule %q", canvasRule)
	}
	// The rule is emitted last so equal-specificity literals in the skin's
	// custom CSS cannot outrank it.
	if canvasAt, lightAt := strings.Index(css, canvasRule), strings.Index(css, "body.light-mode{"); canvasAt < 0 || canvasAt < lightAt {
		t.Fatalf("canvas rule must follow the light-mode block (canvas %d, light %d)", canvasAt, lightAt)
	}
	// The light palette assertion stays: body.light-mode still carries the
	// light surface token the dashboard remaps to.
	if lightBlock := cssBlock(css, "body.light-mode"); !strings.Contains(lightBlock, "--surface-0: "+light+";") {
		t.Fatalf("body.light-mode does not carry the light surface %s:\n%s", light, lightBlock)
	}
}

// A one-palette skin (dark: false, light tokens only) falls back to the dark
// palette the theme derives from its tokens; its literal light body
// background must not survive into dark mode.
func TestCompileOnePaletteSkinFallsBackToDerivedCanvas(t *testing.T) {
	sk, ok := Builtin("hive/basic-view")
	if !ok {
		t.Fatal("hive/basic-view is not a built-in skin")
	}
	if sk.Spec.Theme.Dark {
		t.Fatal("fixture is not a one-palette (light-only) skin")
	}
	css, err := CSS(sk)
	if err != nil {
		t.Fatalf("CSS: %v", err)
	}
	literal := sk.Spec.Theme.Tokens["--surface-0"]
	dark := modeSurface(t, sk, false)
	if dark == literal {
		t.Fatalf("one-palette skin resolved the same surface for both modes (%s)", dark)
	}
	if root := cssBlock(css, ":root"); !strings.Contains(root, "--surface-0: "+dark+";") {
		t.Fatalf(":root does not carry the derived dark surface %s:\n%s", dark, root)
	}
	if lightBlock := cssBlock(css, "body.light-mode"); !strings.Contains(lightBlock, "--surface-0: "+literal+";") {
		t.Fatalf("body.light-mode does not keep the skin's own light surface %s:\n%s", literal, lightBlock)
	}
	if !strings.Contains(css, canvasRule) {
		t.Fatalf("compiled CSS has no page-canvas rule %q", canvasRule)
	}
	// The skin's custom CSS paints body with a literal light gradient. The
	// canvas rule is emitted after it, so the token-driven dark canvas wins
	// the cascade instead of the literal.
	literalAt := strings.Index(css, "linear-gradient(180deg, #f9fbfa, #f2f6f5)")
	canvasAt := strings.Index(css, canvasRule)
	if literalAt < 0 {
		t.Fatal("fixture custom CSS no longer paints a literal light body background")
	}
	if canvasAt < literalAt {
		t.Fatalf("canvas rule must be emitted after the skin's custom CSS (canvas %d, literal %d)", canvasAt, literalAt)
	}
}

// Compile resolves one skin for every form factor. Colours and fonts are
// one shared sheet; only layout geometry changes by device (#23003).
func TestCompilePerDeviceLayoutResolution(t *testing.T) {
	s := validSkin()
	s.Spec.Layouts["spoke"]["base"] = Layout{
		Order:    []string{"overview-section", "activity-monitor-section", "agents-section"},
		Hide:     []string{"cost-panel"},
		Collapse: []string{"faq-section"},
		Spans:    map[string]string{"activity-monitor-section": "full"},
	}
	s.Spec.Layouts["spoke"]["phone"] = Layout{
		Order: []string{"overview-section", "activity-monitor-section"},
		Only:  true,
		Hide:  []string{"debug-section"},
	}
	s.Spec.Layouts["spoke"]["tablet"] = Layout{
		Hide: []string{"cost-panel", "debug-section"},
	}
	css, layouts, _, err := CompileCSS(s, "spoke")
	if err != nil {
		t.Fatalf("CompileCSS: %v", err)
	}
	if css == "" {
		t.Fatal("CompileCSS returned empty CSS")
	}
	phone := layouts["phone"]
	if !phone.Only || len(phone.Order) != 2 || phone.Order[0] != "overview-section" {
		t.Fatalf("phone layout = %+v, want the phone order with only=true", phone)
	}
	if !contains(phone.Hide, "debug-section") || !contains(phone.Hide, "cost-panel") {
		t.Fatalf("phone hide = %v, want base and phone hidden sections merged", phone.Hide)
	}
	desktop := layouts["desktop"]
	if desktop.Only {
		t.Fatal("desktop layout must not inherit phone's only=true")
	}
	if len(desktop.Order) != 3 || desktop.Order[2] != "agents-section" {
		t.Fatalf("desktop order = %v, want the base order", desktop.Order)
	}
	if !contains(desktop.Hide, "cost-panel") {
		t.Fatalf("desktop hide = %v, want the base hidden section", desktop.Hide)
	}
	tablet := layouts["tablet"]
	if !contains(tablet.Hide, "debug-section") {
		t.Fatalf("tablet hide = %v, want the tablet block merged over base", tablet.Hide)
	}
	// One sheet for every device: colours and fonts are shared.
	for _, ff := range []string{"base", "phone", "tablet", "desktop", "wide", "tv"} {
		if _, ok := layouts[ff]; !ok {
			t.Fatalf("layouts missing %q", ff)
		}
	}
	if !strings.Contains(css, "--brand:") {
		t.Fatal("compiled CSS does not carry the skin's brand token")
	}
}

// A digest that does not match the document is refused before any CSS is
// rendered, so a damaged or edited file never reaches a browser (#23000).
func TestCompileRefusesMismatchedDigest(t *testing.T) {
	s := validSkin()
	s.Digest = "sha256:" + strings.Repeat("0", 64)
	if _, err := Compile(s, "spoke", "desktop"); err == nil {
		t.Fatal("Compile accepted a skin with a mismatched digest")
	} else {
		verr, ok := err.(*ValidationError)
		if !ok {
			t.Fatalf("Compile error is %T, want *ValidationError", err)
		}
		if !strings.Contains(verr.Error(), CodeDigest) {
			t.Fatalf("error %q does not carry %s", verr.Error(), CodeDigest)
		}
	}
}

func TestCompileFeelMapsToTokens(t *testing.T) {
	s := validSkin()
	s.Spec.Feel = &Feel{Density: "compact", Corners: "round", Shadows: "flat", Motion: "none", TypeScale: 1.25}
	compiled, err := Compile(s, "spoke", "phone")
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	for _, want := range []string{
		"--sp-6: 12.8px",       // 16px x 0.8
		"--r-lg: 20px",         // round corners
		"--shadow-card: none",  // flat shadows
		"--duration-fast: 0ms", // motion none
		"--fs-xs: 0.85rem",     // .68rem x 1.25
	} {
		if !strings.Contains(compiled.CSS, want) {
			t.Errorf("compiled CSS missing %q", want)
		}
	}
}

// A built-in skin (a wrapped theme preset) compiles to exactly the upstream
// skin.CSS bytes, so the two skin gates cannot disagree (#22993).
func TestCompileBuiltInMatchesSkinCSS(t *testing.T) {
	builtin, ok := Builtin("hive/nord")
	if !ok {
		t.Fatal("hive/nord is not a built-in skin")
	}
	want, err := CSS(builtin)
	if err != nil {
		t.Fatalf("CSS: %v", err)
	}
	got, _, _, err := CompileCSS(&builtin, "spoke")
	if err != nil {
		t.Fatalf("CompileCSS: %v", err)
	}
	if got != want {
		t.Fatal("compiled built-in CSS differs from skin.CSS")
	}
}

func TestCompileRefusesUnknownFormFactor(t *testing.T) {
	if _, err := Compile(validSkin(), "spoke", "watch"); err == nil {
		t.Fatal("Compile accepted an unknown form factor")
	}
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
