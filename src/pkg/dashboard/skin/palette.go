package skin

import (
	"fmt"
	"image"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/dashboard/theme"
)

// Palette extraction from an uploaded screenshot or mood board (RFC #22969
// S-56, issue #23058). Pure Go, stdlib image decoders only, no external
// service: the work is bounded by sampling a fixed maximum number of pixels
// and quantising them into a coarse histogram, so a large image costs the
// same as a small one.

const (
	// PaletteMaxColours bounds the returned palette, matching the RFC's
	// "6 to 10 colours" for a starting point. A flat image simply returns
	// fewer.
	PaletteMaxColours = 10

	// maxPaletteSamples caps how many pixels one extraction reads. Sampling
	// walks the image on a stride, so the cap holds for any input size.
	maxPaletteSamples = 1 << 16

	// paletteBucketBits quantises each channel to 4 bits (12 bits total,
	// 4096 buckets). Close colours merge before counting, which is what
	// makes the histogram a dominance measure rather than a noise measure.
	paletteBucketBits = 4

	// minPaletteBucketShare drops buckets covering less than this share of
	// the sampled pixels, so a palette is not diluted by JPEG noise.
	minPaletteBucketShare = 0.005

	// paletteAlphaThreshold ignores pixels that are mostly transparent.
	paletteAlphaThreshold = 128
)

// Palette returns the dominant colours of img, most frequent first, as
// #rrggbb strings. It never inspects more than maxPaletteSamples pixels and
// returns at most PaletteMaxColours colours; an image with fewer distinct
// quantised colours returns what exists (at least one when the image has
// any opaque pixel).
func Palette(img image.Image) ([]string, error) {
	if img == nil {
		return nil, fmt.Errorf("no image")
	}
	bounds := img.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width <= 0 || height <= 0 {
		return nil, fmt.Errorf("the image is empty")
	}
	stride := 1
	for width*height/(stride*stride) > maxPaletteSamples {
		stride++
	}
	type bucket struct {
		key     int
		count   int
		r, g, b uint64
	}
	buckets := map[int]*bucket{}
	samples := 0
	for y := bounds.Min.Y; y < bounds.Max.Y; y += stride {
		for x := bounds.Min.X; x < bounds.Max.X; x += stride {
			r32, g32, b32, a32 := img.At(x, y).RGBA()
			samples++
			if a32 < paletteAlphaThreshold<<8 {
				continue
			}
			// At() returns 16-bit values; shift to 8-bit before quantising.
			r8, g8, b8 := uint64(r32>>8), uint64(g32>>8), uint64(b32>>8)
			key := paletteKey(r8, g8, b8)
			b := buckets[key]
			if b == nil {
				b = &bucket{key: key}
				buckets[key] = b
			}
			b.count++
			b.r += r8
			b.g += g8
			b.b += b8
		}
	}
	if samples == 0 || len(buckets) == 0 {
		return nil, fmt.Errorf("the image has no visible pixels to read")
	}
	ordered := make([]*bucket, 0, len(buckets))
	for _, b := range buckets {
		if float64(b.count)/float64(samples) < minPaletteBucketShare {
			continue
		}
		ordered = append(ordered, b)
	}
	if len(ordered) == 0 {
		// Every bucket is under the share threshold (a very flat image):
		// fall back to the single most frequent bucket so extraction still
		// answers something truthful rather than nothing.
		var top *bucket
		for _, b := range buckets {
			if top == nil || b.count > top.count || (b.count == top.count && b.key < top.key) {
				top = b
			}
		}
		ordered = []*bucket{top}
	}
	// Stable order: count descending, then bucket key ascending, so the
	// same image always yields the same palette.
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].count != ordered[j].count {
			return ordered[i].count > ordered[j].count
		}
		return ordered[i].key < ordered[j].key
	})
	if len(ordered) > PaletteMaxColours {
		ordered = ordered[:PaletteMaxColours]
	}
	out := make([]string, 0, len(ordered))
	for _, b := range ordered {
		// count is a positive sample tally and the sums are bounded by 255
		// times it, so the conversion cannot overflow.
		out = append(out, hexColour(b.r/uint64(b.count), b.g/uint64(b.count), b.b/uint64(b.count))) // #nosec G115 -- bounded channel sums over a positive tally
	}
	return out, nil
}

func paletteKey(r, g, b uint64) int {
	shift := 8 - paletteBucketBits
	return int(r>>shift)<<(2*paletteBucketBits) | int(g>>shift)<<paletteBucketBits | int(b>>shift)
}

func hexColour(r, g, b uint64) string {
	return fmt.Sprintf("#%02x%02x%02x", r, g, b)
}

// ── Palette-to-token mapping ──────────────────────────────────────────

const (
	// paletteDarkThreshold decides light or dark mode from the relative
	// luminance of the palette's dominant colour. The boundary is mid-grey
	// (#808080), whose WCAG relative luminance is 0.216: the sRGB curve's
	// perceptual midpoint, not its numeric 0.5.
	paletteDarkThreshold = 0.216

	// minPaletteTextContrast is the contrast a mapped --text must reach on
	// --surface-0; below it the mapper falls back to plain white or black
	// rather than shipping an unreadable pairing.
	minPaletteTextContrast = 3.0

	fallbackDarkText  = "#ffffff"
	fallbackLightText = "#000000"
)

// PaletteTokens maps an extracted palette onto skin colour tokens by
// lightness and colourfulness: the extreme-luminance colours become
// surfaces, the most colourful mid-tone becomes the brand, and text is the
// colour furthest from the deepest surface, checked for contrast. The
// palette's first colour is treated as the dominant one — Palette returns
// most frequent first, and a screenshot's most frequent colour is its
// background — and its luminance picks light or dark mode. The second
// return value reports the dark-mode reading.
func PaletteTokens(palette []string) (map[string]string, bool, error) {
	colours := make([]rgb, 0, len(palette))
	for _, raw := range palette {
		c, ok := parseHexColour(raw)
		if !ok {
			continue
		}
		colours = append(colours, c)
	}
	if len(colours) < paletteTokenMinColours {
		return nil, false, fmt.Errorf("a palette needs at least %d distinct colours to map onto skin tokens, got %d", paletteTokenMinColours, len(colours))
	}
	allow := theme.TokenAllowList()
	tokens := map[string]string{}
	dark := relativeLuminance(colours[0]) < paletteDarkThreshold
	byLum := append([]rgb(nil), colours...)
	sort.Slice(byLum, func(i, j int) bool {
		if li, lj := relativeLuminance(byLum[i]), relativeLuminance(byLum[j]); li != lj {
			return li < lj
		}
		return byLum[i].less(byLum[j])
	})
	set := func(name, value string) {
		if _, ok := allow[name]; ok {
			tokens[name] = value
		}
	}
	if dark {
		set("--surface-0", byLum[0].hex())
		set("--surface-1", byLum[1].hex())
		set("--surface-2", byLum[2].hex())
		set("--text", byLum[len(byLum)-1].hex())
	} else {
		set("--surface-0", byLum[len(byLum)-1].hex())
		set("--surface-1", byLum[len(byLum)-2].hex())
		set("--surface-2", byLum[len(byLum)-3].hex())
		set("--text", byLum[0].hex())
	}
	// --text-muted is the colour closest to the midpoint between the base
	// surface and text, so it reads as a dimmer version of the text.
	if mid, ok := nearestLuminance(colours, midpointLuminance(byLum[0], byLum[len(byLum)-1])); ok {
		set("--text-muted", mid.hex())
	}
	// The brand is the most colourful colour that is not already the text
	// or the base surface: saturation weighted toward mid luminance.
	if brand, ok := brandColour(colours); ok {
		set("--brand", brand.hex())
	}
	// Contrast guard: an unreadable pairing is replaced with plain white or
	// black rather than shipped.
	if surface, ok := parseHexColour(tokens["--surface-0"]); ok {
		if text, ok := parseHexColour(tokens["--text"]); !ok || contrastRatio(text, surface) < minPaletteTextContrast {
			if dark {
				set("--text", fallbackDarkText)
			} else {
				set("--text", fallbackLightText)
			}
		}
	}
	return tokens, dark, nil
}

// paletteTokenMinColours is the floor for mapping: with fewer colours the
// surfaces, text and brand cannot be three different things.
const paletteTokenMinColours = 3

// PaletteDocument turns an extracted palette into a complete starter skin
// the Studio can open, tweak and save. The document is validated before it
// is returned, so a starter point can never itself be an invalid skin.
func PaletteDocument(palette []string, owner string) (*Skin, error) {
	tokens, dark, err := PaletteTokens(palette)
	if err != nil {
		return nil, err
	}
	owner = strings.TrimSpace(owner)
	if owner == "" {
		owner = "local"
	}
	base := theme.DefaultDarkID
	if !dark {
		base = theme.DefaultLightID
	}
	doc := &Skin{
		APIVersion: APIVersion,
		Kind:       KindSkin,
		Metadata: Metadata{
			ID:       owner + "/from-image",
			Name:     "From image",
			Version:  "1.0.0",
			License:  "CC-BY-4.0",
			Surfaces: []string{"spoke"},
			Author:   owner,
		},
		Spec: Spec{
			Theme: ThemeSpec{
				Base:  base,
				Theme: theme.Theme{Dark: dark, Tokens: tokens},
			},
		},
	}
	if err := Validate(doc); err != nil {
		return nil, fmt.Errorf("the palette skin did not validate: %w", err)
	}
	return doc, nil
}

// ── Colour helpers ────────────────────────────────────────────────────

// rgb is one 8-bit colour with the small amount of colour maths the mapper
// needs.
type rgb struct{ r, g, b int }

// hex renders the colour as #rrggbb. #nosec G115 -- the fields are 8-bit
// channel values, so the widening conversion cannot overflow.
func (c rgb) hex() string { return hexColour(uint64(c.r), uint64(c.g), uint64(c.b)) }

func (c rgb) less(o rgb) bool {
	if c.r != o.r {
		return c.r < o.r
	}
	if c.g != o.g {
		return c.g < o.g
	}
	return c.b < o.b
}

// parseHexColour reads #rgb, #rrggbb and #rrggbbaa (the alpha channel is
// ignored for mapping; the palette itself has no transparency by then).
func parseHexColour(raw string) (rgb, bool) {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "#") {
		return rgb{}, false
	}
	s = strings.TrimPrefix(s, "#")
	switch len(s) {
	case 3:
		var out [3]int
		for i := 0; i < 3; i++ {
			v, err := strconv.ParseInt(string(s[i])+string(s[i]), 16, 32)
			if err != nil {
				return rgb{}, false
			}
			out[i] = int(v)
		}
		return rgb{out[0], out[1], out[2]}, true
	case 6, 8:
		var out [3]int
		for i := 0; i < 3; i++ {
			v, err := strconv.ParseInt(s[2*i:2*i+2], 16, 32)
			if err != nil {
				return rgb{}, false
			}
			out[i] = int(v)
		}
		return rgb{out[0], out[1], out[2]}, true
	}
	return rgb{}, false
}

// relativeLuminance is the WCAG definition, on the sRGB gamma curve.
func relativeLuminance(c rgb) float64 {
	ch := func(v int) float64 {
		x := float64(v) / 255
		if x <= 0.03928 {
			return x / 12.92
		}
		return math.Pow((x+0.055)/1.055, 2.4)
	}
	return 0.2126*ch(c.r) + 0.7152*ch(c.g) + 0.0722*ch(c.b)
}

func midpointLuminance(a, b rgb) float64 {
	return (relativeLuminance(a) + relativeLuminance(b)) / 2
}

func nearestLuminance(colours []rgb, target float64) (rgb, bool) {
	best := rgb{}
	bestDelta := -1.0
	for _, c := range colours {
		delta := absFloat(relativeLuminance(c) - target)
		if bestDelta < 0 || delta < bestDelta {
			best, bestDelta = c, delta
		}
	}
	return best, bestDelta >= 0
}

func absFloat(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

// brandColour scores each colour by HSL saturation weighted toward mid
// luminance, then returns the best score that is neither the darkest nor
// the lightest colour (those are surfaces and text).
func brandColour(colours []rgb) (rgb, bool) {
	if len(colours) == 0 {
		return rgb{}, false
	}
	// Find the luminance extremes to exclude.
	iMin, iMax := 0, 0
	for i, c := range colours {
		if relativeLuminance(c) < relativeLuminance(colours[iMin]) {
			iMin = i
		}
		if relativeLuminance(c) > relativeLuminance(colours[iMax]) {
			iMax = i
		}
	}
	best := -1
	bestScore := -1.0
	for i, c := range colours {
		if i == iMin || i == iMax {
			continue
		}
		l := relativeLuminance(c)
		score := hslSaturation(c) * (1 - absFloat(l-0.5)*2)
		if score > bestScore {
			best, bestScore = i, score
		}
	}
	if best < 0 {
		return rgb{}, false
	}
	return colours[best], true
}

// hslSaturation is the HSL saturation of a colour, 0 to 1.
func hslSaturation(c rgb) float64 {
	r, g, b := float64(c.r)/255, float64(c.g)/255, float64(c.b)/255
	max, min := r, r
	if g > max {
		max = g
	}
	if b > max {
		max = b
	}
	if g < min {
		min = g
	}
	if b < min {
		min = b
	}
	if max == min {
		return 0
	}
	l := (max + min) / 2
	d := max - min
	if l > 0.5 {
		return d / (2 - max - min)
	}
	return d / (max + min)
}

// contrastRatio is the WCAG contrast ratio between two colours.
func contrastRatio(a, b rgb) float64 {
	la, lb := relativeLuminance(a), relativeLuminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}
