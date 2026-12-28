package config

import (
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestDelegateDecisionConfigIsEnabledFor(t *testing.T) {
	t.Parallel()
	on, off := true, false
	cases := []struct {
		name string
		cfg  DelegateDecisionConfig
		repo string
		want bool
	}{
		{"zero value defaults on", DelegateDecisionConfig{}, "acme/console", true},
		{"explicit off", DelegateDecisionConfig{Enabled: &off}, "acme/console", false},
		{"repo override on beats hive off", DelegateDecisionConfig{Enabled: &off, Repos: map[string]DelegateDecisionRepoConfig{"acme/console": {Enabled: &on}}}, "acme/console", true},
		{"repo override off beats hive on", DelegateDecisionConfig{Repos: map[string]DelegateDecisionRepoConfig{"Acme/Console": {Enabled: &off}}}, "acme/console", false},
		{"bare key matches full slug", DelegateDecisionConfig{Repos: map[string]DelegateDecisionRepoConfig{"console": {Enabled: &off}}}, "acme/console", false},
		{"full key matches bare repo", DelegateDecisionConfig{Repos: map[string]DelegateDecisionRepoConfig{"acme/console": {Enabled: &off}}}, "console", false},
		{"nil override inherits", DelegateDecisionConfig{Enabled: &off, Repos: map[string]DelegateDecisionRepoConfig{"acme/console": {}}}, "acme/console", false},
		{"other repo unaffected", DelegateDecisionConfig{Repos: map[string]DelegateDecisionRepoConfig{"acme/console": {Enabled: &off}}}, "acme/api", true},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.cfg.IsEnabledFor(tc.repo); got != tc.want {
				t.Fatalf("IsEnabledFor(%q) = %v, want %v", tc.repo, got, tc.want)
			}
		})
	}
}

func TestDecisionsConfigYAML(t *testing.T) {
	t.Parallel()
	var cfg struct {
		Decisions DecisionsConfig `yaml:"decisions"`
	}
	if err := yaml.Unmarshal([]byte("decisions:\n  delegate:\n    enabled: false\n    repos:\n      console:\n        enabled: true\n"), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Decisions.Delegate.IsEnabled() {
		t.Fatal("hive-wide should be off")
	}
	if !cfg.Decisions.Delegate.IsEnabledFor("acme/console") {
		t.Fatal("console override should be on")
	}
}

func TestDelegateDecisionLLMConfig(t *testing.T) {
	t.Parallel()
	on, off := true, false
	cases := []struct {
		name  string
		cfg   DelegateDecisionConfig
		want  bool
		model string
	}{
		{"unset defaults off", DelegateDecisionConfig{}, false, ""},
		{"empty block defaults off", DelegateDecisionConfig{LLM: &DelegateDecisionLLMConfig{}}, false, ""},
		{"explicit off", DelegateDecisionConfig{LLM: &DelegateDecisionLLMConfig{Enabled: &off}}, false, ""},
		{"explicit on with model", DelegateDecisionConfig{LLM: &DelegateDecisionLLMConfig{Enabled: &on, Model: " m1 "}}, true, "m1"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.cfg.LLMEnabled(); got != tc.want {
				t.Fatalf("LLMEnabled = %v, want %v", got, tc.want)
			}
			if got := tc.cfg.LLMModel(); got != tc.model {
				t.Fatalf("LLMModel = %q, want %q", got, tc.model)
			}
		})
	}

	var cfg struct {
		Decisions DecisionsConfig `yaml:"decisions"`
	}
	if err := yaml.Unmarshal([]byte("decisions:\n  delegate:\n    llm:\n      enabled: true\n      model: gpt-x\n"), &cfg); err != nil {
		t.Fatal(err)
	}
	if !cfg.Decisions.Delegate.LLMEnabled() || cfg.Decisions.Delegate.LLMModel() != "gpt-x" || !cfg.Decisions.Delegate.IsEnabled() {
		t.Fatalf("parsed = %+v", cfg.Decisions.Delegate)
	}
}

func TestDelegateDecisionEffectTimeout(t *testing.T) {
	cases := map[string]time.Duration{
		"":       DefaultDelegateDecisionEffectTimeout,
		"  ":     DefaultDelegateDecisionEffectTimeout,
		"bogus":  DefaultDelegateDecisionEffectTimeout,
		"-5m":    DefaultDelegateDecisionEffectTimeout,
		"0":      DefaultDelegateDecisionEffectTimeout,
		"45m":    45 * time.Minute,
		"2h30m":  150 * time.Minute,
		" 90s\n": 90 * time.Second,
	}
	for raw, want := range cases {
		if got := (DelegateDecisionConfig{EffectTimeout: raw}).EffectTimeoutDuration(); got != want {
			t.Errorf("EffectTimeout %q → %v, want %v", raw, got, want)
		}
	}
}

func TestAuthorSilenceTimeoutDuration(t *testing.T) {
	t.Parallel()
	cases := map[string]time.Duration{
		"":       DefaultDelegateDecisionAuthorSilenceTimeout,
		"  ":     DefaultDelegateDecisionAuthorSilenceTimeout,
		"bogus":  DefaultDelegateDecisionAuthorSilenceTimeout,
		"-5m":    DefaultDelegateDecisionAuthorSilenceTimeout,
		"0":      DefaultDelegateDecisionAuthorSilenceTimeout,
		"90m":    90 * time.Minute,
		"6h":     6 * time.Hour,
		" 12h\n": 12 * time.Hour,
	}
	for raw, want := range cases {
		if got := (DelegateDecisionConfig{AuthorSilenceTimeout: raw}).AuthorSilenceTimeoutDuration(); got != want {
			t.Errorf("AuthorSilenceTimeout %q → %v, want %v", raw, got, want)
		}
	}
}

func TestPreviewBudgetDuration(t *testing.T) {
	t.Parallel()
	cases := map[string]time.Duration{
		"":       DefaultDelegateDecisionPreviewBudget,
		"  ":     DefaultDelegateDecisionPreviewBudget,
		"bogus":  DefaultDelegateDecisionPreviewBudget,
		"-1s":    DefaultDelegateDecisionPreviewBudget,
		"0":      DefaultDelegateDecisionPreviewBudget,
		"500ms":  500 * time.Millisecond,
		"3s":     3 * time.Second,
		" 10s\n": 10 * time.Second,
	}
	for raw, want := range cases {
		if got := (DelegateDecisionConfig{PreviewBudget: raw}).PreviewBudgetDuration(); got != want {
			t.Errorf("PreviewBudget %q -> %v, want %v", raw, got, want)
		}
	}
}

func TestRequiresHumanDefaultApproveOptIn(t *testing.T) {
	t.Parallel()
	if (DelegateDecisionConfig{}).RequiresHumanDefaultApproveEnabled() {
		t.Error("unset block must be off")
	}
	if (DelegateDecisionConfig{RequiresHumanDefaultApprove: &RequiresHumanDefaultApproveConfig{}}).RequiresHumanDefaultApproveEnabled() {
		t.Error("block without enabled must be off")
	}
	var cfg DecisionsConfig
	if err := yaml.Unmarshal([]byte("delegate:\n  requires_human_default_approve:\n    enabled: true\n    soak: 30m\n    sensitive_soak: 6h\n"), &cfg); err != nil {
		t.Fatal(err)
	}
	if !cfg.Delegate.RequiresHumanDefaultApproveEnabled() {
		t.Fatal("enabled: true must turn it on")
	}
	if n, s := cfg.Delegate.RequiresHumanDefaultApproveSoaks(); n != 30*time.Minute || s != 6*time.Hour {
		t.Errorf("soaks = %v/%v, want 30m/6h", n, s)
	}
}

func TestRequiresHumanDefaultApproveReadOnlyScopesOptIn(t *testing.T) {
	t.Parallel()
	if (DelegateDecisionConfig{}).RequiresHumanDefaultApproveReadOnlyScopesEnabled() {
		t.Error("unset block must be off")
	}
	enabled := func(v bool) *bool { return &v }
	// read_only_scopes alone is not enough: it extends the default-approve
	// rule, so the rule itself must be on too (hivecommons/hive#27328).
	if (DelegateDecisionConfig{RequiresHumanDefaultApprove: &RequiresHumanDefaultApproveConfig{ReadOnlyScopes: enabled(true)}}).RequiresHumanDefaultApproveReadOnlyScopesEnabled() {
		t.Error("read_only_scopes without enabled must be off")
	}
	if (DelegateDecisionConfig{RequiresHumanDefaultApprove: &RequiresHumanDefaultApproveConfig{Enabled: enabled(true)}}).RequiresHumanDefaultApproveReadOnlyScopesEnabled() {
		t.Error("enabled without read_only_scopes must be off")
	}
	var cfg DecisionsConfig
	if err := yaml.Unmarshal([]byte("delegate:\n  requires_human_default_approve:\n    enabled: true\n    read_only_scopes: true\n"), &cfg); err != nil {
		t.Fatal(err)
	}
	if !cfg.Delegate.RequiresHumanDefaultApproveReadOnlyScopesEnabled() {
		t.Fatal("enabled + read_only_scopes must turn it on")
	}
}

func TestRequiresHumanDefaultApproveSoaks(t *testing.T) {
	t.Parallel()
	n, s := (DelegateDecisionConfig{}).RequiresHumanDefaultApproveSoaks()
	if n != DefaultRequiresHumanDefaultApproveSoak || s != DefaultRequiresHumanDefaultApproveSensitiveSoak {
		t.Errorf("defaults = %v/%v", n, s)
	}
	if s <= n {
		t.Errorf("sensitive soak %v must be longer than the normal soak %v by default", s, n)
	}
	c := DelegateDecisionConfig{RequiresHumanDefaultApprove: &RequiresHumanDefaultApproveConfig{Soak: "8h", SensitiveSoak: "2h"}}
	if n, s := c.RequiresHumanDefaultApproveSoaks(); n != 8*time.Hour || s != 8*time.Hour {
		t.Errorf("sensitive soak shorter than normal must clamp up: %v/%v", n, s)
	}
}

func TestGateProposalStaleAfter(t *testing.T) {
	t.Parallel()
	cases := map[string]time.Duration{
		"":       0, // unset: the sweep ships default-off (#24267)
		"  ":     0,
		"0":      0, // an explicit zero also disables it
		"-5m":    0, // a negative age is not an age
		"bogus":  0, // a bad value must not turn the sweep on by accident
		"90s":    90 * time.Second,
		"168h":   168 * time.Hour,
		" 72h\n": 72 * time.Hour,
	}
	for raw, want := range cases {
		if got := (GateProposalConfig{StaleAfter: raw}).StaleAfterDuration(); got != want {
			t.Errorf("StaleAfter %q → %v, want %v", raw, got, want)
		}
	}
	if got := (DecisionsConfig{}).GateProposal.StaleAfterDuration(); got != 0 {
		t.Errorf("zero-value DecisionsConfig must keep the sweep off, got %v", got)
	}
}

func TestGateProposalConfigYAML(t *testing.T) {
	t.Parallel()
	var cfg struct {
		Decisions DecisionsConfig `yaml:"decisions"`
	}
	if err := yaml.Unmarshal([]byte("decisions:\n  gate_proposal:\n    stale_after: 168h\n"), &cfg); err != nil {
		t.Fatal(err)
	}
	if got := cfg.Decisions.GateProposal.StaleAfterDuration(); got != 168*time.Hour {
		t.Fatalf("stale_after = %v, want 168h", got)
	}
}

func TestFiledForHelpReleaseOnClose(t *testing.T) {
	t.Parallel()
	var cfg struct {
		Decisions DecisionsConfig `yaml:"decisions"`
	}
	if err := yaml.Unmarshal([]byte("decisions:\n  filed_for_help:\n    release_on_close: true\n"), &cfg); err != nil {
		t.Fatal(err)
	}
	if !cfg.Decisions.FiledForHelp.ReleaseOnClose {
		t.Fatal("release_on_close = false, want true")
	}
	// The zero value keeps the sweep off (#24307): an unconfigured hive
	// never strips a marker.
	if (DecisionsConfig{}).FiledForHelp.ReleaseOnClose {
		t.Fatal("zero-value DecisionsConfig must keep the sweep off")
	}
}

func TestInfraRetestEnabled(t *testing.T) {
	t.Parallel()
	var cfg struct {
		Decisions DecisionsConfig `yaml:"decisions"`
	}
	if err := yaml.Unmarshal([]byte("decisions:\n  infra_retest:\n    enabled: true\n"), &cfg); err != nil {
		t.Fatal(err)
	}
	if !cfg.Decisions.InfraRetest.Enabled {
		t.Fatal("enabled = false, want true")
	}
	// The zero value keeps the /retest fallback off (#24307).
	if (DecisionsConfig{}).InfraRetest.Enabled {
		t.Fatal("zero-value DecisionsConfig must keep the retest off")
	}
}
