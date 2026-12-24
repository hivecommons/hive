package config

import "strings"

// EvidenceConfig (top-level `evidence:`) controls the per-PR review evidence
// bundles (pkg/evidence, docs/review-evidence.md) the review relay writes
// under the durable data dir (hivecommons/hive#11060).
//
// Default ON: an unset block writes unsigned bundles. Signing is opt-in
// because it needs a key the operator provisions.
type EvidenceConfig struct {
	// Enabled turns bundle writing off when explicitly false. nil means on.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// SigningKeyFile is the path to an Ed25519 private key (32-byte seed or
	// 64-byte key, hex or base64). Empty or absent means bundles are written
	// unsigned with "signed": false.
	SigningKeyFile string `yaml:"signing_key_file,omitempty" json:"signing_key_file,omitempty"`
	// Complexity controls the monthly, report-only complexity snapshot of
	// each managed repo's default branch (RFC #12062, hivecommons/hive#12363).
	Complexity ComplexityConfig `yaml:"complexity,omitempty" json:"complexity,omitempty"`
	// RulingAudit turns the report-only checked-ruling audit off when
	// explicitly false. nil means on. The audit checks each finding a
	// recorded reviewer verdict cites against the PR diff the verdict was
	// recorded for and records the result in the bundle's ruling_audit
	// block (hivecommons/hive#26175); it never gates anything.
	RulingAudit *bool `yaml:"ruling_audit,omitempty" json:"ruling_audit,omitempty"`
}

// ComplexityConfig (`evidence.complexity:`) gates the monthly complexity
// snapshot runner (pkg/evidence/complexity). Measuring is an AST pass over a
// tarball of the default branch, once a month per repo, so it is on by
// default. Static analysis (go vet, staticcheck) compiles the repo and
// downloads its modules, so it is opt-in. The same switches cover the
// advisory per-PR delta over touched Go files that review evidence bundles
// and reviewer/author kicks carry (hivecommons/hive#21516). Nothing here
// gates a merge.
type ComplexityConfig struct {
	// Enabled turns the monthly snapshot off when explicitly false. nil
	// means on.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// StaticAnalysis also runs go vet and, when installed, staticcheck over
	// the checkout and records their finding counts. Off by default: it
	// compiles the repo and downloads modules on the spoke. It also runs the
	// analyzers on PR heads, forks included, with a scrubbed environment but
	// no sandbox: the PR's go.mod chooses what is downloaded and can replace
	// modules with host paths.
	StaticAnalysis bool `yaml:"static_analysis,omitempty" json:"static_analysis,omitempty"`
	// RefactorBeads files refactor beads on the quality lane for complexity
	// and warning regressions between consecutive snapshots
	// (hivecommons/hive#21517). Off by default.
	RefactorBeads bool `yaml:"refactor_beads,omitempty" json:"refactor_beads,omitempty"`
	// RefactorBeadsWeeklyCap caps refactor beads filed per repo per rolling
	// week; <=0 means DefaultRefactorBeadsWeeklyCap. Snapshots are monthly,
	// so this is in effect the cap per snapshot; regressions over it are
	// dropped, not retried.
	RefactorBeadsWeeklyCap int `yaml:"refactor_beads_weekly_cap,omitempty" json:"refactor_beads_weekly_cap,omitempty"`
}

// DefaultRefactorBeadsWeeklyCap is the per-repo weekly refactor bead cap.
const DefaultRefactorBeadsWeeklyCap = 3

// RefactorBeadsWeeklyCapOrDefault resolves refactor_beads_weekly_cap.
func (c ComplexityConfig) RefactorBeadsWeeklyCapOrDefault() int {
	if c.RefactorBeadsWeeklyCap > 0 {
		return c.RefactorBeadsWeeklyCap
	}
	return DefaultRefactorBeadsWeeklyCap
}

// IsEnabled reports whether the monthly complexity snapshot runs (default on).
func (c ComplexityConfig) IsEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

// IsEnabled reports whether bundles are written (default on).
func (e EvidenceConfig) IsEnabled() bool {
	return e.Enabled == nil || *e.Enabled
}

// RulingAuditEnabled reports whether the checked-ruling audit runs
// (default on; it needs evidence.enabled too).
func (e EvidenceConfig) RulingAuditEnabled() bool {
	return e.RulingAudit == nil || *e.RulingAudit
}

// SigningKeyPath is the trimmed signing key path, empty when unset.
func (e EvidenceConfig) SigningKeyPath() string {
	return strings.TrimSpace(e.SigningKeyFile)
}
