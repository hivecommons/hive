package config

import (
	"fmt"
	"strings"
	"time"
)

// Draft-first PRs (hivecommons/hive#22937, part of the CI-pressure RFC
// #22638 item 9). On an opted-in repo hive-open-pr opens the PR as a draft
// and relay contributors are asked to; the hive marks it ready for review
// once the work is complete, so the repository's full PR suite runs once on
// the finished head instead of on every intermediate push.
//
//	project:
//	  draft_first: true          # hive-wide default (off when unset)
//	  draft_first_settle: 15m    # quiet head before an agent's draft is marked ready
//	  repo_policies:
//	    - repo: org/big-ci
//	      draft_first: true      # per-repo override, either way
//
// Off (the default) is byte-identical: no PR is opened as a draft, no body
// marker is written, the contributor prompt is unchanged and the ready sweep
// finds nothing to do.

const (
	// DefaultDraftFirstSettle is how long a draft-first PR's head must stay
	// unchanged before the hive marks it ready.
	DefaultDraftFirstSettle = 15 * time.Minute
	// MinDraftFirstSettle and MaxDraftFirstSettle bound draft_first_settle.
	MinDraftFirstSettle = time.Minute
	MaxDraftFirstSettle = 24 * time.Hour
)

// RepoDraftFirst reports whether PRs opened in repo start as drafts: the
// repo's repo_policies[].draft_first when set, otherwise project.draft_first.
func (c *Config) RepoDraftFirst(repo string) bool {
	if c == nil {
		return false
	}
	if rp, ok := c.RepoPolicyFor(repo); ok && rp.DraftFirst != nil {
		return *rp.DraftFirst
	}
	return c.Project.DraftFirst
}

// DraftFirstSettleDuration is project.draft_first_settle, or
// DefaultDraftFirstSettle when unset or invalid (validation refuses an
// invalid value at load, so the fallback only covers a nil config).
func (c *Config) DraftFirstSettleDuration() time.Duration {
	if c == nil {
		return DefaultDraftFirstSettle
	}
	d, err := parseDraftFirstSettle(c.Project.DraftFirstSettle)
	if err != nil {
		return DefaultDraftFirstSettle
	}
	return d
}

func parseDraftFirstSettle(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return DefaultDraftFirstSettle, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, err
	}
	if d < MinDraftFirstSettle || d > MaxDraftFirstSettle {
		return 0, fmt.Errorf("must be between %s and %s", MinDraftFirstSettle, MaxDraftFirstSettle)
	}
	return d, nil
}

// validateDraftFirst refuses a draft_first_settle that is not a duration in
// range. It is a new key, so it is strict.
func (c *Config) validateDraftFirst() error {
	if _, err := parseDraftFirstSettle(c.Project.DraftFirstSettle); err != nil {
		return fmt.Errorf("project.draft_first_settle: invalid value %q: %v", c.Project.DraftFirstSettle, err)
	}
	return nil
}
