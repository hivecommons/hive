package config

import (
	"testing"

	"gopkg.in/yaml.v3"
)

// colony is the only customer store (#20150): every customers.store and
// HIVE_CUSTOMERS_STORE value, the retired json and shadow included, runs the
// colony store, and only colony and colony-only are values Settings saves.
func TestCustomersStoreMode(t *testing.T) {
	t.Setenv(EnvCustomersStore, "")
	if DefaultCustomersStore != CustomersStoreColony {
		t.Fatalf("DefaultCustomersStore = %q, want colony", DefaultCustomersStore)
	}
	for _, env := range []string{"", "json", "JSON", "shadow", "colony", "colony-only", "bogus", "   "} {
		t.Setenv(EnvCustomersStore, env)
		for _, saved := range []string{"", "json", "shadow", "colony", " Colony-Only ", "colony_only_typo"} {
			for _, cfg := range []*Config{nil, {Customers: CustomersConfig{Store: saved}}} {
				if got := cfg.CustomersStoreMode(); got != CustomersStoreColonyOnly {
					t.Fatalf("env %q saved %q: mode = %q, want the colony store", env, saved, got)
				}
			}
		}
	}
	for raw, ok := range map[string]bool{"colony": true, " Colony-Only ": true, "": false, "json": false, "shadow": false, "sqlite": false} {
		if _, got := ParseCustomersStoreMode(raw); got != ok {
			t.Errorf("ParseCustomersStoreMode(%q) ok = %v, want %v", raw, got, ok)
		}
	}
}

// A retired or unknown value is reported for the startup log; colony,
// colony-only and nothing are not.
func TestRetiredCustomersStore(t *testing.T) {
	cases := []struct{ env, saved, want string }{
		{"", "", ""},
		{"", "colony", ""},
		{"colony-only", "", ""},
		{"", "json", "json"},
		{"Shadow", "", "shadow"},
		{"", "sqlite", "unknown"},
		{"colony", "json", "json"},
	}
	for _, c := range cases {
		t.Setenv(EnvCustomersStore, c.env)
		cfg := &Config{Customers: CustomersConfig{Store: c.saved}}
		if got := cfg.RetiredCustomersStore(); got != c.want {
			t.Errorf("env %q saved %q: retired = %q, want %q", c.env, c.saved, got, c.want)
		}
	}
	t.Setenv(EnvCustomersStore, "")
	if got := (*Config)(nil).RetiredCustomersStore(); got != "" {
		t.Errorf("nil config retired = %q", got)
	}
}

func TestCustomersStoreYAML(t *testing.T) {
	t.Setenv(EnvCustomersStore, "")
	var cfg Config
	if err := yaml.Unmarshal([]byte("customers:\n  store: shadow\n"), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Customers.Store != "shadow" || cfg.CustomersStoreMode() != CustomersStoreColonyOnly || cfg.RetiredCustomersStore() != "shadow" {
		t.Fatalf("saved shadow: store %q mode %q retired %q", cfg.Customers.Store, cfg.CustomersStoreMode(), cfg.RetiredCustomersStore())
	}
}

// Auto-accept is off by default, off whenever gitdm is off, and only the
// two known policies are recognised.
func TestCustomersEnrichmentAutoAccept(t *testing.T) {
	clearEnrichmentEnv(t)
	t.Setenv(EnvCustomersEnrichmentAutoAccept, "")
	for _, cfg := range []*Config{nil, {}} {
		if got := cfg.CustomersEnrichmentAutoAccept(); got != CustomersAutoAcceptOff {
			t.Fatalf("default = %q, want off", got)
		}
	}
	on, off := true, false
	cfg := &Config{Customers: CustomersConfig{Enrichment: CustomersEnrichmentConfig{
		Enabled:    &off,
		AutoAccept: "gitdm_high",
	}}}
	if got := cfg.CustomersEnrichmentAutoAccept(); got != CustomersAutoAcceptOff {
		t.Fatalf("with gitdm off the policy must be off, got %q", got)
	}
	cfg.Customers.Enrichment.Enabled = &on
	cfg.Customers.Enrichment.Gitdm.Enabled = &on
	if got := cfg.CustomersEnrichmentAutoAccept(); got != CustomersAutoAcceptGitdmHigh {
		t.Fatalf("policy = %q, want gitdm_high", got)
	}
	cfg.Customers.Enrichment.AutoAccept = "everything"
	if got := cfg.CustomersEnrichmentAutoAccept(); got != CustomersAutoAcceptOff {
		t.Fatalf("unknown policy = %q, want off", got)
	}
	t.Setenv(EnvCustomersEnrichmentAutoAccept, "gitdm_high")
	if got := cfg.CustomersEnrichmentAutoAccept(); got != CustomersAutoAcceptGitdmHigh {
		t.Fatalf("env policy = %q, want gitdm_high", got)
	}
	t.Setenv(EnvCustomersEnrichmentAutoAccept, "off")
	cfg.Customers.Enrichment.AutoAccept = "gitdm_high"
	if got := cfg.CustomersEnrichmentAutoAccept(); got != CustomersAutoAcceptOff {
		t.Fatalf("env off must win, got %q", got)
	}
}
