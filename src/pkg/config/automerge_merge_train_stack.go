package config

import (
	"fmt"
	"strings"
	"time"
)

// MergeTrainStackConfig is auto_merge.merge_train.stack: the ready members of
// a merge train tested as a stack on throwaway refs (hivecommons/hive#26315).
// It is off, and changes nothing, until a repository is listed in Repos.
type MergeTrainStackConfig struct {
	// Repos are the repositories that opted in.
	Repos []MergeTrainStackRepo `yaml:"repos,omitempty" json:"repos,omitempty"`
	// Depth is how many members are tested at once (default
	// DefaultMergeTrainStackDepth). A repository's own depth wins.
	Depth int `yaml:"depth,omitempty" json:"depth,omitempty"`
	// MaxPerRepo caps the bases of one repository that have a stack at the
	// same time (default DefaultMergeTrainStackMaxPerRepo).
	MaxPerRepo int `yaml:"max_per_repo,omitempty" json:"max_per_repo,omitempty"`
	// RerunFailed tests a failed ref once more before its member is ejected.
	RerunFailed bool `yaml:"rerun_failed,omitempty" json:"rerun_failed,omitempty"`
	// ProofTimeout is how long a ref may wait for its required checks
	// (default DefaultMergeTrainStackProofTimeout).
	ProofTimeout string `yaml:"proof_timeout,omitempty" json:"proof_timeout,omitempty"`
	// CheckEvery is how often a stack's refs and base are read (default
	// DefaultMergeTrainStackCheckEvery). It bounds the API calls of a wait.
	CheckEvery string `yaml:"check_every,omitempty" json:"check_every,omitempty"`
}

// MergeTrainStackRepo opts one repository in.
type MergeTrainStackRepo struct {
	// Repo is owner/repo.
	Repo string `yaml:"repo" json:"repo"`
	// RequiredChecks are the check names that must all succeed on a ref for
	// it to be a proof. At least one is required.
	RequiredChecks []string `yaml:"required_checks" json:"required_checks"`
	// Depth overrides the hive-wide depth for this repository.
	Depth int `yaml:"depth,omitempty" json:"depth,omitempty"`
}

const (
	// DefaultMergeTrainStackDepth: at one failure in ten, three members
	// waste about 0.3 CI runs a round for up to three merges.
	DefaultMergeTrainStackDepth = 3
	// DefaultMergeTrainStackMaxPerRepo: one base at a time.
	DefaultMergeTrainStackMaxPerRepo = 1
	// DefaultMergeTrainStackProofTimeout is twice the longest CI run (30 to
	// 44 minutes) on the hives that reported hivecommons/hive#26258.
	DefaultMergeTrainStackProofTimeout = 90 * time.Minute
	// DefaultMergeTrainStackCheckEvery keeps a 40-minute wait under 15 reads
	// per ref.
	DefaultMergeTrainStackCheckEvery = 3 * time.Minute
)

// Find returns the entry of repo (owner/repo, any case).
func (s MergeTrainStackConfig) Find(repo string) (MergeTrainStackRepo, bool) {
	for _, r := range s.Repos {
		if strings.EqualFold(strings.TrimSpace(r.Repo), strings.TrimSpace(repo)) {
			return r, true
		}
	}
	return MergeTrainStackRepo{}, false
}

// EffectiveDepth is the depth for an entry.
func (s MergeTrainStackConfig) EffectiveDepth(r MergeTrainStackRepo) int {
	switch {
	case r.Depth > 0:
		return r.Depth
	case s.Depth > 0:
		return s.Depth
	}
	return DefaultMergeTrainStackDepth
}

// EffectiveMaxPerRepo applies the default cap.
func (s MergeTrainStackConfig) EffectiveMaxPerRepo() int {
	if s.MaxPerRepo <= 0 {
		return DefaultMergeTrainStackMaxPerRepo
	}
	return s.MaxPerRepo
}

// EffectiveProofTimeout parses ProofTimeout with its default.
func (s MergeTrainStackConfig) EffectiveProofTimeout() time.Duration {
	return parseDurationOr(s.ProofTimeout, DefaultMergeTrainStackProofTimeout)
}

// EffectiveCheckEvery parses CheckEvery with its default.
func (s MergeTrainStackConfig) EffectiveCheckEvery() time.Duration {
	return parseDurationOr(s.CheckEvery, DefaultMergeTrainStackCheckEvery)
}

// Validate rejects an entry that could never prove anything and values that
// do not parse.
func (s MergeTrainStackConfig) Validate() error {
	const at = "auto_merge.merge_train.stack"
	seen := map[string]bool{}
	for i, r := range s.Repos {
		name := strings.ToLower(strings.TrimSpace(r.Repo))
		if owner, repo, ok := strings.Cut(name, "/"); !ok || owner == "" || repo == "" || strings.Contains(repo, "/") {
			return fmt.Errorf("%s.repos[%d].repo must be owner/repo, got %q", at, i, r.Repo)
		}
		if seen[name] {
			return fmt.Errorf("%s.repos lists %s twice", at, r.Repo)
		}
		seen[name] = true
		if len(r.RequiredChecks) == 0 {
			return fmt.Errorf("%s.repos[%d].required_checks must name at least one check", at, i)
		}
		for _, check := range r.RequiredChecks {
			if strings.TrimSpace(check) == "" {
				return fmt.Errorf("%s.repos[%d].required_checks has an empty name", at, i)
			}
		}
		if r.Depth < 0 {
			return fmt.Errorf("%s.repos[%d].depth must not be negative, got %d", at, i, r.Depth)
		}
	}
	if s.Depth < 0 {
		return fmt.Errorf("%s.depth must not be negative, got %d", at, s.Depth)
	}
	if s.MaxPerRepo < 0 {
		return fmt.Errorf("%s.max_per_repo must not be negative, got %d", at, s.MaxPerRepo)
	}
	for _, d := range []struct{ name, raw string }{{"proof_timeout", s.ProofTimeout}, {"check_every", s.CheckEvery}} {
		if raw := strings.TrimSpace(d.raw); raw != "" {
			if v, err := time.ParseDuration(raw); err != nil || v <= 0 {
				return fmt.Errorf("%s.%s must be a positive duration, got %q", at, d.name, raw)
			}
		}
	}
	return nil
}
