package config

import "strings"

// EnvWireUsageLedger overrides tokens.wire_ledger.enabled at process start.
const EnvWireUsageLedger = "HIVE_WIRE_USAGE_LEDGER"

// TokensConfig groups token-accounting knobs. ADR-0027
// (docs/adr/0027-hybrid-wire-and-transcript-cost-accounting.md) owns the
// semantics; every block here is off by default.
type TokensConfig struct {
	// WireLedger gates the proxy's append-only, metadata-only per-request
	// usage ledger (ADR-0027 phase P1, #21093). Off (the default) means the
	// ledger is never built: no request id is minted, nothing is written, and
	// the existing cumulative inference sink path is byte-identical.
	WireLedger WireLedgerConfig `yaml:"wire_ledger,omitempty" json:"wire_ledger,omitempty"`
	// Source selects where token usage is read from (hivecommons/hive#26111).
	// Nil, the default, is mode current: Hive's own scanners only. See
	// TokenSourceConfig.
	Source *TokenSourceConfig `yaml:"source,omitempty" json:"source,omitempty"`
}

// WireLedgerConfig is `tokens.wire_ledger:`. It records metadata only: agent,
// backend, provider, model, token counts, cache counts, timings, outcome and
// the upstream request id when one is present. It never records a prompt,
// completion, header, URL, query string or credential, and it changes no
// policy decision or usage total.
type WireLedgerConfig struct {
	// Enabled turns the ledger on. The default (false) is off.
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
}

// WireLedgerEnabled resolves the knob: the environment variable (accepting the
// same true/false spellings as other Hive booleans) wins over the YAML value.
// An unrecognized environment value is ignored, leaving the YAML value.
func (c TokensConfig) WireLedgerEnabled(getenv func(string) string) bool {
	if getenv != nil {
		switch strings.ToLower(strings.TrimSpace(getenv(EnvWireUsageLedger))) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off":
			return false
		}
	}
	return c.WireLedger.Enabled
}
