package config

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
)

const skillsDefaultSeed = overlayCarrySeed + `
skills:
  default: [company-context]
`

// skills.default is a top-level key: it parses, re-marshals and survives a
// JSON round trip (the dashboard config API) unchanged.
func TestSkillsDefaultRoundTrip(t *testing.T) {
	var cfg Config
	if err := yaml.Unmarshal([]byte(skillsDefaultSeed), &cfg); err != nil {
		t.Fatal(err)
	}
	want := []string{"company-context"}
	if !reflect.DeepEqual(cfg.Skills.Default, want) {
		t.Fatalf("skills.default = %v, want %v", cfg.Skills.Default, want)
	}

	out, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var again Config
	if err := yaml.Unmarshal(out, &again); err != nil {
		t.Fatalf("re-parse: %v\n%s", err, out)
	}
	if !reflect.DeepEqual(again.Skills.Default, want) {
		t.Errorf("after YAML round trip skills.default = %v, want %v\n%s", again.Skills.Default, want, out)
	}

	js, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var fromJSON Config
	if err := json.Unmarshal(js, &fromJSON); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fromJSON.Skills.Default, want) {
		t.Errorf("after JSON round trip skills.default = %v, want %v", fromJSON.Skills.Default, want)
	}
}

// On a hosted spoke, skills.default from the config file must be in both
// layers after a save (hive.yaml.dashboard and hive.yaml.runtime) and still
// be there after a restart and the boot's own save.
func TestSkillsDefaultSurvivesSaveAndRestart(t *testing.T) {
	f := hostedSpokeFiles(t, skillsDefaultSeed)
	live, err := LoadWithDashboardOverlay(f.seed)
	if err != nil {
		t.Fatalf("first boot: %v", err)
	}
	if err := live.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}
	for _, layer := range []string{f.overlay, f.runtime} {
		if got := parseLayer(t, layer).Skills.Default; len(got) != 1 || got[0] != "company-context" {
			t.Errorf("after save, %s: skills.default = %v, want [company-context]", filepath.Base(layer), got)
		}
	}

	bootCopySameContent(t, f)
	booted, err := LoadWithDashboardOverlay(f.seed)
	if err != nil {
		t.Fatalf("boot: %v", err)
	}
	if got := booted.Skills.Default; len(got) != 1 || got[0] != "company-context" {
		t.Fatalf("after restart skills.default = %v, want [company-context]", got)
	}
	if err := booted.Save(); err != nil {
		t.Fatalf("boot save: %v", err)
	}
	for _, layer := range []string{f.overlay, f.runtime} {
		if got := parseLayer(t, layer).Skills.Default; len(got) != 1 || got[0] != "company-context" {
			t.Errorf("after the boot save, %s: skills.default = %v, want [company-context]", filepath.Base(layer), got)
		}
	}
}
