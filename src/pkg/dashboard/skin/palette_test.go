package skin

import (
	"fmt"
	"image"
	"image/color"
	"testing"
)

// paletteImage builds a synthetic image with known colour blocks, so
// dominance, order and determinism can be asserted without fixtures.
func paletteImage(w, h int, colours ...color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	if len(colours) == 0 {
		return img
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, colours[x%len(colours)])
		}
	}
	return img
}

func TestPaletteDominantColoursInOrder(t *testing.T) {
	// Three colour blocks with clearly different sizes: the palette must
	// list them most frequent first and normalise each to its block colour.
	img := paletteImage(60, 10,
		color.RGBA{R: 0xf4, G: 0xc7, B: 0x5f, A: 0xff}, // 300 pixels
		color.RGBA{R: 0xf4, G: 0xc7, B: 0x5f, A: 0xff},
		color.RGBA{R: 0x0b, G: 0x0a, B: 0x07, A: 0xff}, // 150 pixels
		color.RGBA{R: 0x33, G: 0x99, B: 0xcc, A: 0xff}, // 150 pixels
	)
	got, err := Palette(img)
	if err != nil {
		t.Fatalf("Palette: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("palette = %v, want 3 colours", got)
	}
	if got[0] != "#f4c75f" {
		t.Errorf("most frequent colour = %s, want #f4c75f", got[0])
	}
	// The two equally frequent colours order by bucket key, which is fixed,
	// so the result is deterministic across runs.
	if got[1] != "#3399cc" && got[2] != "#3399cc" {
		t.Errorf("palette = %v, want #3399cc present", got)
	}
	if got[1] != "#0b0a07" && got[2] != "#0b0a07" {
		t.Errorf("palette = %v, want #0b0a07 present", got)
	}
}

func TestPaletteBoundsSamplingAndCap(t *testing.T) {
	// A 4000x4000 image has 16M pixels; extraction must still finish by
	// sampling, and never return more than PaletteMaxColours colours.
	colours := make([]color.RGBA, PaletteMaxColours+4)
	for i := range colours {
		colours[i] = color.RGBA{R: uint8(16 * i), G: uint8(255 - 16*i), B: uint8(8 * i), A: 0xff}
	}
	img := paletteImage(4000, 4000, colours...)
	got, err := Palette(img)
	if err != nil {
		t.Fatalf("Palette: %v", err)
	}
	if len(got) > PaletteMaxColours {
		t.Fatalf("palette has %d colours, want at most %d", len(got), PaletteMaxColours)
	}
}

func TestPaletteRefusesEmptyAndTransparent(t *testing.T) {
	if _, err := Palette(nil); err == nil {
		t.Fatal("nil image accepted")
	}
	if _, err := Palette(image.NewRGBA(image.Rect(0, 0, 4, 4))); err == nil {
		t.Fatal("fully transparent image accepted; extraction must fail closed")
	}
	if _, err := Palette(image.NewRGBA(image.Rect(0, 0, 0, 0))); err == nil {
		t.Fatal("empty image accepted")
	}
}

func TestPaletteTokensDarkAndLight(t *testing.T) {
	dark := []string{"#0b0a07", "#15130d", "#241f14", "#f4c75f", "#e8e2d4", "#c0392b"}
	tokens, isDark, err := PaletteTokens(dark)
	if err != nil {
		t.Fatalf("PaletteTokens(dark): %v", err)
	}
	if !isDark {
		t.Fatal("a dark-heavy palette must read as dark mode")
	}
	if tokens["--surface-0"] != "#0b0a07" {
		t.Errorf("dark --surface-0 = %s, want the darkest colour", tokens["--surface-0"])
	}
	if tokens["--text"] != "#e8e2d4" && tokens["--text"] != "#f4c75f" {
		t.Errorf("dark --text = %s, want a light colour", tokens["--text"])
	}
	surface, _ := parseHexColour(tokens["--surface-0"])
	text, _ := parseHexColour(tokens["--text"])
	if ratio := contrastRatio(text, surface); ratio < minPaletteTextContrast {
		t.Errorf("text on surface contrast = %.2f, want at least %.2f", ratio, minPaletteTextContrast)
	}

	light := []string{"#fdfaf3", "#f0e9dc", "#d8cfc0", "#2c3e50", "#8a6d3b", "#c0392b"}
	tokens, isDark, err = PaletteTokens(light)
	if err != nil {
		t.Fatalf("PaletteTokens(light): %v", err)
	}
	if isDark {
		t.Fatal("a light-heavy palette must read as light mode")
	}
	// Mode follows the dominant (first) colour, not the mean: two dark
	// accents must not drag a light-background palette into dark mode even
	// though their WCAG luminances pull the average below 0.5.
	tokens, isDark, err = PaletteTokens([]string{"#f0e9dc", "#d8cfc0", "#c0392b", "#2c3e50", "#8a6d3b", "#fdfaf3"})
	if err != nil {
		t.Fatalf("PaletteTokens(dominant light): %v", err)
	}
	if isDark {
		t.Fatal("a palette whose dominant colour is light must read as light mode")
	}
	if tokens["--surface-0"] != "#fdfaf3" {
		t.Errorf("light --surface-0 = %s, want the lightest colour", tokens["--surface-0"])
	}
	if tokens["--text"] != "#2c3e50" {
		t.Errorf("light --text = %s, want the darkest colour", tokens["--text"])
	}
}

func TestPaletteTokensContrastFallback(t *testing.T) {
	// A palette whose extremes are both mid-grey must not ship an
	// unreadable pairing: the mapper falls back to plain white or black.
	mid := []string{"#808080", "#8a8a8a", "#757575", "#909090", "#858585", "#7a7a7a"}
	tokens, dark, err := PaletteTokens(mid)
	if err != nil {
		t.Fatalf("PaletteTokens: %v", err)
	}
	if tokens["--text"] != fallbackDarkText && tokens["--text"] != fallbackLightText {
		t.Fatalf("--text = %s, want the plain fallback for an unreadable palette", tokens["--text"])
	}
	if dark && tokens["--text"] != fallbackDarkText {
		t.Errorf("dark mode --text = %s, want %s", tokens["--text"], fallbackDarkText)
	}
}

func TestPaletteTokensNeedsDistinctColours(t *testing.T) {
	if _, _, err := PaletteTokens([]string{"#123456", "#abcdef"}); err == nil {
		t.Fatal("two colours must be refused; mapping needs at least three")
	}
	if _, _, err := PaletteTokens(nil); err == nil {
		t.Fatal("empty palette accepted")
	}
}

func TestPaletteDocumentValidates(t *testing.T) {
	palette := []string{"#0b0a07", "#15130d", "#241f14", "#f4c75f", "#e8e2d4", "#c0392b"}
	doc, err := PaletteDocument(palette, "alice")
	if err != nil {
		t.Fatalf("PaletteDocument: %v", err)
	}
	if err := Validate(doc); err != nil {
		t.Fatalf("generated document does not validate: %v", err)
	}
	if doc.Metadata.ID != "alice/from-image" {
		t.Errorf("id = %s, want alice/from-image", doc.Metadata.ID)
	}
	if doc.Spec.Theme.Base == "" {
		t.Error("starter document must name a base theme")
	}
	for _, name := range []string{"--surface-0", "--text", "--brand"} {
		if doc.Spec.Theme.Tokens[name] == "" {
			t.Errorf("starter document is missing %s", name)
		}
	}
	if _, err := PaletteDocument([]string{"#123456"}, "alice"); err == nil {
		t.Fatal("a too-small palette must be refused, not turned into a broken document")
	}
}

func TestParseHexColourForms(t *testing.T) {
	cases := map[string]rgb{
		"#f4c75f":   {0xf4, 0xc7, 0x5f},
		"#fff":      {0xff, 0xff, 0xff},
		"#0b0a07":   {0x0b, 0x0a, 0x07},
		"#deadbeef": {0xde, 0xad, 0xbe},
	}
	for raw, want := range cases {
		got, ok := parseHexColour(raw)
		if !ok || got != want {
			t.Errorf("parseHexColour(%q) = %v, %v; want %v, true", raw, got, ok, want)
		}
	}
	for _, bad := range []string{"", "#", "#zzz", "f4c75f", "#f4c7", "rgb(1,2,3)"} {
		if _, ok := parseHexColour(bad); ok {
			t.Errorf("parseHexColour(%q) accepted a non-hex value", bad)
		}
	}
	if got := (rgb{0x0b, 0x0a, 0x07}).hex(); got != "#0b0a07" {
		t.Errorf("hex() = %s, want #0b0a07", got)
	}
	if fmt.Sprint(relativeLuminance(rgb{0, 0, 0})) != "0" {
		t.Error("relativeLuminance(black) must be 0")
	}
}
