package skin

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"gopkg.in/yaml.v3"
)

// launchSkinCount is the size of the authored launch collection (S-47's four
// characterful skins, S-48's eight range skins, the TV wallboard, the four
// radical default skins, the customer-first basic view and the first-time skin).
const launchSkinCount = 18

// Every launch skin must load, validate, carry a digest that round-trips,
// and compile the CSS a viewer would be served.
func TestLaunchskinsValidateDigestAndCSS(t *testing.T) {
	skins, err := Launchskins()
	if err != nil {
		t.Fatalf("Launchskins: %v", err)
	}
	if len(skins) != launchSkinCount {
		t.Fatalf("Launchskins returned %d skins, want %d", len(skins), launchSkinCount)
	}
	seen := map[string]bool{}
	for _, sk := range skins {
		id := sk.Metadata.ID
		if seen[id] {
			t.Errorf("duplicate launch skin %s", id)
		}
		seen[id] = true
		if err := Validate(&sk); err != nil {
			t.Errorf("%s does not validate: %v", id, err)
		}
		d, err := Digest(&sk)
		if err != nil || d != sk.Digest {
			t.Errorf("%s digest %q, recomputed %q (%v)", id, sk.Digest, d, err)
		}
		css, err := CSS(sk)
		if err != nil {
			t.Errorf("%s CSS: %v", id, err)
			continue
		}
		if strings.TrimSpace(css) == "" {
			t.Errorf("%s compiled to empty CSS", id)
		}
	}
}

// The digest of a launch skin is stable across loads: the same embedded
// bytes always produce the same document and the same digest.
func TestLaunchskinsDigestStableAcrossLoads(t *testing.T) {
	first, err := Launchskins()
	if err != nil {
		t.Fatalf("Launchskins: %v", err)
	}
	again, err := Launchskins()
	if err != nil {
		t.Fatalf("Launchskins again: %v", err)
	}
	digests := map[string]string{}
	for _, sk := range first {
		digests[sk.Metadata.ID] = sk.Digest
	}
	for _, sk := range again {
		if digests[sk.Metadata.ID] != sk.Digest {
			t.Errorf("%s digest changed between loads: %q then %q", sk.Metadata.ID, digests[sk.Metadata.ID], sk.Digest)
		}
	}
}

// Launch skins resolve through Builtin like the wrapped presets: full id,
// pinned version and bare slug, with other versions and owners refused.
func TestBuiltinResolvesLaunchskins(t *testing.T) {
	for _, ref := range []string{"hive/mixtape-2000", "hive/mixtape-2000@1.0.0", "mixtape-2000"} {
		sk, ok := Builtin(ref)
		if !ok || sk.Metadata.ID != "hive/mixtape-2000" {
			t.Errorf("Builtin(%q) = %q, %v; want hive/mixtape-2000", ref, sk.Metadata.ID, ok)
		}
		if ok && sk.Digest == "" {
			t.Errorf("Builtin(%q) carried no digest", ref)
		}
	}
	if sk, ok := Builtin(" hive/wallboard "); !ok || sk.Metadata.ID != WallboardID {
		t.Errorf("Builtin(\" hive/wallboard \") = %q, %v; want %s", sk.Metadata.ID, ok, WallboardID)
	}
	if WallboardID != "hive/wallboard" {
		t.Errorf("WallboardID = %q, want hive/wallboard", WallboardID)
	}
	for _, ref := range []string{"hive/mixtape-2000@2.0.0", "someone/mixtape-2000", "hive/absent-skin"} {
		if _, ok := Builtin(ref); ok {
			t.Errorf("Builtin(%q) resolved, want not found", ref)
		}
	}
}

// Builtins serves the launch collection beside the presets, sorted by id,
// and every launch entry carries the built-in licence metadata.
func TestBuiltinsIncludeLaunchskins(t *testing.T) {
	skins, err := Builtins()
	if err != nil {
		t.Fatalf("Builtins: %v", err)
	}
	launch, err := Launchskins()
	if err != nil {
		t.Fatalf("Launchskins: %v", err)
	}
	have := map[string]Skin{}
	for _, sk := range skins {
		have[sk.Metadata.ID] = sk
	}
	for _, sk := range launch {
		got, ok := have[sk.Metadata.ID]
		if !ok {
			t.Errorf("%s missing from Builtins", sk.Metadata.ID)
			continue
		}
		if got.Digest != sk.Digest {
			t.Errorf("%s digest differs between Launchskins and Builtins", sk.Metadata.ID)
		}
		if got.Metadata.License != BuiltinLicense {
			t.Errorf("%s licence %q, want %s", sk.Metadata.ID, got.Metadata.License, BuiltinLicense)
		}
		if got.Metadata.Author == "" || got.Metadata.Description == "" {
			t.Errorf("%s has no author or description", sk.Metadata.ID)
		}
	}
	for i := 1; i < len(skins); i++ {
		if skins[i-1].Metadata.ID > skins[i].Metadata.ID {
			t.Fatalf("Builtins not sorted by id: %s after %s", skins[i].Metadata.ID, skins[i-1].Metadata.ID)
		}
	}
}

// Each launch skin keeps its own look: no two share a page-and-brand pair,
// every one states its UI stack, and the characterful four each strike a
// different density-and-motion feel.
func TestLaunchskinsAreDistinct(t *testing.T) {
	skins, err := Launchskins()
	if err != nil {
		t.Fatalf("Launchskins: %v", err)
	}
	palettes := map[string]string{}
	for _, sk := range skins {
		tok := sk.Spec.Theme.Tokens
		pair := tok["--surface-0"] + " " + tok["--brand"]
		if prev := palettes[pair]; prev != "" {
			t.Errorf("%s and %s share the page-and-brand palette %q", prev, sk.Metadata.ID, pair)
		}
		palettes[pair] = sk.Metadata.ID
		if tok["--font-ui"] == "" {
			t.Errorf("%s sets no --font-ui", sk.Metadata.ID)
		}
	}
	characterful := []string{"hive/mixtape-2000", "hive/boomstick-96", "hive/neon-coast", "hive/laserdisc-quest"}
	feels := map[string]string{}
	for _, id := range characterful {
		sk, ok := Builtin(id)
		if !ok {
			t.Fatalf("%s missing", id)
		}
		f := sk.Spec.Feel
		if f == nil {
			t.Fatalf("%s has no feel", id)
		}
		key := f.Density + "/" + f.Corners + "/" + f.Shadows + "/" + f.Motion
		if prev := feels[key]; prev != "" {
			t.Errorf("%s and %s share the feel %s", prev, id, key)
		}
		feels[key] = id
	}
}

// The chart and widget blocks follow the look-layer document format: chart
// kinds, slots, ranges, gridlines, curves, palette tokens and widget keys
// all inside the enums the look layer compiles. The skin struct does not
// carry them until that layer lands, so this reads the raw YAML; once the
// fields parse, Validate owns this and the test still passes.
func TestLaunchskinChartsAndWidgetsFollowLookLayer(t *testing.T) {
	// The enums live in one place, skin.go, so the test cannot drift from
	// Validate's own chart-kind, slot, range, gridline and curve lists.
	kindSet := stringSet(chartKinds)
	slotSet := stringSet(chartSlots)
	rangeSet := stringSet(chartRanges)
	gridlineSet := stringSet(chartGridlines)
	curveSet := stringSet(chartCurves)
	widgetKeyRe := regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,63}$`)
	chartTokenRe := regexp.MustCompile(`^--chart-[1-8]$`)

	entries, err := embeddedLaunch.ReadDir("launch")
	if err != nil {
		t.Fatalf("read launch dir: %v", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".yaml") {
			continue
		}
		b, err := embeddedLaunch.ReadFile("launch/" + name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		var doc map[string]any
		if err := yaml.Unmarshal(b, &doc); err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		spec, _ := doc["spec"].(map[string]any)
		if spec == nil {
			t.Fatalf("%s has no spec", name)
		}
		if ch, ok := spec["charts"].(map[string]any); ok {
			if defs, ok := ch["defaults"].(map[string]any); ok {
				for slot, kind := range defs {
					if !slotSet[slot] {
						t.Errorf("%s charts.defaults slot %q is not a look-layer slot", name, slot)
					}
					if s, _ := kind.(string); !kindSet[s] {
						t.Errorf("%s charts.defaults.%s = %q is not a look-layer chart kind", name, slot, s)
					}
				}
			}
			if pal, ok := ch["palette"].([]any); ok {
				if len(pal) > 8 {
					t.Errorf("%s charts.palette lists %d tokens, want at most 8", name, len(pal))
				}
				for _, tok := range pal {
					if s, _ := tok.(string); !chartTokenRe.MatchString(s) {
						t.Errorf("%s charts.palette entry %q is not a --chart-N token", name, s)
					}
				}
			}
			if s, _ := ch["gridlines"].(string); s != "" && !gridlineSet[s] {
				t.Errorf("%s charts.gridlines = %q is not a look-layer choice", name, s)
			}
			if s, _ := ch["curve"].(string); s != "" && !curveSet[s] {
				t.Errorf("%s charts.curve = %q is not a look-layer choice", name, s)
			}
		}
		layouts, _ := spec["layouts"].(map[string]any)
		for surface, ffs := range layouts {
			if surface != "spoke" && surface != "hub" && surface != "contributor" {
				t.Errorf("%s layouts surface %q is not a layout surface", name, surface)
			}
			ffMap, _ := ffs.(map[string]any)
			for ff, l := range ffMap {
				layout, _ := l.(map[string]any)
				if layout == nil {
					continue
				}
				widgets, _ := layout["widgets"].(map[string]any)
				for key, w := range widgets {
					if !widgetKeyRe.MatchString(key) {
						t.Errorf("%s layouts.%s.%s widget key %q is not a section or section.slot", name, surface, ff, key)
					}
					widget, _ := w.(map[string]any)
					if s, _ := widget["chart"].(string); s != "" && !kindSet[s] {
						t.Errorf("%s layouts.%s.%s widgets.%s chart %q is not a look-layer chart kind", name, surface, ff, key, s)
					}
					if s, _ := widget["range"].(string); s != "" && !rangeSet[s] {
						t.Errorf("%s layouts.%s.%s widgets.%s range %q is not a look-layer range", name, surface, ff, key, s)
					}
				}
			}
		}
	}
}

// The launch collection rides in the binary: the embedded tree holds the
// whole collection, wallboard included.
func TestLaunchskinEmbeddedTree(t *testing.T) {
	entries, err := embeddedLaunch.ReadDir("launch")
	if err != nil {
		t.Fatalf("read launch dir: %v", err)
	}
	n := 0
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".yaml") {
			n++
		}
	}
	if n != launchSkinCount {
		t.Fatalf("launch dir holds %d yaml documents, want %d", n, launchSkinCount)
	}
	skins, err := Launchskins()
	if err != nil {
		t.Fatalf("Launchskins: %v", err)
	}
	found := false
	for _, sk := range skins {
		found = found || sk.Metadata.ID == WallboardID
	}
	if !found {
		t.Errorf("wallboard %s missing from the embedded launch skins", WallboardID)
	}
}

// radicalLaunchIDs are the five proofs that a skin is not a theme: four
// structurally radical default looks plus the customer-first basic view.
var radicalLaunchIDs = []string{
	"hive/broadcast", "hive/phosphor", "hive/editorial", "hive/command", "hive/basic-view",
}

// launchFormFactors is every device block a launch skin is expected to
// arrange, so a per-device reading pattern is a layout, not an inherited one.
var launchFormFactors = []string{"base", "phone", "tablet", "desktop", "wide", "tv"}

func stringSet(values []string) map[string]bool {
	out := make(map[string]bool, len(values))
	for _, v := range values {
		out[v] = true
	}
	return out
}

// layoutSignature serialises a skin's compiled spoke snapshot for every form
// factor into one comparable string, so two skins that only recolour each
// other cannot pass as distinct.
func layoutSignature(sk Skin) string {
	var b strings.Builder
	for _, ff := range launchFormFactors {
		raw, _ := json.Marshal(CompileLayout(sk, "spoke", ff))
		b.Write(raw)
	}
	return b.String()
}

// The radical launch skins must each arrange every form factor, move the
// design structurally rather than cosmetically, and be pairwise distinct on
// palette, feel and compiled layout.
func TestRadicalLaunchskinsAreStructurallyDistinct(t *testing.T) {
	palettes := map[string]string{}
	feels := map[string]string{}
	layouts := map[string]string{}
	for _, id := range radicalLaunchIDs {
		sk, ok := Builtin(id)
		if !ok {
			t.Fatalf("%s missing from Builtin", id)
		}
		if err := Validate(&sk); err != nil {
			t.Errorf("%s does not validate: %v", id, err)
			continue
		}
		if !sk.HasSurface("spoke") {
			t.Errorf("%s does not declare the spoke surface", id)
		}
		for _, ff := range launchFormFactors {
			if _, ok := sk.Spec.Layouts["spoke"][ff]; !ok {
				t.Errorf("%s has no spoke.%s layout", id, ff)
			}
		}
		// Structural, not cosmetic: at least one device must change order,
		// visibility, regions or spans away from the identity snapshot.
		moved := false
		for _, ff := range launchFormFactors {
			snap := CompileLayout(sk, "spoke", ff)
			if snap.Only || len(snap.Hidden) > 0 || len(snap.Regions) > 0 || len(snap.Spans) > 0 {
				moved = true
			}
		}
		if !moved {
			t.Errorf("%s compiles to the identity layout; it changes nothing structural", id)
		}
		tok := sk.Spec.Theme.Tokens
		palette := tok["--surface-0"] + "/" + tok["--brand"]
		if prev := palettes[palette]; prev != "" {
			t.Errorf("%s and %s share the page-and-brand palette %q", prev, id, palette)
		}
		palettes[palette] = id
		f := sk.Spec.Feel
		if f == nil {
			t.Fatalf("%s has no feel", id)
		}
		feel := f.Density + "/" + f.Corners + "/" + f.Shadows + "/" + f.Motion
		if prev := feels[feel]; prev != "" {
			t.Errorf("%s and %s share the feel %s", prev, id, feel)
		}
		feels[feel] = id
		layout := layoutSignature(sk)
		if prev := layouts[layout]; prev != "" {
			t.Errorf("%s and %s compile to the same layout", prev, id)
		}
		layouts[layout] = id
	}
}

// Each radical skin must express its brief with the levers the layout system
// actually compiles, so a future edit cannot quietly flatten it back to the
// default dashboard.
func TestRadicalLaunchskinsExpressTheirDesign(t *testing.T) {
	must := func(id string) Skin {
		sk, ok := Builtin(id)
		if !ok {
			t.Fatalf("%s missing", id)
		}
		return sk
	}

	broadcast := must("hive/broadcast")
	if got := CompileLayout(broadcast, "spoke", "tv").Spans["activity-monitor-section"]; got != "full" {
		t.Errorf("broadcast tv activity stream span = %q, want full", got)
	}
	if len(CompileLayout(broadcast, "spoke", "base").Regions["ticker"]) == 0 {
		t.Errorf("broadcast has no ticker region")
	}

	phosphor := must("hive/phosphor")
	if !CompileLayout(phosphor, "spoke", "base").Only {
		t.Errorf("phosphor is not an only-view")
	}
	for section, span := range CompileLayout(phosphor, "spoke", "desktop").Spans {
		if span != "full" {
			t.Errorf("phosphor desktop %s span = %q, want a single full column", section, span)
		}
	}

	editorial := must("hive/editorial")
	if got := editorial.Spec.Charts.Defaults["series"]; got != "area" {
		t.Errorf("editorial series chart = %q, want area", got)
	}
	if len(CompileLayout(editorial, "spoke", "base").Regions["aside"]) == 0 {
		t.Errorf("editorial has no secondary aside region")
	}

	command := must("hive/command")
	if got := CompileLayout(command, "spoke", "desktop").Spans["runs-section"]; got != "third" {
		t.Errorf("command desktop runs-section span = %q, want third", got)
	}
	if got := command.Spec.Charts.Defaults["series"]; got != "sparkline" {
		t.Errorf("command series chart = %q, want sparkline", got)
	}

	basic := must("hive/basic-view")
	base := CompileLayout(basic, "spoke", "base")
	if len(base.Layout.Main) == 0 || base.Layout.Main[0] != "customers-section" {
		t.Errorf("basic-view does not lead with customers: %v", base.Layout.Main)
	}
	// Customers leads on every experience tier, so the skin pins it past the
	// experience layer's level and tier matrix (#27061); the base block's pin
	// must reach every form factor through the merge.
	for _, ff := range formFactors {
		if got := ResolveLayout(basic.Spec.Layouts["spoke"], ff).Pin; len(got) != 1 || got[0] != "customers-section" {
			t.Errorf("basic-view %s pin = %v, want [customers-section]", ff, got)
		}
	}
	desktop := CompileLayout(basic, "spoke", "desktop")
	for _, hidden := range []string{"runs-section", "pr-throughput-section", "review-queue-section", "governor", "advisory-section", "repos-section", "inbox-section"} {
		if !desktop.Hidden[hidden] {
			t.Errorf("basic-view desktop still shows maintainer section %s", hidden)
		}
	}
	if desktop.Hidden["customers-section"] {
		t.Errorf("basic-view desktop hides customers-section")
	}
}

// launchTestDoc is one minimal valid launch document for the loader's
// refusal tests, with the fields the loader checks called out.
func launchTestDoc(id, version string) string {
	return "apiVersion: " + APIVersion + "\nkind: " + KindSkin + "\nmetadata:\n  id: " + id +
		"\n  name: Test\n  version: \"" + version + "\"\nspec:\n  theme:\n    id: t\n    name: Test\n    dark: true\n    tokens:\n      --brand: '#123456'\n"
}

// The loader reports, never skips: a broken tree of any kind is an error
// naming the file, so a bad edit fails the catalogue test loudly.
func TestLaunchskinsFromRefusesBrokenTrees(t *testing.T) {
	cases := []struct {
		name string
		fsys fstest.MapFS
		want string
	}{
		{
			name: "unparseable yaml",
			fsys: fstest.MapFS{"launch/broken.yaml": &fstest.MapFile{Data: []byte("metadata: [unclosed")}},
			want: "parse launch/broken.yaml",
		},
		{
			name: "missing id",
			fsys: fstest.MapFS{"launch/broken.yaml": &fstest.MapFile{Data: []byte("apiVersion: " + APIVersion + "\nkind: " + KindSkin + "\nmetadata:\n  name: No ID\n  version: \"1.0.0\"\n")}},
			want: "no metadata.id",
		},
		{
			name: "duplicate id",
			fsys: fstest.MapFS{
				"launch/a.yaml": &fstest.MapFile{Data: []byte(launchTestDoc("hive/one", "1.0.0"))},
				"launch/b.yaml": &fstest.MapFile{Data: []byte(launchTestDoc("hive/one", "1.0.0"))},
			},
			want: "duplicate launch skin id",
		},
		{
			name: "foreign owner",
			fsys: fstest.MapFS{"launch/broken.yaml": &fstest.MapFile{Data: []byte(launchTestDoc("someone/else", "1.0.0"))}},
			want: "does not use the reserved hive owner",
		},
		{
			name: "wrong version",
			fsys: fstest.MapFS{"launch/broken.yaml": &fstest.MapFile{Data: []byte(launchTestDoc("hive/one", "2.0.0"))}},
			want: "version \"2.0.0\" is not the built-in 1.0.0",
		},
		{
			name: "invalid document",
			fsys: fstest.MapFS{"launch/broken.yaml": &fstest.MapFile{Data: []byte("apiVersion: " + APIVersion + "\nkind: " + KindSkin + "\nmetadata:\n  id: hive/one\n  name: Test\n  version: \"1.0.0\"\n  license: Not-A-Licence\nspec:\n  theme:\n    id: t\n    name: Test\n    dark: true\n")}},
			want: "launch/broken.yaml",
		},
		{
			name: "no documents",
			fsys: fstest.MapFS{"launch/README.md": &fstest.MapFile{Data: []byte("not a skin")}},
			want: "no embedded launch skins found",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := launchskinsFrom(tc.fsys)
			if err == nil {
				t.Fatalf("launchskinsFrom accepted a broken tree; want an error naming %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("launchskinsFrom error %q does not name %q", err.Error(), tc.want)
			}
		})
	}
	if _, _, err := launchskinsFrom(fstest.MapFS{}); err == nil || !strings.Contains(err.Error(), "read embedded launch skins") {
		t.Errorf("missing launch dir error = %v, want the read error", err)
	}
}

// A good tree loads with digests set and the by-id index built, sorted.
func TestLaunchskinsFromLoadsGoodTree(t *testing.T) {
	fsys := fstest.MapFS{
		"launch/b.yaml":    &fstest.MapFile{Data: []byte(launchTestDoc("hive/bbb", "1.0.0"))},
		"launch/a.yaml":    &fstest.MapFile{Data: []byte(launchTestDoc("hive/aaa", "1.0.0"))},
		"launch/README.md": &fstest.MapFile{Data: []byte("skip me")},
	}
	skins, byID, err := launchskinsFrom(fsys)
	if err != nil {
		t.Fatalf("launchskinsFrom: %v", err)
	}
	if len(skins) != 2 || skins[0].Metadata.ID != "hive/aaa" || skins[1].Metadata.ID != "hive/bbb" {
		t.Fatalf("launchskinsFrom returned %v, want hive/aaa then hive/bbb", skins)
	}
	for _, sk := range skins {
		if sk.Digest == "" {
			t.Errorf("%s has no digest", sk.Metadata.ID)
		}
		if got := byID[sk.Metadata.ID]; got.Digest != sk.Digest {
			t.Errorf("byID[%s] digest %q differs from %q", sk.Metadata.ID, got.Digest, sk.Digest)
		}
	}
}
