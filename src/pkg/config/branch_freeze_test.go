package config

import (
	"reflect"
	"testing"
)

func frozenBranchesConfig() *Config {
	return &Config{
		Project: ProjectConfig{
			Org:   "hivecommons",
			Repos: []string{"hive"},
			RepoPolicies: []RepoPolicy{
				{Repo: "hivecommons/hive", FrozenBranches: []string{"v5"}},
			},
		},
	}
}

// A bare repo name and the org-qualified spelling must resolve to the same
// policy, exactly like repo pause and every other repo_policies key.
func TestFrozenBranchesFor_BareAndQualifiedRepo(t *testing.T) {
	cfg := frozenBranchesConfig()
	for _, repo := range []string{"hive", "hivecommons/hive", "HiveCommons/Hive"} {
		got := cfg.FrozenBranchesFor(repo)
		if !reflect.DeepEqual(got, []string{"v5"}) {
			t.Errorf("FrozenBranchesFor(%q) = %v, want [v5]", repo, got)
		}
	}
}

func TestFrozenBranchesFor_NoPolicyOrEmpty(t *testing.T) {
	cfg := frozenBranchesConfig()
	if got := cfg.FrozenBranchesFor("other"); got != nil {
		t.Errorf("FrozenBranchesFor(unwatched repo) = %v, want nil", got)
	}
	empty := &Config{Project: ProjectConfig{Org: "o", Repos: []string{"r"}}}
	if got := empty.FrozenBranchesFor("r"); got != nil {
		t.Errorf("FrozenBranchesFor(no policies) = %v, want nil", got)
	}
	var nilCfg *Config
	if got := nilCfg.FrozenBranchesFor("r"); got != nil {
		t.Errorf("FrozenBranchesFor(nil config) = %v, want nil", got)
	}
}

func TestBranchFreezeFor(t *testing.T) {
	cfg := frozenBranchesConfig()
	freeze, ok := cfg.BranchFreezeFor("hive", "V5")
	if !ok {
		t.Fatal("BranchFreezeFor(hive, V5) did not report a freeze; branch matching must be case-insensitive")
	}
	if freeze.Branch != "v5" {
		t.Errorf("freeze.Branch = %q, want v5 (the configured spelling)", freeze.Branch)
	}
	want := []string{"security", "agent/security", "priority/critical-urgent", "v5-freeze-exempt"}
	if !reflect.DeepEqual(freeze.ExemptLabels, want) {
		t.Errorf("ExemptLabels = %v, want %v", freeze.ExemptLabels, want)
	}
	if _, ok := cfg.BranchFreezeFor("hive", "v6"); ok {
		t.Error("BranchFreezeFor(hive, v6) reported a freeze for an open branch")
	}
	if _, ok := cfg.BranchFreezeFor("hive", ""); ok {
		t.Error("BranchFreezeFor(hive, \"\") reported a freeze")
	}
	if cfg.IsBranchFrozen("hive", "v5") != true || cfg.IsBranchFrozen("hive", "main") != false {
		t.Error("IsBranchFrozen disagrees with BranchFreezeFor")
	}
}

// The exempt set is the one the repository's own freeze gate accepts
// (.github/workflows/v5-freeze-gate.yml); the Go gate and the CI gate must
// refuse and admit exactly the same work.
func TestFreezeExemptLabels(t *testing.T) {
	got := FreezeExemptLabels("v5")
	want := []string{"security", "agent/security", "priority/critical-urgent", "v5-freeze-exempt"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("FreezeExemptLabels(v5) = %v, want %v", got, want)
	}
}

func TestLabelsFreezeExempt(t *testing.T) {
	cfg := frozenBranchesConfig()
	cases := []struct {
		name   string
		labels []string
		want   bool
	}{
		{name: "security admits", labels: []string{"kind/bug", "security"}, want: true},
		{name: "agent security admits", labels: []string{"agent/security"}, want: true},
		{name: "critical priority admits", labels: []string{"priority/critical-urgent"}, want: true},
		{name: "branch freeze-exempt admits", labels: []string{"v5-freeze-exempt"}, want: true},
		{name: "label matching is case-insensitive", labels: []string{"Security"}, want: true},
		{name: "other branch freeze-exempt does not", labels: []string{"v4-freeze-exempt"}, want: false},
		{name: "ordinary labels do not", labels: []string{"kind/bug", "area/ci"}, want: false},
		{name: "no labels", labels: nil, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := cfg.LabelsFreezeExempt("hive", tc.labels); got != tc.want {
				t.Errorf("LabelsFreezeExempt(hive, %v) = %v, want %v", tc.labels, got, tc.want)
			}
		})
	}
	// Nothing frozen: nothing needs exempting.
	open := &Config{Project: ProjectConfig{Org: "o", Repos: []string{"r"}}}
	if open.LabelsFreezeExempt("r", []string{"security"}) {
		t.Error("LabelsFreezeExempt reported exemption on a repo with no frozen branches")
	}
}

func TestBranchFreezeExemptLabelsFor(t *testing.T) {
	cfg := &Config{
		Project: ProjectConfig{
			Org:   "o",
			Repos: []string{"r"},
			RepoPolicies: []RepoPolicy{
				{Repo: "r", FrozenBranches: []string{"v5", "v4"}},
			},
		},
	}
	got := cfg.BranchFreezeExemptLabelsFor("r")
	// Both per-branch exempt labels plus the shared set, de-duplicated.
	want := []string{"agent/security", "priority/critical-urgent", "security", "v4-freeze-exempt", "v5-freeze-exempt"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("BranchFreezeExemptLabelsFor = %v, want %v", got, want)
	}
	if cfg.FrozenBranchesFor("nothing") == nil && cfg.BranchFreezeExemptLabelsFor("nothing") != nil {
		t.Error("BranchFreezeExemptLabelsFor on an unfrozen repo should be nil")
	}
}
