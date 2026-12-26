package skin

import (
	"fmt"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/dashboard/theme"
)

func validSkin() *Skin {
	return &Skin{
		APIVersion: APIVersion,
		Kind:       KindSkin,
		Metadata: Metadata{
			ID:       "clubanderson/honey-amp",
			Name:     "Honey Amp",
			Version:  "1.2.0",
			License:  "CC-BY-4.0",
			Tags:     []string{"retro", "compact"},
			Surfaces: []string{"spoke", "hub"},
			Requires: &Requires{Hive: ">=6.150.0", SkinAPI: 1},
			RemixOf:  "hive/cyberpunk@1.0.0",
		},
		Spec: Spec{
			Theme: ThemeSpec{
				Base: "cyberpunk",
				Theme: theme.Theme{
					Dark:       true,
					Tokens:     map[string]string{"--brand": "#f4c75f", "--surface-0": "#0b0a07"},
					Background: &theme.ThemeBackground{Image: "asset:honeycomb.svg", Opacity: 0.12, Scope: "page"},
					CustomCSS:  ".agent-card .title{font-weight:600}",
				},
			},
			Feel: &Feel{Density: "compact", Corners: "sharp", Shadows: "flat", Motion: "subtle", Sound: "default", TypeScale: 1.0},
			Layouts: Layouts{
				"spoke": {
					"base": {
						Order:    []string{"overview-section", "activity-monitor-section", "agents-section"},
						Hide:     []string{"cost-panel"},
						Collapse: []string{"faq-section"},
						Pin:      []string{"faq-section"},
						Spans:    map[string]string{"activity-monitor-section": "full"},
						Regions:  map[string][]string{"aside": {"token-panel"}},
					},
					"phone": {Order: []string{"overview-section"}, Only: true},
				},
				"hub": {"base": {Order: []string{"public-hives-section"}}},
			},
			Assets: map[string]string{"honeycomb.svg": "data:image/svg+xml;base64,PHN2Zy8+"},
		},
	}
}

func dataAsset(n int) string {
	const prefix = "data:image/png;base64,"
	return prefix + strings.Repeat("A", n-len(prefix))
}

// ruleCases breaks exactly one rule each, keyed by the code it must produce.
var ruleCases = map[string]func(s *Skin){
	CodeAPIVersion:      func(s *Skin) { s.APIVersion = "skins.hivecommons.dev/v0" },
	CodeKind:            func(s *Skin) { s.Kind = "Theme" },
	CodeKindLayer:       func(s *Skin) { s.Kind = KindSkinLayer },
	CodeKindLayerOnSkin: func(s *Skin) { s.Metadata.Layer = "gate" },
	CodeIDMissing:       func(s *Skin) { s.Metadata.ID = "" },
	CodeIDFormat:        func(s *Skin) { s.Metadata.ID = "Club/Honey" },
	CodeName:            func(s *Skin) { s.Metadata.Name = " " },
	CodeVersion:         func(s *Skin) { s.Metadata.Version = "1.2" },
	CodeLicense:         func(s *Skin) { s.Metadata.License = "GPL-3.0" },
	CodeSurface:         func(s *Skin) { s.Metadata.Surfaces = append(s.Metadata.Surfaces, "watch") },
	CodeRemixOf:         func(s *Skin) { s.Metadata.RemixOf = "cyberpunk" },
	CodeThemeToken:      func(s *Skin) { s.Spec.Theme.Tokens["--not-a-token"] = "red" },
	CodeThemeTokenValue: func(s *Skin) { s.Spec.Theme.Tokens["--brand"] = "red;}body{display:none" },
	CodeThemeBackground: func(s *Skin) { s.Spec.Theme.Background.Opacity = 2 },
	CodeThemeBase:       func(s *Skin) { s.Spec.Theme.Base = "no-such-theme" },
	CodeCSSSize:         func(s *Skin) { s.Spec.Theme.CustomCSS = strings.Repeat("a", MaxCustomCSSBytes+1) },
	CodeCSSDepth:        func(s *Skin) { s.Spec.Theme.CustomCSS = ".a .b .c .d .e{color:red}" },
	CodeCSSUnsafe:       func(s *Skin) { s.Spec.Theme.CustomCSS = ".a{background:url(http://example.com/x.png)}" },
	CodeLayoutSurface:   func(s *Skin) { s.Spec.Layouts["widget"] = FormFactorLayouts{"base": {}} },
	CodeLayoutFormFactor: func(s *Skin) {
		s.Spec.Layouts["spoke"]["watch"] = Layout{}
	},
	CodeLayoutHideDenied: func(s *Skin) { setBase(s, func(l *Layout) { l.Hide = append(l.Hide, "overview-section") }) },
	CodeLayoutHideAlways: func(s *Skin) { setBase(s, func(l *Layout) { l.Hide = append(l.Hide, "dash-notices") }) },
	CodeLayoutSpan:       func(s *Skin) { setBase(s, func(l *Layout) { l.Spans["agents-section"] = "quarter" }) },
	CodeLayoutOrderDup:   func(s *Skin) { setBase(s, func(l *Layout) { l.Order = append(l.Order, "agents-section") }) },
	CodeLayoutRegion:     func(s *Skin) { setBase(s, func(l *Layout) { l.Regions["footer"] = []string{"faq-section"} }) },
	CodeLayoutPinDup:     func(s *Skin) { setBase(s, func(l *Layout) { l.Pin = []string{"faq-section", "faq-section"} }) },
	CodeLayoutPinHide:    func(s *Skin) { setBase(s, func(l *Layout) { l.Pin = []string{"cost-panel"} }) },
	CodeFeelChoice:       func(s *Skin) { s.Spec.Feel.Density = "huge" },
	CodeFeelTypeScale:    func(s *Skin) { s.Spec.Feel.TypeScale = 2 },
	CodeAssetCount: func(s *Skin) {
		for i := 0; i < MaxAssets; i++ {
			s.Spec.Assets[fmt.Sprintf("icon-%d.svg", i)] = "data:image/svg+xml,%3Csvg/%3E"
		}
	},
	CodeAssetSize:    func(s *Skin) { s.Spec.Assets["big.png"] = dataAsset(MaxAssetBytes + 1) },
	CodeAssetName:    func(s *Skin) { s.Spec.Assets["Logo.SVG"] = "data:image/svg+xml,%3Csvg/%3E" },
	CodeAssetKind:    func(s *Skin) { s.Spec.Assets["logo.png"] = "https://example.com/logo.png" },
	CodeAssetMissing: func(s *Skin) { s.Spec.Theme.Background.Image = "asset:missing.svg" },
	CodeBundleSize: func(s *Skin) {
		for i := 0; i < 5; i++ {
			s.Spec.Assets[fmt.Sprintf("photo-%d.png", i)] = dataAsset(250 * 1024)
		}
	},
	CodeDigest: func(s *Skin) { s.Digest = "sha256:" + strings.Repeat("0", 64) },
	CodeWidget: func(s *Skin) {
		setBase(s, func(l *Layout) { l.Widgets = map[string]Widget{"Not A Key": {}} })
	},
	CodeWidgetChoice: func(s *Skin) {
		setBase(s, func(l *Layout) { l.Widgets = map[string]Widget{"overview.kpis": {Chart: "pie"}} })
	},
	CodeChart: func(s *Skin) {
		s.Spec.Charts = &Charts{Defaults: map[string]string{"mood": "bars"}}
	},
	CodeChartPalette: func(s *Skin) {
		s.Spec.Charts = &Charts{Palette: []string{"--not-a-chart-token"}}
	},
}

func setBase(s *Skin, edit func(*Layout)) {
	l := s.Spec.Layouts["spoke"]["base"]
	edit(&l)
	s.Spec.Layouts["spoke"]["base"] = l
}

func codes(ps []Problem) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.Code
	}
	return out
}

func TestValidSkinHasNoProblems(t *testing.T) {
	if err := Validate(validSkin()); err != nil {
		t.Fatalf("valid skin rejected:\n%v", err)
	}
}

func TestEachRuleReturnsItsCode(t *testing.T) {
	for code, breakIt := range ruleCases {
		t.Run(code, func(t *testing.T) {
			s := validSkin()
			breakIt(s)
			ps := Check(s)
			found := false
			for _, p := range ps {
				if p.Code == code {
					found = true
				}
			}
			if !found {
				t.Fatalf("want %s, got %v", code, codes(ps))
			}
			var verr *ValidationError
			if err := Validate(s); err == nil {
				t.Fatal("Validate returned nil for a broken skin")
			} else if e, ok := err.(*ValidationError); !ok {
				t.Fatalf("Validate returned %T, want *ValidationError", err)
			} else {
				verr = e
			}
			if !strings.Contains(verr.Error(), code) {
				t.Errorf("error text %q does not carry %s", verr.Error(), code)
			}
		})
	}
}

// Every rule returns a catalogued code with a plain message and a fix
// (#22980), and every catalogued code has a case above.
func TestEveryRuleReturnsCataloguedPlainMessage(t *testing.T) {
	rules := map[string]Rule{}
	for _, r := range Catalogue() {
		if _, dup := rules[r.Code]; dup {
			t.Errorf("catalogue lists %s twice", r.Code)
		}
		if r.Summary == "" {
			t.Errorf("catalogue entry %s has no summary", r.Code)
		}
		rules[r.Code] = r
		if _, ok := ruleCases[r.Code]; !ok {
			t.Errorf("catalogued code %s has no test case", r.Code)
		}
	}
	goNames := []string{"%!", "map[", "[]", "struct", "*skin", "<nil>", "ThemeSpec", "FormFactorLayouts", "Metadata{", "float64"}
	for code, breakIt := range ruleCases {
		s := validSkin()
		breakIt(s)
		for _, p := range Check(s) {
			r, ok := rules[p.Code]
			if !ok {
				t.Errorf("%s case produced uncatalogued code %q", code, p.Code)
				continue
			}
			if strings.TrimSpace(p.Message) == "" || strings.TrimSpace(p.Fix) == "" {
				t.Errorf("%s: empty message or fix: %+v", p.Code, p)
			}
			if !strings.HasSuffix(p.Message, ".") || !strings.HasSuffix(p.Fix, ".") {
				t.Errorf("%s: message and fix should be full sentences: %+v", p.Code, p)
			}
			if !strings.HasPrefix(p.Field, r.Field) {
				t.Errorf("%s: field %q is outside the catalogued %q", p.Code, p.Field, r.Field)
			}
			for _, bad := range goNames {
				if strings.Contains(p.Message, bad) || strings.Contains(p.Fix, bad) {
					t.Errorf("%s: %q leaks Go detail %q", p.Code, p.String(), bad)
				}
			}
		}
	}
}

func TestCheckNilSkin(t *testing.T) {
	ps := Check(nil)
	if len(ps) == 0 {
		t.Fatal("nil skin passed validation")
	}
	for _, p := range ps {
		if !catalogued(p.Code) {
			t.Errorf("uncatalogued code %s", p.Code)
		}
	}
}

func TestLimitsReuseThemeLimits(t *testing.T) {
	if MaxCustomCSSBytes != 32*1024 || MaxAssetBytes != 256*1024 || MaxBundleBytes != 1<<20 || MaxAssets != 16 || MaxSelectorDepth != 4 {
		t.Fatal("skin limits drifted from ADR-0102")
	}
}

func TestIDPattern(t *testing.T) {
	good := []string{"a/bb", "clubanderson/honey-amp", strings.Repeat("a", 39) + "/" + strings.Repeat("b", 48)}
	bad := []string{"a/b", "/bb", "A/bb", "a/b_b", "a/bb/c", strings.Repeat("a", 40) + "/bb", "a/" + strings.Repeat("b", 49)}
	for _, id := range good {
		if !idRe.MatchString(id) {
			t.Errorf("%q should be a valid id", id)
		}
	}
	for _, id := range bad {
		if idRe.MatchString(id) {
			t.Errorf("%q should be rejected", id)
		}
	}
}

func TestSizeWording(t *testing.T) {
	for n, want := range map[int]string{12: "12 bytes", 32 * 1024: "32 KiB", 40*1024 + 512: "40.5 KiB", 1 << 20: "1 MiB"} {
		if got := size(n); got != want {
			t.Errorf("size(%d) = %q, want %q", n, got, want)
		}
	}
}
