package config

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// clearEnrichmentEnv blanks every enrichment override so a test starts from
// the saved config alone.
func clearEnrichmentEnv(t *testing.T) {
	t.Helper()
	for _, env := range []string{
		EnvCustomersEnabled,
		EnvCustomersEnrichmentEnabled,
		EnvCustomersEnrichmentGitdmEnabled,
		EnvCustomersEnrichmentGitdmRefreshInterval,
		EnvCustomersEnrichmentDevstatsEnabled,
		EnvCustomersEnrichmentDevstatsHourlyLimit,
		EnvCustomersEnrichmentCrowdDevEnabled,
		EnvCustomersEnrichmentCrowdDevToken,
		EnvCustomersEnrichmentCrowdDevTokenFile,
	} {
		t.Setenv(env, "")
	}
}

// setCNCFProject sets the CNCF-project detection result for one test and
// restores the previous one afterwards.
func setCNCFProject(t *testing.T, s CustomersCNCFProjectStatus) {
	t.Helper()
	prev := CustomersCNCFProject()
	SetCustomersCNCFProject(s)
	t.Cleanup(func() { SetCustomersCNCFProject(prev) })
}

// With nothing configured and Customers on (its default), enrichment and
// gitdm are on, devstats is off until CNCF-project detection finds a CNCF
// project, crowd.dev is off, and the knobs hold their defaults.
func TestCustomersEnrichmentDefaults(t *testing.T) {
	clearEnrichmentEnv(t)
	setCNCFProject(t, CustomersCNCFProjectStatus{})
	for _, cfg := range []*Config{nil, {}} {
		if !cfg.CustomersEnrichmentEnabled() || !cfg.CustomersEnrichmentGitdmEnabled() {
			t.Fatalf("enrichment and gitdm must default on (cfg=%v)", cfg)
		}
		if cfg.CustomersEnrichmentDevstatsEnabled() || cfg.CustomersEnrichmentCrowdDevEnabled() {
			t.Fatalf("devstats (no CNCF project yet) and crowd.dev must default off (cfg=%v)", cfg)
		}
		if got := cfg.CustomersEnrichmentGitdmRefresh(); got != DefaultCustomersEnrichmentGitdmRefresh {
			t.Fatalf("refresh = %v, want default", got)
		}
		if got := cfg.CustomersEnrichmentDevstatsHourlyLimit(); got != DefaultCustomersEnrichmentDevstatsHourlyLimit {
			t.Fatalf("hourly limit = %d, want default", got)
		}
	}
	if got := (&Config{}).CustomersEnrichmentGitdmDecision().Reason; got != "On (default)" {
		t.Fatalf("gitdm reason = %q", got)
	}
}

// The devstats default follows CNCF-project detection and fails closed:
// pending, no match and a failed detection are all off.
func TestCustomersEnrichmentDevstatsDefaultFollowsCNCFProject(t *testing.T) {
	clearEnrichmentEnv(t)
	cfg := &Config{}
	for _, tc := range []struct {
		status CustomersCNCFProjectStatus
		on     bool
		reason string
	}{
		{CustomersCNCFProjectStatus{}, false, "Off (default: CNCF project detection pending)"},
		{CustomersCNCFProjectStatus{State: CNCFProjectNone}, false, "Off (default: no CNCF project repos)"},
		{CustomersCNCFProjectStatus{State: CNCFProjectUnavailable}, false, "Off (default: CNCF project detection unavailable)"},
		{CustomersCNCFProjectStatus{State: CNCFProjectDetected}, false, "Off (default: CNCF project detection pending)"},
		{CustomersCNCFProjectStatus{State: CNCFProjectDetected, Project: "Argo", Repo: "argoproj/argo-cd"}, true, "On (default: CNCF project detected: Argo)"},
	} {
		setCNCFProject(t, tc.status)
		d := cfg.CustomersEnrichmentDevstatsDecision()
		if d.On != tc.on || d.Reason != tc.reason || d.Source != EnrichmentSourceDefault {
			t.Errorf("%+v: decision = %+v, want on=%v reason %q", tc.status, d, tc.on, tc.reason)
		}
		if cfg.CustomersEnrichmentDevstatsEnabled() != tc.on || cfg.Customers.Enrichment.Devstats.IsEnabled() != tc.on {
			t.Errorf("%+v: enabled accessors disagree with the decision", tc.status)
		}
		if !cfg.CustomersEnrichmentDevstatsDefaultApplies() {
			t.Error("an unset devstats switch must let the default apply")
		}
	}
}

// An explicit setting always wins over the new defaults, and the env wins
// over an explicit setting.
func TestCustomersEnrichmentExplicitWinsOverDefault(t *testing.T) {
	clearEnrichmentEnv(t)
	on, off := true, false
	detected := CustomersCNCFProjectStatus{State: CNCFProjectDetected, Project: "Argo", Repo: "argoproj/argo-cd"}

	setCNCFProject(t, detected)
	cfg := &Config{}
	cfg.Customers.Enrichment.Devstats.Enabled = &off
	if d := cfg.CustomersEnrichmentDevstatsDecision(); d.On || d.Reason != "Off (set in config)" || d.Source != EnrichmentSourceConfig {
		t.Fatalf("explicit false on a CNCF-project hive = %+v, want off", d)
	}
	if cfg.CustomersEnrichmentDevstatsDefaultApplies() {
		t.Fatal("an explicit devstats value must not let the default apply")
	}
	cfg.Customers.Enrichment.Gitdm.Enabled = &off
	if d := cfg.CustomersEnrichmentGitdmDecision(); d.On || d.Reason != "Off (set in config)" {
		t.Fatalf("explicit gitdm false = %+v, want off", d)
	}

	setCNCFProject(t, CustomersCNCFProjectStatus{State: CNCFProjectNone})
	cfg.Customers.Enrichment.Devstats.Enabled = &on
	if d := cfg.CustomersEnrichmentDevstatsDecision(); !d.On || d.Reason != "On (set in config)" {
		t.Fatalf("explicit true on a non-CNCF hive = %+v, want on", d)
	}
	cfg.Customers.Enrichment.Gitdm.Enabled = &on
	if !cfg.CustomersEnrichmentGitdmEnabled() {
		t.Fatal("explicit gitdm true must stay on")
	}

	// An existing hive that saved enrichment off stays off.
	cfg.Customers.Enrichment.Enabled = &off
	for _, d := range []CustomersEnrichmentDecision{cfg.CustomersEnrichmentDecision(), cfg.CustomersEnrichmentGitdmDecision(), cfg.CustomersEnrichmentDevstatsDecision()} {
		if d.On {
			t.Fatalf("explicit enrichment false must keep everything off: %+v", d)
		}
	}
	if got := cfg.CustomersEnrichmentDevstatsDecision().Reason; got != "Off (enrichment is off)" {
		t.Fatalf("devstats reason under enrichment off = %q", got)
	}
	cfg.Customers.Enrichment.Enabled = nil

	// Env overrides win both ways.
	setCNCFProject(t, detected)
	cfg.Customers.Enrichment.Devstats.Enabled = nil
	t.Setenv(EnvCustomersEnrichmentDevstatsEnabled, "false")
	if d := cfg.CustomersEnrichmentDevstatsDecision(); d.On || d.Source != EnrichmentSourceEnv ||
		d.Reason != "Off (set by "+EnvCustomersEnrichmentDevstatsEnabled+")" {
		t.Fatalf("env false on a CNCF-project hive = %+v", d)
	}
	if cfg.CustomersEnrichmentDevstatsDefaultApplies() {
		t.Fatal("an env override must not let the default apply")
	}
	setCNCFProject(t, CustomersCNCFProjectStatus{State: CNCFProjectUnavailable})
	t.Setenv(EnvCustomersEnrichmentDevstatsEnabled, "true")
	if !cfg.CustomersEnrichmentDevstatsEnabled() {
		t.Fatal("env true must turn devstats on whatever detection says")
	}
	t.Setenv(EnvCustomersEnrichmentGitdmEnabled, "false")
	if cfg.CustomersEnrichmentGitdmEnabled() {
		t.Fatal("env false must turn the gitdm default off")
	}
	t.Setenv(EnvCustomersEnrichmentEnabled, "false")
	if cfg.CustomersEnrichmentEnabled() || cfg.CustomersEnrichmentDevstatsEnabled() {
		t.Fatal("env false on the block must turn every provider off")
	}
}

// With Customers off, neither new default turns anything on.
func TestCustomersEnrichmentDefaultsNeedCustomers(t *testing.T) {
	clearEnrichmentEnv(t)
	setCNCFProject(t, CustomersCNCFProjectStatus{State: CNCFProjectDetected, Project: "Argo", Repo: "argoproj/argo-cd"})
	off := false
	cfg := &Config{Customers: CustomersConfig{Enabled: &off}}
	for _, d := range []CustomersEnrichmentDecision{cfg.CustomersEnrichmentDecision(), cfg.CustomersEnrichmentGitdmDecision(), cfg.CustomersEnrichmentDevstatsDecision()} {
		if d.On || d.Source != EnrichmentSourceCustomersOff || d.Reason != "Off (Customers is off)" {
			t.Fatalf("Customers off: %+v, want off", d)
		}
	}
	cfg.Customers.Enabled = nil
	t.Setenv(EnvCustomersEnabled, "false")
	if cfg.CustomersEnrichmentGitdmEnabled() || cfg.CustomersEnrichmentDevstatsEnabled() {
		t.Fatal("HIVE_CUSTOMERS_ENABLED=false must keep both providers off")
	}
}

func TestCustomersEnrichmentGitdmDefault(t *testing.T) {
	clearEnrichmentEnv(t)
	setCNCFProject(t, CustomersCNCFProjectStatus{})
	on, off := true, false
	cfg := &Config{Customers: CustomersConfig{Enrichment: CustomersEnrichmentConfig{Enabled: &on}}}
	if !cfg.CustomersEnrichmentGitdmEnabled() || cfg.CustomersEnrichmentDevstatsEnabled() {
		t.Fatal("enrichment must enable gitdm, but not devstats, by default")
	}
	cfg.Customers.Enrichment.Gitdm.Enabled = &off
	if cfg.CustomersEnrichmentGitdmEnabled() {
		t.Fatal("explicit gitdm false must win")
	}
	t.Setenv(EnvCustomersEnrichmentGitdmEnabled, "true")
	if !cfg.CustomersEnrichmentGitdmEnabled() {
		t.Fatal("environment must override explicit false")
	}
	t.Setenv(EnvCustomersEnrichmentGitdmEnabled, "false")
	cfg.Customers.Enrichment.Gitdm.Enabled = &on
	if cfg.CustomersEnrichmentGitdmEnabled() {
		t.Fatal("environment false must override explicit true")
	}
	t.Setenv(EnvCustomersEnrichmentGitdmEnabled, "")
	t.Setenv(EnvCustomersEnrichmentEnabled, "true")
	var nilConfig *Config
	if !nilConfig.CustomersEnrichmentGitdmEnabled() {
		t.Fatal("environment-enabled enrichment must use the gitdm default with nil config")
	}
}

func TestCustomersEnrichmentYAMLRoundTrip(t *testing.T) {
	clearEnrichmentEnv(t)
	const doc = `customers:
  enrichment:
    enabled: true
    gitdm:
      enabled: true
      refresh_interval: 12h
    devstats:
      enabled: true
      hourly_limit: 40
    crowddev:
      enabled: true
      token_file: /data/secrets/crowd
`
	var cfg Config
	if err := yaml.Unmarshal([]byte(doc), &cfg); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !cfg.CustomersEnrichmentEnabled() || !cfg.CustomersEnrichmentGitdmEnabled() ||
		!cfg.CustomersEnrichmentDevstatsEnabled() || !cfg.CustomersEnrichmentCrowdDevEnabled() {
		t.Fatalf("switches not decoded: %+v", cfg.Customers.Enrichment)
	}
	if got := cfg.CustomersEnrichmentGitdmRefresh(); got != 12*time.Hour {
		t.Fatalf("refresh = %v", got)
	}
	if got := cfg.CustomersEnrichmentDevstatsHourlyLimit(); got != 40 {
		t.Fatalf("hourly limit = %d", got)
	}
	if got := cfg.Customers.Enrichment.CrowdDev.TokenFileOrDefault(); got != "/data/secrets/crowd" {
		t.Fatalf("token file = %q", got)
	}
	out, err := yaml.Marshal(cfg.Customers)
	if err != nil {
		t.Fatal(err)
	}
	var back CustomersConfig
	if err := yaml.Unmarshal(out, &back); err != nil {
		t.Fatal(err)
	}
	if !back.Enrichment.IsEnabled() || back.Enrichment.Gitdm.RefreshInterval != "12h" || back.Enrichment.Devstats.HourlyLimit != 40 {
		t.Fatalf("round trip lost values: %+v", back.Enrichment)
	}
}

// A provider switch needs the enrichment switch, which needs Customers.
func TestCustomersEnrichmentProviderNeedsParents(t *testing.T) {
	clearEnrichmentEnv(t)
	on, off := true, false
	cfg := &Config{Customers: CustomersConfig{Enrichment: CustomersEnrichmentConfig{
		Enabled:  &off,
		Gitdm:    CustomersEnrichmentGitdmConfig{Enabled: &on},
		Devstats: CustomersEnrichmentDevstatsConfig{Enabled: &on},
		CrowdDev: CustomersEnrichmentCrowdDevConfig{Enabled: &on},
	}}}
	if cfg.CustomersEnrichmentGitdmEnabled() || cfg.CustomersEnrichmentDevstatsEnabled() || cfg.CustomersEnrichmentCrowdDevEnabled() {
		t.Fatal("a provider must stay off while enrichment is off")
	}
	cfg.Customers.Enrichment.Enabled = &on
	if !cfg.CustomersEnrichmentGitdmEnabled() {
		t.Fatal("gitdm on once enrichment is on")
	}
	cfg.Customers.Enabled = &off
	if cfg.CustomersEnrichmentEnabled() || cfg.CustomersEnrichmentGitdmEnabled() {
		t.Fatal("enrichment must stay off while Customers is off")
	}
}

func TestCustomersEnrichmentEnvOverrides(t *testing.T) {
	clearEnrichmentEnv(t)
	on, off := true, false
	cfg := &Config{Customers: CustomersConfig{Enrichment: CustomersEnrichmentConfig{
		Enabled: &on,
		Gitdm:   CustomersEnrichmentGitdmConfig{Enabled: &off, RefreshInterval: "6h"},
		Devstats: CustomersEnrichmentDevstatsConfig{
			Enabled: &on, HourlyLimit: 10,
		},
	}}}
	t.Setenv(EnvCustomersEnrichmentGitdmEnabled, "true")
	if !cfg.CustomersEnrichmentGitdmEnabled() {
		t.Fatal("env true must win over gitdm false")
	}
	t.Setenv(EnvCustomersEnrichmentDevstatsEnabled, "false")
	if cfg.CustomersEnrichmentDevstatsEnabled() {
		t.Fatal("env false must win over devstats true")
	}
	t.Setenv(EnvCustomersEnrichmentEnabled, "false")
	if cfg.CustomersEnrichmentEnabled() || cfg.CustomersEnrichmentGitdmEnabled() {
		t.Fatal("env false on the block must turn every provider off")
	}
	t.Setenv(EnvCustomersEnrichmentEnabled, "nonsense")
	if !cfg.CustomersEnrichmentEnabled() {
		t.Fatal("an unrecognised env value leaves the saved value in charge")
	}
	t.Setenv(EnvCustomersEnrichmentGitdmRefreshInterval, "48h")
	if got := cfg.CustomersEnrichmentGitdmRefresh(); got != 48*time.Hour {
		t.Fatalf("env refresh = %v", got)
	}
	t.Setenv(EnvCustomersEnrichmentGitdmRefreshInterval, "1m")
	if got := cfg.CustomersEnrichmentGitdmRefresh(); got != MinCustomersEnrichmentGitdmRefresh {
		t.Fatalf("refresh below the floor = %v, want %v", got, MinCustomersEnrichmentGitdmRefresh)
	}
	t.Setenv(EnvCustomersEnrichmentGitdmRefreshInterval, "garbage")
	if got := cfg.CustomersEnrichmentGitdmRefresh(); got != DefaultCustomersEnrichmentGitdmRefresh {
		t.Fatalf("unparsable refresh = %v, want default", got)
	}
	t.Setenv(EnvCustomersEnrichmentDevstatsHourlyLimit, "50")
	if got := cfg.CustomersEnrichmentDevstatsHourlyLimit(); got != 50 {
		t.Fatalf("env hourly limit = %d", got)
	}
	t.Setenv(EnvCustomersEnrichmentDevstatsHourlyLimit, "100000")
	if got := cfg.CustomersEnrichmentDevstatsHourlyLimit(); got != MaxCustomersEnrichmentDevstatsHourlyLimit {
		t.Fatalf("hourly limit above the cap = %d", got)
	}
	t.Setenv(EnvCustomersEnrichmentCrowdDevTokenFile, "/tmp/elsewhere")
	if got := cfg.Customers.Enrichment.CrowdDev.TokenFileOrDefault(); got != "/tmp/elsewhere" {
		t.Fatalf("env token file = %q", got)
	}
}

func TestCustomersEnrichmentCrowdDevToken(t *testing.T) {
	clearEnrichmentEnv(t)
	path := filepath.Join(t.TempDir(), "secrets", "crowd")
	c := CustomersEnrichmentCrowdDevConfig{TokenFile: path}
	ctx := context.Background()
	if v, err := c.Token(ctx); err != nil || v != "" {
		t.Fatalf("missing file = %q, %v; want empty, nil", v, err)
	}
	if err := WriteCustomersEnrichmentSecret(ctx, path, "  tok-value \n"); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("token file: %v, %v", fi, err)
	}
	if v, err := c.Token(ctx); err != nil || v != "tok-value" {
		t.Fatalf("stored token = %q, %v", v, err)
	}
	t.Setenv(EnvCustomersEnrichmentCrowdDevToken, "from-env")
	if v, _ := c.Token(ctx); v != "from-env" {
		t.Fatalf("env token must win, got %q", v)
	}
	t.Setenv(EnvCustomersEnrichmentCrowdDevToken, "")
	if err := WriteCustomersEnrichmentSecret(ctx, path, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("an empty value must remove the file: %v", err)
	}
	if err := WriteCustomersEnrichmentSecret(ctx, path, ""); err != nil {
		t.Fatalf("clearing an absent file is not an error: %v", err)
	}
}
