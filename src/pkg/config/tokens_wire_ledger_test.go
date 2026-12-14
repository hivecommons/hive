package config

import (
	"testing"

	"gopkg.in/yaml.v3"
)

// The wire usage ledger is off unless configured; the env override wins over
// YAML and accepts the repo's boolean spellings.
func TestTokensConfigWireLedgerEnabled(t *testing.T) {
	env := func(v string) func(string) string {
		return func(string) string { return v }
	}

	var c TokensConfig
	if c.WireLedgerEnabled(env("")) {
		t.Fatal("default must be off")
	}
	if c.WireLedgerEnabled(nil) {
		t.Fatal("nil getenv must default to off")
	}

	c.WireLedger.Enabled = true
	if !c.WireLedgerEnabled(env("")) {
		t.Fatal("yaml enabled: true must turn it on")
	}
	if c.WireLedgerEnabled(env("off")) {
		t.Fatal("HIVE_WIRE_USAGE_LEDGER=off must win over yaml")
	}

	c.WireLedger.Enabled = false
	for _, v := range []string{"1", "true", "YES", " on "} {
		if !c.WireLedgerEnabled(env(v)) {
			t.Fatalf("env %q must enable", v)
		}
	}
	for _, v := range []string{"0", "false", "NO", "off"} {
		if c.WireLedgerEnabled(env(v)) {
			t.Fatalf("env %q must disable", v)
		}
	}
	// An unrecognized value is ignored, leaving the YAML value.
	c.WireLedger.Enabled = true
	if !c.WireLedgerEnabled(env("maybe")) {
		t.Fatal("unrecognized env must not override yaml")
	}
}

// The YAML shape is `tokens.wire_ledger.enabled`.
func TestTokensConfigWireLedgerYAML(t *testing.T) {
	var cfg Config
	if err := yaml.Unmarshal([]byte("tokens:\n  wire_ledger:\n    enabled: true\n"), &cfg); err != nil {
		t.Fatal(err)
	}
	if !cfg.Tokens.WireLedger.Enabled {
		t.Fatal("tokens.wire_ledger.enabled did not decode")
	}
}
