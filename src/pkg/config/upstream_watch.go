package config

import (
	"fmt"
	"path"
	"sort"
	"strings"
	"time"
)

// Upstream watch source names (hivecommons/hive#9963).
const (
	UpstreamSourceReleases = "releases"
	UpstreamSourcePRs      = "prs"
	// UpstreamSourceCommits watches one upstream branch's direct commits and
	// files a single rolling sync issue for the ones that did not arrive as
	// a merged pull request or release.
	UpstreamSourceCommits = "commits"

	DefaultUpstreamWatchInterval = 6 * time.Hour
	DefaultUpstreamWatchLabel    = "upstream/port"
)

// UpstreamWatchConfig declares, per repo, the upstream a fork follows and the
// volume-control filters the upstream watch applies (hivecommons/hive#9966).
// Config only: polling and issue filing live elsewhere. Zero value: off.
type UpstreamWatchConfig struct {
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Interval is how often the watch polls. Zero means
	// DefaultUpstreamWatchInterval.
	Interval time.Duration `yaml:"interval,omitempty" json:"interval,omitempty"`
	// Repos is keyed by a repo listed in project.repos (bare name or
	// org-qualified).
	Repos map[string]UpstreamWatchRepo `yaml:"repos,omitempty" json:"repos,omitempty"`
}

// UpstreamWatchRepo is the per-repo upstream declaration and filters.
type UpstreamWatchRepo struct {
	// Upstream is the owner/repo this repo follows. Empty means it is resolved
	// from the GitHub fork parent at runtime; an explicit value wins.
	Upstream string `yaml:"upstream,omitempty" json:"upstream,omitempty"`
	// Sources selects what to watch: "releases", "prs", "commits". Empty
	// means releases and prs (the pre-commits default).
	Sources []string `yaml:"sources,omitempty" json:"sources,omitempty"`
	// Branch is the upstream branch the "commits" source watches. Empty
	// means the upstream's default branch.
	Branch string `yaml:"branch,omitempty" json:"branch,omitempty"`
	// PRLabels restricts merged PRs to those carrying one of these labels.
	// Empty means all merged PRs.
	PRLabels []string `yaml:"pr_labels,omitempty" json:"pr_labels,omitempty"`
	// ExcludePaths are path globs for upstream files the fork keeps but does
	// not support, in the auto_merge.human_merge_paths syntax ("dir/**" for a
	// whole directory). A touched file that matches one does not count toward
	// applicability, so an upstream change touching only such files is
	// skipped instead of filed. Empty means no exclusions.
	ExcludePaths []string `yaml:"exclude_paths,omitempty" json:"exclude_paths,omitempty"`
	// MaxIssuesPerRun caps issues filed per run. Zero means no cap.
	MaxIssuesPerRun int `yaml:"max_issues_per_run,omitempty" json:"max_issues_per_run,omitempty"`
	// Label is applied to filed issues. Empty means DefaultUpstreamWatchLabel.
	Label string `yaml:"label,omitempty" json:"label,omitempty"`
	// StartFrom (YYYY-MM-DD) is where the fork's first watch pass starts,
	// instead of the fork's last commit in common with its upstream. It is
	// ignored once the fork has upstream-watch history.
	StartFrom string `yaml:"start_from,omitempty" json:"start_from,omitempty"`
	// Candidates turns on the reverse direction (hivecommons/hive#23142):
	// merged hive-authored fix PRs in the fork whose code-only diff still
	// applies to the upstream default branch are labelled
	// UpstreamCandidateLabel. Nothing is written to the upstream. Off by
	// default.
	Candidates bool `yaml:"candidates,omitempty" json:"candidates,omitempty"`
	// CandidatesSince (YYYY-MM-DD) is the merge date the candidates backfill
	// starts from. Empty means StartFrom, else the fork point. Changing it
	// restarts the scan from the new date; PRs already checked are not
	// checked again.
	CandidatesSince string `yaml:"candidates_since,omitempty" json:"candidates_since,omitempty"`
}

// UpstreamCandidateLabel is the label the candidates pass puts on a merged
// fork fix PR whose change the upstream still lacks.
const UpstreamCandidateLabel = "upstream-candidate"

// CandidatesSinceTime returns candidates_since as 00:00 UTC on that date; ok
// is false when it is unset or not a valid YYYY-MM-DD date.
func (r UpstreamWatchRepo) CandidatesSinceTime() (time.Time, bool) {
	return parseUpstreamWatchDate(r.CandidatesSince)
}

// UpstreamWatchStartFromLayout is the date layout start_from is written in.
const UpstreamWatchStartFromLayout = time.DateOnly

// StartFromTime returns start_from as 00:00 UTC on that date; ok is false
// when it is unset or not a valid YYYY-MM-DD date.
func (r UpstreamWatchRepo) StartFromTime() (time.Time, bool) {
	return parseUpstreamWatchDate(r.StartFrom)
}

func parseUpstreamWatchDate(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	t, err := time.ParseInLocation(UpstreamWatchStartFromLayout, raw, time.UTC)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

var upstreamSources = []string{UpstreamSourceReleases, UpstreamSourcePRs}

// WantsSource reports whether the config enables name. An empty Sources list
// enables releases and prs only; commits is opt-in because it can file work
// for every direct push to the watched branch.
func (r UpstreamWatchRepo) WantsSource(name string) bool {
	if len(r.Sources) == 0 {
		return name == UpstreamSourceReleases || name == UpstreamSourcePRs
	}
	for _, s := range r.Sources {
		if s == name {
			return true
		}
	}
	return false
}

func (c *Config) applyUpstreamWatchDefaults() {
	w := &c.UpstreamWatch
	// An absent block stays the zero value so Save() does not materialise it.
	if !w.Enabled && len(w.Repos) == 0 {
		return
	}
	if w.Interval == 0 {
		w.Interval = DefaultUpstreamWatchInterval
	}
	for key, r := range w.Repos {
		if len(r.Sources) == 0 {
			r.Sources = append([]string(nil), upstreamSources...)
		}
		if strings.TrimSpace(r.Label) == "" {
			r.Label = DefaultUpstreamWatchLabel
		}
		w.Repos[key] = r
	}
}

func (c *Config) validateUpstreamWatch() error {
	w := c.UpstreamWatch
	if w.Interval < 0 {
		return fmt.Errorf("upstream_watch: interval must not be negative, got %s", w.Interval)
	}
	known := make(map[string]bool, len(c.Project.Repos))
	for _, r := range c.Project.Repos {
		known[strings.ToLower(r)] = true
	}
	keys := make([]string, 0, len(w.Repos))
	for k := range w.Repos {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		r := w.Repos[key]
		bare, _ := NormalizeRepoForOrg(c.Project.Org, key)
		if !known[strings.ToLower(bare)] {
			return fmt.Errorf("upstream_watch.repos: %q is not listed in project.repos", key)
		}
		if r.Upstream != "" && !validOwnerRepo(r.Upstream) {
			return fmt.Errorf("upstream_watch.repos[%s]: invalid upstream %q (must be owner/repo)", key, r.Upstream)
		}
		for _, s := range r.Sources {
			if s != UpstreamSourceReleases && s != UpstreamSourcePRs && s != UpstreamSourceCommits {
				return fmt.Errorf("upstream_watch.repos[%s]: invalid source %q (must be %s, %s or %s)", key, s, UpstreamSourceReleases, UpstreamSourcePRs, UpstreamSourceCommits)
			}
		}
		if branch := strings.TrimSpace(r.Branch); branch != "" && !validUpstreamBranch(branch) {
			return fmt.Errorf("upstream_watch.repos[%s]: invalid branch %q", key, r.Branch)
		}
		if r.MaxIssuesPerRun < 0 {
			return fmt.Errorf("upstream_watch.repos[%s]: max_issues_per_run must be positive, got %d", key, r.MaxIssuesPerRun)
		}
		for _, p := range r.ExcludePaths {
			if strings.TrimSpace(p) == "" {
				return fmt.Errorf("upstream_watch.repos[%s]: exclude_paths must not contain a blank pattern", key)
			}
			if _, err := path.Match(p, ""); err != nil {
				return fmt.Errorf("upstream_watch.repos[%s]: invalid exclude_paths pattern %q: %v", key, p, err)
			}
		}
		if strings.TrimSpace(r.StartFrom) != "" {
			if _, ok := r.StartFromTime(); !ok {
				return fmt.Errorf("upstream_watch.repos[%s]: invalid start_from %q (must be a YYYY-MM-DD date)", key, r.StartFrom)
			}
		}
		if strings.TrimSpace(r.CandidatesSince) != "" {
			if _, ok := r.CandidatesSinceTime(); !ok {
				return fmt.Errorf("upstream_watch.repos[%s]: invalid candidates_since %q (must be a YYYY-MM-DD date)", key, r.CandidatesSince)
			}
		}
	}
	return nil
}

func validOwnerRepo(s string) bool {
	owner, repo, ok := strings.Cut(s, "/")
	return ok && owner != "" && repo != "" && !strings.ContainsAny(s, " \t") && strings.Count(s, "/") == 1
}

// validUpstreamBranch applies git's own ref-name rules to a configured
// branch: no whitespace, control characters, ~^:?*[\ or "..", and no leading
// or trailing slash.
func validUpstreamBranch(b string) bool {
	if b == "" || strings.HasPrefix(b, "/") || strings.HasSuffix(b, "/") ||
		strings.Contains(b, "//") || strings.Contains(b, "..") || strings.Contains(b, "@{") ||
		strings.HasSuffix(b, ".lock") {
		return false
	}
	for _, r := range b {
		if r <= ' ' || r == 0x7f || strings.ContainsRune(`~^:?*[\`, r) {
			return false
		}
	}
	return true
}

// ApplyUpstreamWatchDefaults fills the upstream_watch defaults the loader
// applies, so a block written by the dashboard reads the same in memory as it
// will after the next load.
func (c *Config) ApplyUpstreamWatchDefaults() { c.applyUpstreamWatchDefaults() }

// ValidateUpstreamWatch runs the loader's upstream_watch validation, so the
// dashboard write path rejects a block the next load would refuse.
func (c *Config) ValidateUpstreamWatch() error { return c.validateUpstreamWatch() }

// ClearUpstreamWatchRepos drops every upstream_watch.repos entry. It is used
// when a repo-list save moves the hive to another org, where bare keys from
// the previous org must not silently retarget to same-named repos.
func (c *Config) ClearUpstreamWatchRepos() bool {
	if c == nil || len(c.UpstreamWatch.Repos) == 0 {
		return false
	}
	c.UpstreamWatch.Repos = nil
	return true
}

// PruneUpstreamWatchToWatched drops upstream_watch.repos entries for repos no
// longer listed in project.repos, which validateUpstreamWatch would otherwise
// reject on the next load.
func (c *Config) PruneUpstreamWatchToWatched() bool {
	if c == nil || len(c.UpstreamWatch.Repos) == 0 {
		return false
	}
	known := make(map[string]bool, len(c.Project.Repos))
	for _, r := range c.Project.Repos {
		known[strings.ToLower(r)] = true
	}
	changed := false
	for key := range c.UpstreamWatch.Repos {
		bare, _ := NormalizeRepoForOrg(c.Project.Org, key)
		if !known[strings.ToLower(bare)] {
			delete(c.UpstreamWatch.Repos, key)
			changed = true
		}
	}
	if len(c.UpstreamWatch.Repos) == 0 {
		c.UpstreamWatch.Repos = nil
	}
	return changed
}
