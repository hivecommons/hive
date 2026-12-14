package config

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
	"github.com/hivecommons/hive/pkg/dashboard/theme"
)

func testSkinDocument(id, name string) skin.Skin {
	return skin.Skin{
		APIVersion: skin.APIVersion,
		Kind:       skin.KindSkin,
		Metadata: skin.Metadata{
			ID:       id,
			Name:     name,
			Version:  "1.0.0",
			License:  "CC-BY-4.0",
			Surfaces: []string{"spoke"},
		},
		Spec: skin.Spec{
			Theme: skin.ThemeSpec{
				Base: "hive",
				Theme: themeWithTokens(map[string]string{
					"--brand":     "#f4c75f",
					"--surface-0": "#0b0a07",
				}),
			},
			Feel: &skin.Feel{Density: "compact", Corners: "sharp", TypeScale: 1.1},
			Layouts: skin.Layouts{
				"spoke": {
					"base": {Order: []string{"overview-section", "activity-monitor-section"}},
					"phone": {
						Order: []string{"overview-section", "activity-monitor-section"},
						Only:  true,
					},
					"tablet": {Hide: []string{"cost-panel"}},
					"desktop": {
						Order: []string{"overview-section", "activity-monitor-section", "agents-section"},
					},
				},
			},
			Charts: &skin.Charts{
				Defaults:  map[string]string{"series": "line"},
				Palette:   []string{"--chart-1", "--chart-2"},
				Gridlines: "subtle",
				Curve:     "monotone",
			},
		},
	}
}

// themeWithTokens keeps the test fixture honest about which type owns the
// token map: spec.theme is exactly theme.Theme.
func themeWithTokens(tokens map[string]string) theme.Theme {
	return theme.Theme{Tokens: tokens, Dark: true}
}

// dashboard.skins round-trips through hive.yaml with documents, per-person
// and per-device choices intact (#23000).
func TestDashboardSkinsConfigRoundTrip(t *testing.T) {
	cfg := Config{Dashboard: DashboardConfig{Skins: DashboardSkinsConfig{
		Selection: "clubanderson/honey-amp",
		ByUser:    map[string]string{"alice": "clubanderson/honey-amp"},
		ByDevice:  map[string]string{"phone": "clubanderson/compact"},
		Documents: []skin.Skin{
			testSkinDocument("clubanderson/honey-amp", "Honey Amp"),
			testSkinDocument("clubanderson/compact", "Compact"),
		},
	}}}
	raw, err := yaml.Marshal(&cfg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var back Config
	if err := yaml.Unmarshal(raw, &back); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !reflect.DeepEqual(cfg.Dashboard.Skins, back.Dashboard.Skins) {
		t.Fatalf("skins config did not round-trip\nwant: %#v\ngot:  %#v", cfg.Dashboard.Skins, back.Dashboard.Skins)
	}
	if err := back.Dashboard.Skins.Validate(); err != nil {
		t.Fatalf("round-tripped skins block invalid: %v", err)
	}
}

// Resolution order is person, device, hive default, then the built-in look.
// A selection that names no saved document falls back instead of breaking
// the dashboard (#23000).
func TestDashboardSkinsResolveFallback(t *testing.T) {
	cfg := DashboardSkinsConfig{
		Selection: "clubanderson/honey-amp",
		ByUser:    map[string]string{"alice": "clubanderson/compact"},
		ByDevice:  map[string]string{"phone": "clubanderson/phone-only"},
		Documents: []skin.Skin{
			testSkinDocument("clubanderson/honey-amp", "Honey Amp"),
			testSkinDocument("clubanderson/compact", "Compact"),
			testSkinDocument("clubanderson/phone-only", "Phone only"),
		},
	}
	cases := []struct {
		user, device string
		wantID       string
		wantSource   string
	}{
		{"alice", "desktop", "clubanderson/compact", "person"},
		{"bob", "phone", "clubanderson/phone-only", "device"},
		{"bob", "desktop", "clubanderson/honey-amp", "hive"},
		{"carol", "tablet", "clubanderson/honey-amp", "hive"},
	}
	for _, c := range cases {
		id, source := cfg.Resolve(c.user, c.device)
		if id != c.wantID || source != c.wantSource {
			t.Errorf("Resolve(%q,%q) = %q/%q, want %q/%q", c.user, c.device, id, source, c.wantID, c.wantSource)
		}
	}
	// A deleted or hand-edited selection is ignored, not applied.
	broken := cfg
	broken.Selection = "clubanderson/gone"
	broken.ByUser = map[string]string{"alice": "clubanderson/gone"}
	if id, source := broken.Resolve("alice", "desktop"); id != "" || source != "default" {
		t.Fatalf("missing document resolved to %q/%q, want the default look", id, source)
	}
	// Viewer choice off pins everyone to the hive default.
	off := false
	pinned := cfg
	pinned.ViewerChoice = &off
	if id, source := pinned.Resolve("alice", "phone"); id != "clubanderson/honey-amp" || source != "hive" {
		t.Fatalf("viewer_choice:false resolved to %q/%q, want the hive default", id, source)
	}
}

func TestDashboardSkinsValidateRefusesUnknownSelection(t *testing.T) {
	cfg := DashboardSkinsConfig{Selection: "clubanderson/missing"}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "neither saved nor built in") {
		t.Fatalf("Validate error = %v, want an unknown-selection error", err)
	}
	cfg = DashboardSkinsConfig{ByDevice: map[string]string{"watch": "clubanderson/honey-amp"}}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "by_device") {
		t.Fatalf("Validate error = %v, want a by_device key error", err)
	}
}

func TestDashboardSkinsValidateBoundsAndSelections(t *testing.T) {
	// Duplicate ids are refused.
	dup := DashboardSkinsConfig{Documents: []skin.Skin{testSkinDocument("me/alpha", "Alpha"), testSkinDocument("me/alpha", "Alpha")}}
	if err := dup.Validate(); err == nil || !strings.Contains(err.Error(), "more than once") {
		t.Fatalf("duplicate ids: %v", err)
	}
	// Too many documents are refused.
	many := DashboardSkinsConfig{}
	for i := 0; i < MaxDashboardSkins+1; i++ {
		many.Documents = append(many.Documents, testSkinDocument(fmt.Sprintf("me/skin-%02d", i), "Many"))
	}
	if err := many.Validate(); err == nil || !strings.Contains(err.Error(), "more than the limit") {
		t.Fatalf("document count: %v", err)
	}
	// The collection cap is refused even when each document is valid.
	big := DashboardSkinsConfig{}
	for i := 0; i < 3; i++ {
		doc := testSkinDocument(fmt.Sprintf("me/big-%02d", i), "Big")
		doc.Spec.Assets = map[string]string{
			"photo.png":  "data:image/png;base64," + strings.Repeat("A", 250<<10),
			"photo2.png": "data:image/png;base64," + strings.Repeat("A", 250<<10),
			"photo3.png": "data:image/png;base64," + strings.Repeat("A", 250<<10),
		}
		doc.Spec.Theme.Background = &theme.ThemeBackground{Image: "asset:photo.png", Scope: "page"}
		big.Documents = append(big.Documents, doc)
	}
	if err := big.Validate(); err == nil || !strings.Contains(err.Error(), "limit of") {
		t.Fatalf("collection cap: %v", err)
	}
	// Selection setters refuse an unknown document, an unknown scope and a
	// device that is not a layout form factor.
	cfg := DashboardSkinsConfig{Documents: []skin.Skin{testSkinDocument("me/alpha", "Alpha")}}
	if err := cfg.SetSelection("person", "alice", "", "me/missing"); err == nil {
		t.Fatal("SetSelection accepted an unknown document")
	}
	if err := cfg.SetSelection("team", "alice", "", "me/alpha"); err == nil {
		t.Fatal("SetSelection accepted an unknown scope")
	}
	if err := cfg.SetSelection("device", "", "watch", "me/alpha"); err == nil {
		t.Fatal("SetSelection accepted an unknown device")
	}
	if err := cfg.SetSelection("person", "", "", "me/alpha"); err == nil {
		t.Fatal("SetSelection accepted a personal choice with no user")
	}
	if err := cfg.SetSelection("person", "alice", "", "me/alpha"); err != nil {
		t.Fatalf("SetSelection person: %v", err)
	}
	if err := cfg.SetSelection("person", "alice", "", ""); err != nil {
		t.Fatalf("clearing a personal choice: %v", err)
	}
	if len(cfg.ByUser) != 0 {
		t.Fatalf("clearing left by_user behind: %+v", cfg.ByUser)
	}
	if cfg.Remove("me/missing") {
		t.Fatal("Remove reported a missing document as removed")
	}
}

func TestDashboardSkinsRemoveClearsSelections(t *testing.T) {
	cfg := DashboardSkinsConfig{
		Selection: "me/alpha",
		ByUser:    map[string]string{"alice": "me/alpha", "bob": "me/beta"},
		ByDevice:  map[string]string{"phone": "me/alpha"},
		Documents: []skin.Skin{testSkinDocument("me/alpha", "Alpha"), testSkinDocument("me/beta", "Beta")},
	}
	if !cfg.Remove("me/alpha") {
		t.Fatal("Remove reported a missing document")
	}
	if cfg.Selection != "" || cfg.ByUser["alice"] != "" || cfg.ByDevice["phone"] != "" {
		t.Fatalf("Remove left selections behind: %#v", cfg)
	}
	if cfg.ByUser["bob"] != "me/beta" {
		t.Fatal("Remove cleared another document's selection")
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("config invalid after remove: %v", err)
	}
}
