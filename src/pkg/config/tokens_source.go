package config

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Token-metering source modes (tokens.source.mode). The accepted design is
// src/docs/design/token-metering-ccusage.md; the workstream is
// hivecommons/hive#26111.
const (
	// TokenSourceModeCurrent keeps every backend on Hive's own scanners. It is
	// the default, and the only behavior any release has shipped so far.
	TokenSourceModeCurrent = "current"
	// TokenSourceModeCCUsage reads the configured backends through the pinned
	// ccusage binary.
	TokenSourceModeCCUsage = "ccusage"
	// TokenSourceModeHybrid makes ccusage authoritative only for backends that
	// have completed cutover; the rest, and Bob, stay on Hive's scanners.
	TokenSourceModeHybrid = "hybrid"
)

// CCUsageBackends are the Hive backends the pinned ccusage release can read
// with a focused `ccusage <backend> session` report. Bob, Aider and Muse
// have no ccusage adapter, so they are not here and keep Hive's scanners.
// Antigravity (agy) is listed by the design but ccusage 20.0.20 ships no
// focused command for it, so it stays out until one exists.
var CCUsageBackends = map[string]bool{
	"claude":   true,
	"codex":    true,
	"copilot":  true,
	"gemini":   true,
	"goose":    true,
	"kilo":     true,
	"opencode": true,
	"pi":       true,
}

// TokenSourceConfig is `tokens.source:`. It selects where token usage is read
// from. Leaving it out means mode current: Hive's scanners only.
//
// Totals do not depend on this block yet: every mode reports the same totals
// as current. In mode ccusage or hybrid the collector runs the backends in
// ccusage.parallel_diff through ccusage next to Hive's scanners and reports the
// deltas in diagnostics (stage 3 of #26111, report-only). The ccusage side
// reads the same session trees the scanners read, pointed there through the
// per-backend environment (CLAUDE_CONFIG_DIR, CODEX_HOME, GEMINI_DATA_DIR or
// HOME), so the deltas measure parser agreement rather than directory layout.
// Per-backend cutover (stage 4) is the first stage that changes totals.
type TokenSourceConfig struct {
	// Mode is current (the default), ccusage or hybrid.
	Mode string `yaml:"mode,omitempty" json:"mode,omitempty"`
	// CCUsage configures the pinned ccusage binary. Required unless Mode is
	// current.
	CCUsage CCUsageSourceConfig `yaml:"ccusage,omitempty" json:"ccusage,omitempty"`
}

// CCUsageSourceConfig is `tokens.source.ccusage:`. There is no offline knob:
// Hive always runs ccusage with --offline, so metering adds no network egress.
type CCUsageSourceConfig struct {
	// Path is the absolute path of the ccusage binary bundled in the image.
	// Hive never fetches or installs it.
	Path string `yaml:"path,omitempty" json:"path,omitempty"`
	// Version is the exact ccusage release the binary must report. A binary
	// reporting anything else is a source failure.
	Version string `yaml:"version,omitempty" json:"version,omitempty"`
	// Backends are the Hive backends read through ccusage; each must be in
	// CCUsageBackends.
	Backends []string `yaml:"backends,omitempty" json:"backends,omitempty"`
	// ParallelDiff are backends run through both ccusage and Hive's scanners
	// so their deltas can be reported without changing totals. Each must also
	// be in Backends.
	ParallelDiff []string `yaml:"parallel_diff,omitempty" json:"parallel_diff,omitempty"`
}

// SourceMode resolves tokens.source.mode, defaulting to current.
func (c TokensConfig) SourceMode() string {
	if c.Source == nil {
		return TokenSourceModeCurrent
	}
	mode := strings.ToLower(strings.TrimSpace(c.Source.Mode))
	if mode == "" {
		return TokenSourceModeCurrent
	}
	return mode
}

// ValidateSource checks tokens.source. Mode current needs nothing else; the
// ccusage and hybrid modes need a pinned, absolute binary and known backends.
func (c TokensConfig) ValidateSource() error {
	mode := c.SourceMode()
	switch mode {
	case TokenSourceModeCurrent:
		return nil
	case TokenSourceModeCCUsage, TokenSourceModeHybrid:
	default:
		return fmt.Errorf("tokens.source.mode %q: want %s, %s or %s", mode, TokenSourceModeCurrent, TokenSourceModeCCUsage, TokenSourceModeHybrid)
	}
	cc := c.Source.CCUsage
	if strings.TrimSpace(cc.Path) == "" || !filepath.IsAbs(cc.Path) {
		return fmt.Errorf("tokens.source.ccusage.path %q: mode %s needs the absolute path of the bundled ccusage binary", cc.Path, mode)
	}
	if strings.TrimSpace(cc.Version) == "" {
		return fmt.Errorf("tokens.source.ccusage.version: mode %s needs the exact pinned ccusage version", mode)
	}
	if len(cc.Backends) == 0 {
		return fmt.Errorf("tokens.source.ccusage.backends: mode %s needs at least one backend", mode)
	}
	listed := make(map[string]bool, len(cc.Backends))
	for _, b := range cc.Backends {
		if !CCUsageBackends[b] {
			return fmt.Errorf("tokens.source.ccusage.backends: %q has no ccusage adapter", b)
		}
		listed[b] = true
	}
	for _, b := range cc.ParallelDiff {
		if !listed[b] {
			return fmt.Errorf("tokens.source.ccusage.parallel_diff: %q is not in tokens.source.ccusage.backends", b)
		}
	}
	return nil
}
