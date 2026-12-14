package skin

import (
	"strings"
	"testing"
)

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
