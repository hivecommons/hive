package config_test

import (
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/issuetier"
	"github.com/hivecommons/hive/pkg/standby"
)

// issues.write_for_floor_tier clamps the tier it writes for only to a lane
// floor the owner wrote. This test lives in pkg/config because it has to name
// the floor's key in hive.yaml, and pkg/config is the one tree the standby
// no-writer guard lets name it. It only READS the floor.
func TestWritingTierClampsOnlyToAConfiguredFloor(t *testing.T) {
	const doc = `
issues:
  write_for_floor_tier: true
agents:
  quality:
    standby:
      min_model_capability: T2
  docs:
    standby:
      min_model_capability: t3
  strong:
    standby:
      min_model_capability: T1
  plain:
    role: scanner
`
	var cfg config.Config
	if err := yaml.Unmarshal([]byte(doc), &cfg); err != nil {
		t.Fatal(err)
	}
	for lane, want := range map[string]standby.Tier{
		"quality": standby.T2,
		"docs":    standby.T3,
		"strong":  standby.TierUnknown, // T1 is indistinguishable from the default, so it never clamps
		"plain":   standby.TierUnknown, // no standby block, no floor
	} {
		if got := issuetier.LaneFloor(&cfg, lane); got != want {
			t.Errorf("LaneFloor(%s) = %s, want %s", lane, got, want)
		}
	}

	// No contributor data: T3, unless an explicit floor is above it.
	r := issuetier.New(issuetier.Options{Config: func() *config.Config { return &cfg }})
	for lane, want := range map[string]standby.Tier{
		"quality": standby.T2,
		"docs":    standby.T3,
		"strong":  standby.T3,
		"plain":   standby.T3,
	} {
		if got := r.TargetFor("["+lane+"] fix it", nil); got.Tier != want {
			t.Errorf("TargetFor(%s) = %s, want %s", lane, got.Tier, want)
		}
	}
}
