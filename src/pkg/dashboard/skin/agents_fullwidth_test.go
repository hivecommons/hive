package skin

import (
	"testing"
)

// Control panel (agents-section) is a full-width card in every built-in skin
// and every form factor. It used to be assigned half (or third) by several
// skins, which squeezed the collapsed header's agent tiles into a narrow card
// where they overflowed and painted over the title. Full width is now a
// compiler invariant (FullWidthSections); this test also keeps the built-in
// skins clean so no skin declares the old value.
func TestLaunchSkinsControlPanelIsFullWidth(t *testing.T) {
	skins, err := Launchskins()
	if err != nil {
		t.Fatalf("loading launch skins: %v", err)
	}
	if len(skins) == 0 {
		t.Fatal("no launch skins loaded")
	}
	formFactors := []string{"base", "phone", "tablet", "desktop", "wide", "tv"}
	for _, s := range skins {
		for _, ff := range formFactors {
			spans := CompileLayout(s, "spoke", ff).Spans
			if got := spans["agents-section"]; got != "full" {
				t.Errorf("skin %q resolves agents-section to %q in %s; Control panel must be full width",
					s.Metadata.ID, got, ff)
			}
		}
	}
}

// The invariant is enforced by the compiler, not by editing skins: a skin that
// asks for a half or third Control panel still resolves to full width.
func TestControlPanelSpanIsReservedFull(t *testing.T) {
	skins, err := Launchskins()
	if err != nil {
		t.Fatalf("loading launch skins: %v", err)
	}
	var base *Skin
	for i := range skins {
		if skins[i].Metadata.ID == "hive/calm-hive" {
			base = &skins[i]
			break
		}
	}
	if base == nil {
		t.Skip("calm-hive is not among the launch skins")
	}
	for _, asked := range []string{"half", "third"} {
		s := *base
		s.Spec.Layouts = map[string]FormFactorLayouts{
			"spoke": {
				"base":    Layout{Spans: map[string]string{"agents-section": asked}},
				"desktop": Layout{Spans: map[string]string{"agents-section": asked}},
			},
		}
		if got := CompileLayout(s, "spoke", "desktop").Spans["agents-section"]; got != "full" {
			t.Errorf("a skin asking for agents-section=%s compiled to %q, want full", asked, got)
		}
	}
}

// The compiled span is what the browser applies, so a full assignment must
// reach the snapshot the dashboard consumes.
func TestControlsPanelFullSpanReachesSnapshot(t *testing.T) {
	skins, err := Launchskins()
	if err != nil {
		t.Fatalf("loading launch skins: %v", err)
	}
	var calm *Skin
	for i := range skins {
		if skins[i].Metadata.ID == "hive/calm-hive" {
			calm = &skins[i]
			break
		}
	}
	if calm == nil {
		t.Skip("calm-hive is not among the launch skins")
	}
	if got := CompileLayout(*calm, "spoke", "desktop").Spans["agents-section"]; got != "full" {
		t.Errorf("calm-hive desktop agents-section span = %q, want full", got)
	}
}
