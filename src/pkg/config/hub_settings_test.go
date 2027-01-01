package config

import (
	"strings"
	"testing"
)

func TestValidateHubSettings(t *testing.T) {
	if err := ValidateHubSettings(HubConfig{}); err != nil {
		t.Fatalf("zero hub config: %v", err)
	}
	ok := HubConfig{
		ContributeWallRetentionDays:   MaxContributeWallRetentionDays,
		ContributeAlreadyDoneHoldDays: 365,
		ContributeAlreadyDoneLabel:    strings.Repeat("x", MaxContributeAlreadyDoneLabelLen),
		SnapshotIntervalMin:           MinSnapshotIntervalMin,
		UpgradeDrainTimeoutS:          -1,
		ContributeAnnouncement:        ContributeAnnouncement{ExpiresAt: "2099-01-01T00:00:00Z"},
	}
	if err := ValidateHubSettings(ok); err != nil {
		t.Fatalf("in-range hub config: %v", err)
	}
	for name, h := range map[string]HubConfig{
		"wall retention negative":  {ContributeWallRetentionDays: -1},
		"wall retention too large": {ContributeWallRetentionDays: MaxContributeWallRetentionDays + 1},
		"hold days negative":       {ContributeAlreadyDoneHoldDays: -1},
		"hold days too large":      {ContributeAlreadyDoneHoldDays: 366},
		"label too long":           {ContributeAlreadyDoneLabel: strings.Repeat("x", MaxContributeAlreadyDoneLabelLen+1)},
		"snapshot interval small":  {SnapshotIntervalMin: MinSnapshotIntervalMin - 1},
		"snapshot interval large":  {SnapshotIntervalMin: MaxSnapshotIntervalMin + 1},
		"drain timeout too large":  {UpgradeDrainTimeoutS: MaxUpgradeDrainTimeoutS + 1},
		"expires_at not RFC3339":   {ContributeAnnouncement: ContributeAnnouncement{ExpiresAt: "tomorrow"}},
	} {
		if err := ValidateHubSettings(h); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestHubDefaultsMatchResolvers(t *testing.T) {
	var h HubConfig
	if got := h.ContributeAlreadyDoneLabelOrDefault(); got != DefaultContributeAlreadyDoneLabel {
		t.Errorf("already-done label default = %q", got)
	}
	if got := h.ContributeAlreadyDoneHoldDaysOrDefault(); got != DefaultContributeAlreadyDoneHoldDays {
		t.Errorf("already-done hold default = %d", got)
	}
	if got := h.EffectiveUpgradeDrainTimeout().Seconds(); got != DefaultUpgradeDrainTimeoutS {
		t.Errorf("upgrade drain default = %v", got)
	}
}

// hub.adjudicator_self_tuning (hivecommons/hive#28821): every accepted value
// loads and anything else fails the load. The resolver's observe default is
// covered by TestAdjudicatorSelfTuningMode in adjudicator_self_tuning_test.go
// (hivecommons/hive#28824), which the v6 merge brought in; only the strict
// load check is unique to this file.
func TestAdjudicatorSelfTuningModeValidation(t *testing.T) {
	for _, ok := range AdjudicatorTuningModes {
		if err := ValidateHubSettings(HubConfig{AdjudicatorSelfTuning: ok}); err != nil {
			t.Errorf("mode %q does not load: %v", ok, err)
		}
	}
	if err := ValidateHubSettings(HubConfig{AdjudicatorSelfTuning: "sometimes"}); err == nil {
		t.Error("an unknown mode loads")
	}
	// The check is wired into the load itself (ValidateWithOptions), not only
	// the dashboard's save: a misspelled value in hive.yaml fails the load
	// instead of silently resolving to observe.
	for _, ok := range append(AdjudicatorTuningModes, "") {
		cfg := validatableConfig(nil)
		cfg.Hub.AdjudicatorSelfTuning = ok
		if err := cfg.ValidateWithOptions(ValidateOptions{}); err != nil {
			t.Errorf("mode %q does not load: %v", ok, err)
		}
	}
	cfg := validatableConfig(nil)
	cfg.Hub.AdjudicatorSelfTuning = "sometimes"
	if err := cfg.ValidateWithOptions(ValidateOptions{}); err == nil {
		t.Error("an unknown mode loads")
	}
}
