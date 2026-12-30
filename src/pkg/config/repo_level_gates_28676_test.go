package config

import "testing"

// A repo lowered below L6 must stop merging by itself and gain the review
// hold, even though the hive's own level stays L6 (#28676). The gates are
// forge-neutral: a lowered repo that is not on GitHub answers the same.
func TestRepoLevelGatesUseLevelInForce(t *testing.T) {
	l5, l4 := 5, 4
	cfg := acmmTestConfig(t, 6,
		RepoPolicy{Repo: "demoted", ACMMLevel: &l5},
		RepoPolicy{Repo: "lowered", ACMMLevel: &l4},
		RepoPolicy{Repo: "offhub", ACMMLevel: &l4, Forge: ForgeGitLab},
	)
	if cfg.RepoOnGitHub("offhub") {
		t.Fatal("precondition: offhub must resolve to a forge other than GitHub")
	}
	cases := []struct {
		repo      string
		automerge bool
		holdOn    bool
	}{
		{"plain", true, false},
		{"demoted", false, true},
		{"lowered", false, true},
		{"offhub", false, true},
	}
	for _, tc := range cases {
		if got := cfg.RepoAutoMergeEnabled(tc.repo); got != tc.automerge {
			t.Errorf("%s: RepoAutoMergeEnabled = %v, want %v", tc.repo, got, tc.automerge)
		}
		if got := cfg.SelfAuthorizationHoldEnabledForRepoAtLevel(tc.repo, 6); got != tc.holdOn {
			t.Errorf("%s: self-authorization hold = %v, want %v", tc.repo, got, tc.holdOn)
		}
	}
	if cfg.RepoAutoMergeSwitchedOff("lowered") {
		t.Error("a lowered repo is not an owner switch-off")
	}
	if got := cfg.EffectiveACMMLevelForRepoAtLevel("lowered", 3); got != 3 {
		t.Errorf("hive level must stay the ceiling: got %d, want 3", got)
	}
}
