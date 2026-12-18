package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// issues.write_for_floor_tier is opt-in: absent means off, and a config that
// never set it serializes without the key.
func TestIssuesWriteForFloorTierDefaultsOffAndRoundTrips(t *testing.T) {
	var cfg Config
	if err := yaml.Unmarshal([]byte("issues:\n  close_on_merge: true\n"), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Issues.WriteForFloorTierEnabled() {
		t.Fatal("issues.write_for_floor_tier must default off")
	}
	out, err := yaml.Marshal(cfg.Issues)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "write_for_floor_tier") {
		t.Fatalf("an unset switch must not be written out:\n%s", out)
	}

	if err := yaml.Unmarshal([]byte("issues:\n  write_for_floor_tier: true\n"), &cfg); err != nil {
		t.Fatal(err)
	}
	if !cfg.Issues.WriteForFloorTierEnabled() {
		t.Fatal("issues.write_for_floor_tier: true was not read")
	}
	out, err = yaml.Marshal(cfg.Issues)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "write_for_floor_tier: true") {
		t.Fatalf("the switch did not round-trip:\n%s", out)
	}
}
