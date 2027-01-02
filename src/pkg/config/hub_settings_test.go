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
		ContributeTokenRepoScope:      TokenRepoScopeAllManaged,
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
		"token repo scope unknown": {ContributeTokenRepoScope: "everything"},
	} {
		if err := ValidateHubSettings(h); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

// TestTokenRepoScopeMode covers the resolver of hub.contribute_token_repo_scope:
// an absent key is the task (C4 single-repo) default, each accepted value
// resolves to itself, case and surrounding space are normalized, and an
// unknown value fails safe to the default (the load and editor paths refuse
// it outright — the resolver's fallback only covers a config that predates
// the key).
func TestTokenRepoScopeMode(t *testing.T) {
	var zero HubConfig
	if got := zero.TokenRepoScopeMode(); got != TokenRepoScopeTask {
		t.Errorf("absent key resolves to %q, want %q", got, TokenRepoScopeTask)
	}
	for _, v := range TokenRepoScopes {
		if got := (HubConfig{ContributeTokenRepoScope: v}).TokenRepoScopeMode(); got != v {
			t.Errorf("value %q resolves to %q, want itself", v, got)
		}
	}
	if got := (HubConfig{ContributeTokenRepoScope: "  All_Managed  "}).TokenRepoScopeMode(); got != TokenRepoScopeAllManaged {
		t.Errorf("normalized value resolves to %q, want %q", got, TokenRepoScopeAllManaged)
	}
	if got := (HubConfig{ContributeTokenRepoScope: "everything"}).TokenRepoScopeMode(); got != TokenRepoScopeTask {
		t.Errorf("unknown value resolves to %q, want the %q default", got, TokenRepoScopeTask)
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
	if got := h.TokenRepoScopeMode(); got != DefaultTokenRepoScope {
		t.Errorf("token repo scope default = %q, want %q", got, DefaultTokenRepoScope)
	}
}
