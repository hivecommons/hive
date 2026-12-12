package theme

import (
	"fmt"
	"math"
	"testing"
)

// TestLightLegibilityHelpersMatchContrastOracle keeps the production light-mode
// legibility helpers (legibilityLuminance, minLegibilityRatio) in step with the
// test oracle contrastRatio across a grid of colours.
func TestLightLegibilityHelpersMatchContrastOracle(t *testing.T) {
	levels := []int{0x00, 0x33, 0x66, 0x99, 0xcc, 0xff}
	var colors []string
	for _, r := range levels {
		for _, g := range levels {
			for _, b := range levels {
				colors = append(colors, fmt.Sprintf("#%02x%02x%02x", r, g, b))
			}
		}
	}
	for _, fg := range colors {
		for _, bg := range colors {
			want, ok := contrastRatio(fg, bg)
			if !ok {
				t.Fatalf("oracle rejected grid colour %s or %s", fg, bg)
			}
			got := minLegibilityRatio(fg, []string{bg})
			if math.Abs(got-want) > 1e-9 {
				t.Fatalf("minLegibilityRatio(%s, %s) = %.12f, oracle contrastRatio = %.12f", fg, bg, got, want)
			}
		}
	}
	for _, c := range colors {
		want := relativeLuminance(mustParseHex(t, c))
		if got := legibilityLuminance(c); math.Abs(got-want) > 1e-9 {
			t.Fatalf("legibilityLuminance(%s) = %.12f, oracle relativeLuminance = %.12f", c, got, want)
		}
	}
}

// TestLightLegibleFallbackMeetsFloor covers legibleOnLight's fallback: when no
// darkening step reaches the floor it returns derivedLightText, which must
// itself clear the floor on every derived light surface of every dark skin.
func TestLightLegibleFallbackMeetsFloor(t *testing.T) {
	for _, th := range Catalog() {
		if !th.Dark {
			continue
		}
		light := lightModeTokens(th)
		for _, surface := range []string{"--surface-0", "--surface-1", "--surface-2", "--surface-3"} {
			ratio, ok := contrastRatio(derivedLightText, light[surface])
			if !ok {
				t.Fatalf("%s light surface %s is not hex: %q", th.ID, surface, light[surface])
			}
			if ratio < lightLegibleMinRatio {
				t.Fatalf("%s fallback text %s contrast %.2f:1 on %s, want at least %.1f:1", th.ID, derivedLightText, ratio, light[surface], lightLegibleMinRatio)
			}
		}
	}
}

func TestLegibleOnLightDarkensBrightLabelToFloor(t *testing.T) {
	surfaces := []string{"#efe4f5", "#e4f3f4"}
	got := legibleOnLight("#ffe66d", surfaces)
	if got == "#ffe66d" {
		t.Fatalf("legibleOnLight left bright label unchanged: %s", got)
	}
	if lowest := minLegibilityRatio(got, surfaces); lowest < lightLegibleMinRatio {
		t.Fatalf("legibleOnLight(#ffe66d) = %s reaches %.2f:1, want at least %.1f:1", got, lowest, lightLegibleMinRatio)
	}
	if same := legibleOnLight("#111111", surfaces); same != "#111111" {
		t.Fatalf("legibleOnLight changed an already-legible colour: got %s", same)
	}
	if raw := legibleOnLight("not-a-colour", surfaces); raw != "not-a-colour" {
		t.Fatalf("legibleOnLight changed a non-hex value: got %s", raw)
	}
}

func mustParseHex(t *testing.T, value string) [3]int {
	t.Helper()
	rgb, ok := parseHexColor(value)
	if !ok {
		t.Fatalf("parseHexColor(%q) failed", value)
	}
	return rgb
}
