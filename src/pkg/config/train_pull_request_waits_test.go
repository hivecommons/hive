package config

import (
	"strings"
	"testing"
	"time"
)

// Every duration of auto_merge.train_pull_request resolves its default, keeps
// what is set and refuses a negative value by name.
func TestTrainPullRequestDurations(t *testing.T) {
	for key, tc := range map[string]struct {
		set  func(*TrainPullRequestAutoMergeConfig, time.Duration)
		get  func(TrainPullRequestAutoMergeConfig) time.Duration
		want time.Duration
	}{
		"proof_ttl":         {func(c *TrainPullRequestAutoMergeConfig, d time.Duration) { c.ProofTTL = d }, TrainPullRequestAutoMergeConfig.EffectiveProofTTL, 90 * time.Minute},
		"check_every":       {func(c *TrainPullRequestAutoMergeConfig, d time.Duration) { c.CheckEvery = d }, TrainPullRequestAutoMergeConfig.EffectiveCheckEvery, 3 * time.Minute},
		"member_wait":       {func(c *TrainPullRequestAutoMergeConfig, d time.Duration) { c.MemberWait = d }, TrainPullRequestAutoMergeConfig.EffectiveMemberWait, 10 * time.Minute},
		"partner_wait":      {func(c *TrainPullRequestAutoMergeConfig, d time.Duration) { c.PartnerWait = d }, TrainPullRequestAutoMergeConfig.EffectivePartnerWait, 10 * time.Minute},
		"single_merge_time": {func(c *TrainPullRequestAutoMergeConfig, d time.Duration) { c.SingleMergeTime = d }, TrainPullRequestAutoMergeConfig.EffectiveSingleMergeTime, time.Minute},
		"min_saving":        {func(c *TrainPullRequestAutoMergeConfig, d time.Duration) { c.MinSaving = d }, TrainPullRequestAutoMergeConfig.EffectiveMinSaving, 2 * time.Minute},
	} {
		t.Run(key, func(t *testing.T) {
			var c TrainPullRequestAutoMergeConfig
			if got := tc.get(c); got != tc.want {
				t.Errorf("default = %s, want %s", got, tc.want)
			}
			if tc.set(&c, 7*time.Second); tc.get(c) != 7*time.Second || c.Validate() != nil {
				t.Errorf("set to 7s: in effect %s, validate %v", tc.get(c), c.Validate())
			}
			if tc.set(&c, -time.Second); c.Validate() == nil || !strings.Contains(c.Validate().Error(), key) {
				t.Errorf("negative value: validate = %v, want %s refused by name", c.Validate(), key)
			}
		})
	}
	off := false
	if !(TrainPullRequestAutoMergeConfig{}).OpensOnlyWhenFaster() || (TrainPullRequestAutoMergeConfig{OnlyWhenFaster: &off}).OpensOnlyWhenFaster() {
		t.Error("only_when_faster must be on unless it is switched off")
	}
}

// The neighbouring auto-merge settings resolve their defaults the same way.
func TestAutoMergeNeighbourDefaults(t *testing.T) {
	on, off := true, false
	for _, tc := range []struct{ set, want int }{{0, DefaultSharedCIIssuesMinPRs}, {1, 2}, {5, 5}} {
		if got := (SharedCIIssuesConfig{MinPRs: tc.set}).MinPRsOrDefault(); got != tc.want {
			t.Errorf("shared_ci_issues.min_prs %d in effect = %d, want %d", tc.set, got, tc.want)
		}
	}
	if !(SharedCIIssuesConfig{}).IsEnabled() || (SharedCIIssuesConfig{Enabled: &off}).IsEnabled() {
		t.Error("shared_ci_issues must be on unless it is switched off")
	}
	if !(ForkOKToTestConfig{}).IsEnabled() || (ForkOKToTestConfig{}).AppOwnEnabled() || !(ForkOKToTestConfig{AppOwn: &on}).AppOwnEnabled() {
		t.Error("ok_to_test must be on by default, and its app_own only when asked for")
	}
	if got := (ForkOKToTestConfig{}).EffectiveMinAge(); got != DefaultForkOKToTestMinAge {
		t.Errorf("ok_to_test minimum age = %s, want the default", got)
	}
	if got := (ForkOKToTestConfig{MinAgeMinutes: 7}).EffectiveMinAge(); got != 7*time.Minute {
		t.Errorf("ok_to_test minimum age = %s, want 7m", got)
	}
	if got := (ForkOKToTestConfig{Repos: []string{" Acme/Widget ", ""}}).RepoSet(); len(got) != 2 || !got["acme/widget"] || !got["widget"] {
		t.Errorf("ok_to_test repos = %v, want the full and the bare name in lower case", got)
	}
	if (ForkOKToTestConfig{}).RepoSet() != nil {
		t.Error("no ok_to_test repos must mean every watched repository")
	}
	if !(ForkRehomeConfig{}).IsEnabled() || (ForkRehomeConfig{MaxPerPass: -1}).EffectiveMaxPerPass() != DefaultForkRehomeMaxPerPass || (ForkRehomeConfig{MaxPerPass: 4}).EffectiveMaxPerPass() != 4 {
		t.Error("rehome must be on by default, with its cap never negative")
	}
}
