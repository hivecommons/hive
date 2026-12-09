package apphealth

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// GitHub App permission preflight (hivecommons/hive#22441).
//
// The App banner used to classify only installation/authentication failures. A
// MISSING permission — the one silent degradation that drains API budget or
// parks work — was discovered lazily, on the first operation that hit it. This
// file turns the installation's granted permission map
// (GET /app/installations/{id} → permissions) into an explicit list of gaps
// against the permissions the hive's ENABLED features actually need.
//
// The requirement set is a table (permissionRules below), not a hardcoded
// list, so a new feature adds one entry with its predicate instead of teaching
// every caller a new permission name.

// Permission names as GitHub reports them in an installation's permission map.
const (
	PermissionIssues            = "issues"
	PermissionPullRequests      = "pull_requests"
	PermissionContents          = "contents"
	PermissionChecks            = "checks"
	PermissionWorkflows         = "workflows"
	PermissionOrganizationHooks = "organization_hooks"
)

// Permission levels. "admin" satisfies "write"; "write" satisfies "read".
const (
	PermissionLevelRead  = "read"
	PermissionLevelWrite = "write"
)

// PermissionRequirement names one permission a feature needs, the level it
// needs it at, and the feature that needs it (for banner copy).
type PermissionRequirement struct {
	Permission string
	Level      string
	Feature    string
}

// String renders the requirement the way GitHub's UI spells it: "issues: write".
func (r PermissionRequirement) String() string {
	return r.Permission + ": " + r.Level
}

// permissionRule binds a requirement to the predicate that decides whether the
// hive's configuration enables the feature that needs it.
type permissionRule struct {
	req     PermissionRequirement
	enabled func(*config.Config) bool
}

// hasRepos reports whether the hive is configured to work on at least one
// repository. Every permission below is pointless without one, so nothing is
// required on a hive that has no GitHub repos (for example a pure advisor
// hive with no project.repos).
func hasRepos(cfg *config.Config) bool {
	if cfg == nil {
		return false
	}
	p := cfg.Project
	return p.ForgeKind() == config.ForgeGitHub && strings.TrimSpace(p.Org) != "" && len(p.Repos) > 0
}

// webhooksConfigured reports whether THIS hive can verify GitHub deliveries:
// a generated/env secret (github-signed) or a hub-delivered relay key
// (relay (hub-signed)). Both are per-hive; there is no fleet-wide secret
// (see pkg/github/webhook_secret.go and the config invariant test).
func webhooksConfigured() bool {
	return github.WebhookSecret() != "" || github.WebhookRelayKey() != ""
}

// permissionRules is THE table. Add an entry here when a feature needs a new
// App permission; RequiredPermissions and the preflight banner pick it up
// automatically.
var permissionRules = []permissionRule{
	{
		req:     PermissionRequirement{Permission: PermissionIssues, Level: PermissionLevelWrite, Feature: "issue tracking, digests and review comments"},
		enabled: hasRepos,
	},
	{
		req:     PermissionRequirement{Permission: PermissionPullRequests, Level: PermissionLevelWrite, Feature: "opening and updating pull requests"},
		enabled: hasRepos,
	},
	{
		req:     PermissionRequirement{Permission: PermissionContents, Level: PermissionLevelRead, Feature: "reading repository contents and checks"},
		enabled: hasRepos,
	},
	{
		req:     PermissionRequirement{Permission: PermissionChecks, Level: PermissionLevelRead, Feature: "reading CI check runs and statuses"},
		enabled: hasRepos,
	},
	{
		// The contributor lane may merge or push a PR that edits
		// .github/workflows/**; GitHub rejects that without workflows: write.
		req:     PermissionRequirement{Permission: PermissionWorkflows, Level: PermissionLevelWrite, Feature: "merging or pushing changes under .github/workflows/"},
		enabled: func(cfg *config.Config) bool { return hasRepos(cfg) && cfg.AutoMerge.ContributorLane.IsEnabled() },
	},
	{
		// Needed only for the one-click "Create webhook for me" action; a
		// manually created webhook works without it. Still reported because a
		// hive that configured webhooks and then hits the 412 path needs the
		// same remedy, and silently lacking it is what motivated #22441.
		req:     PermissionRequirement{Permission: PermissionOrganizationHooks, Level: PermissionLevelWrite, Feature: "creating the GitHub webhook automatically"},
		enabled: func(cfg *config.Config) bool { return hasRepos(cfg) && webhooksConfigured() },
	},
}

// CompiledPermissionsVersion is the version of permissionRules on the same
// scale as the hub's desired-permissions manifest version (#22483). Bump it
// when a rule is added or a level is raised, so a hub manifest written before
// that change (a lower version) is not merged over this build's newer table.
const CompiledPermissionsVersion = 1

// PermissionManifest is the hub-published desired-permissions manifest, as
// served by GET /api/hub/permissions-manifest (#22483). It mirrors
// hub.PermissionsManifest; this package cannot import pkg/hub.
type PermissionManifest struct {
	AppSlug     string                    `json:"app_slug"`
	Version     int                       `json:"version"`
	Permissions []PermissionManifestEntry `json:"permissions"`
}

// PermissionManifestEntry is one manifest permission (hub.ManifestPermission).
// MinHiveVersion, when set, is the first hive release whose features use the
// permission; an older hive skips the entry.
type PermissionManifestEntry struct {
	Name           string `json:"name"`
	Level          string `json:"level"`
	Feature        string `json:"feature,omitempty"`
	MinHiveVersion string `json:"min_hive_version,omitempty"`
	Rationale      string `json:"rationale,omitempty"`
	Since          string `json:"since,omitempty"`
}

// MergePermissionManifest merges the hub manifest into the compiled
// requirements (hivecommons/hive#22484): the union of both, the highest level
// winning for a permission both name, and a permission only the manifest
// names appended in manifest order. The manifest is not merged (applied is
// false, compiled is returned unchanged) when it is nil, older than
// CompiledPermissionsVersion, or published for a different App than appSlug.
// An entry whose min_hive_version is newer than hiveVersion, or whose level is
// not read, write or admin, is skipped.
func MergePermissionManifest(compiled []PermissionRequirement, m *PermissionManifest, appSlug, hiveVersion string) (merged []PermissionRequirement, applied bool) {
	if m == nil || m.Version < CompiledPermissionsVersion {
		return compiled, false
	}
	if appSlug = strings.TrimSpace(appSlug); appSlug != "" && !strings.EqualFold(appSlug, strings.TrimSpace(m.AppSlug)) {
		return compiled, false
	}
	merged = make([]PermissionRequirement, len(compiled), len(compiled)+len(m.Permissions))
	copy(merged, compiled)
	index := make(map[string]int, len(merged))
	for i, r := range merged {
		index[r.Permission] = i
	}
	for _, e := range m.Permissions {
		name := strings.TrimSpace(e.Name)
		level := strings.ToLower(strings.TrimSpace(e.Level))
		if name == "" || permissionLevelRank(level) == 0 {
			continue
		}
		if mv := strings.TrimSpace(e.MinHiveVersion); mv != "" && !hiveVersionAtLeast(hiveVersion, mv) {
			continue
		}
		req := PermissionRequirement{Permission: name, Level: level, Feature: e.Feature}
		i, ok := index[name]
		if !ok {
			index[name] = len(merged)
			merged = append(merged, req)
			continue
		}
		if permissionLevelRank(level) > permissionLevelRank(merged[i].Level) {
			if strings.TrimSpace(req.Feature) == "" {
				req.Feature = merged[i].Feature
			}
			merged[i] = req
		}
	}
	return merged, true
}

// RequiredPermissionsWithManifest is RequiredPermissions merged with the hub
// manifest (MergePermissionManifest). A hive with no GitHub repos requires
// nothing from either source, matching the compiled table's predicates.
func RequiredPermissionsWithManifest(cfg *config.Config, m *PermissionManifest, appSlug, hiveVersion string) ([]PermissionRequirement, bool) {
	compiled := RequiredPermissions(cfg)
	if !hasRepos(cfg) {
		return compiled, false
	}
	return MergePermissionManifest(compiled, m, appSlug, hiveVersion)
}

// hiveVersionAtLeast reports whether hive version have is at least min. Both
// are compared on their numeric major.minor.patch core ("v6.1.0",
// "6.1.0-7-gabc"); a version that does not parse is never "at least", so an
// unknown or development build skips entries gated on a release.
func hiveVersionAtLeast(have, min string) bool {
	h, ok := parseHiveVersion(have)
	if !ok {
		return false
	}
	m, ok := parseHiveVersion(min)
	if !ok {
		return false
	}
	for i := range h {
		if h[i] != m[i] {
			return h[i] > m[i]
		}
	}
	return true
}

func parseHiveVersion(v string) ([3]int, bool) {
	var out [3]int
	v = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(v), "v"), "V")
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	parts := strings.Split(v, ".")
	if v == "" || len(parts) > len(out) {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// RequiredPermissions returns the permissions the hive's ENABLED features need,
// in table order. An empty config requires nothing.
func RequiredPermissions(cfg *config.Config) []PermissionRequirement {
	out := make([]PermissionRequirement, 0, len(permissionRules))
	for _, r := range permissionRules {
		if r.enabled(cfg) {
			out = append(out, r.req)
		}
	}
	return out
}

// grantSatisfies reports whether a granted level meets a required level.
// GitHub reports "read", "write" or "admin"; "admin" satisfies "write" and
// "write" satisfies "read". An unknown/empty grant never satisfies anything.
func grantSatisfies(granted, required string) bool {
	return permissionLevelRank(granted) >= permissionLevelRank(required) && permissionLevelRank(required) > 0
}

// permissionLevelRank orders GitHub permission levels; 0 is unknown/none.
func permissionLevelRank(level string) int {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case PermissionLevelRead:
		return 1
	case PermissionLevelWrite:
		return 2
	case "admin":
		return 3
	}
	return 0
}

// MissingPermissions returns the requirements in reqs that granted does not
// satisfy, preserving reqs order.
func MissingPermissions(granted map[string]string, reqs []PermissionRequirement) []PermissionRequirement {
	var missing []PermissionRequirement
	for _, r := range reqs {
		if !grantSatisfies(granted[r.Permission], r.Level) {
			missing = append(missing, r)
		}
	}
	return missing
}

// PermissionGapMessage renders banner copy for missing permissions. It names
// every gap and, when account/slug/API URL are known, links the App's
// Permissions & events page where the owner adds them. The appSlug is the
// installation's slug; apiURL chooses the github.com or Enterprise URL form.
//
// It returns "" when missing is empty, so callers can clear the banner on that
// signal alone.
func PermissionGapMessage(missing []PermissionRequirement, account, appSlug, apiURL string) string {
	if len(missing) == 0 {
		return ""
	}
	names := make([]string, 0, len(missing))
	features := make([]string, 0, len(missing))
	for _, m := range missing {
		names = append(names, m.String())
		if strings.TrimSpace(m.Feature) != "" {
			features = append(features, m.Feature)
		}
	}
	msg := fmt.Sprintf("The GitHub App installation is missing %s, which this hive needs for %s.",
		joinQuoted(names), strings.Join(features, "; "))
	url := github.AppAuthDiagnosis{ExpectedAccount: account, AppSlug: appSlug, APIURL: apiURL}.AppPermissionsURL()
	if url != "" {
		msg += " Grant the missing permissions at " + url + " and accept the installation update."
	} else {
		msg += " Grant the missing permissions on the App's Permissions & events page and accept the installation update."
	}
	return msg
}

// joinQuoted renders ["issues: write","checks: read"] as "`issues: write` and
// `checks: read`" for banner copy.
func joinQuoted(items []string) string {
	quoted := make([]string, len(items))
	for i, it := range items {
		quoted[i] = "`" + it + "`"
	}
	return joinWithAnd(quoted)
}

func joinWithAnd(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	case 2:
		return items[0] + " and " + items[1]
	default:
		return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
	}
}
