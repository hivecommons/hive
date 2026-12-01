package hub

// Hub Colony enrichment from LFX Insights (hivecommons/hive#20878).
//
// A third source for the daily affiliation refresh, after colony gitdm and
// devstats (affiliation_colony.go). Off by default, and inert without a
// token. With it on, for a user whose public github.com login GitHub
// sign-in proved:
//
//   - People facts. The contributor leaderboard of each LFX project the
//     operator lists (HIVE_HUB_LFX_INSIGHTS_PROJECTS) is read, and the
//     user's login is matched against each entry's verified githubHandles
//     on the hub. The login is never sent: the requests carry the project
//     slugs only, the same for every user, and the answers are cached. The
//     hub keeps the user's contribution total across those projects and
//     their strongest role (maintainer, then contributor).
//   - Organization facts. When the refresh derived an Affiliation from a
//     public github.com source, the organization profile at the slug that
//     name maps to is read, and its Linux Foundation membership level is
//     kept when the profile's name matches the Affiliation. Only an
//     organization name is sent, never anything that names the person.
//
// The facts never change the Affiliation itself (LFX Insights has no
// per-person affiliation route yet, linuxfoundation/insights#2573), are
// stored local_only in colony, and are not part of the customer match sent
// to spokes (customer_match.go): they stay on the hub. When a per-login
// route ships, lfxinsights.Client.ContributorByGitHubLogin answers instead
// of the leaderboard scan, with no change here.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/lfxinsights"
)

const (
	// lfxEnabledEnv switches the LFX Insights source. Off by default.
	lfxEnabledEnv = "HIVE_HUB_LFX_INSIGHTS_ENABLED"
	// lfxTokenEnv supplies the API token directly. It wins over the file.
	lfxTokenEnv = "HIVE_HUB_LFX_INSIGHTS_TOKEN"
	// lfxTokenFileEnv names a file holding the token, such as a mounted
	// Secret key. Read on each refresh, so a rotated Secret needs no
	// restart.
	lfxTokenFileEnv = "HIVE_HUB_LFX_INSIGHTS_TOKEN_FILE"
	// lfxAPIURLEnv overrides the API base URL. It must be https.
	lfxAPIURLEnv = "HIVE_HUB_LFX_INSIGHTS_API_URL"
	// lfxProjectsEnv lists the LFX project slugs whose contributor
	// leaderboards are matched, comma-separated. Empty means no people
	// facts; organization facts still work.
	lfxProjectsEnv = "HIVE_HUB_LFX_INSIGHTS_PROJECTS"
	// lfxHourlyLimitEnv caps API requests in one hour.
	lfxHourlyLimitEnv = "HIVE_HUB_LFX_INSIGHTS_HOURLY_LIMIT"
	// lfxCacheTTLEnv is how long an API answer is reused (Go duration).
	lfxCacheTTLEnv = "HIVE_HUB_LFX_INSIGHTS_CACHE_TTL"
	// lfxTimeoutEnv bounds one API request (Go duration).
	lfxTimeoutEnv = "HIVE_HUB_LFX_INSIGHTS_TIMEOUT"
	// lfxMaxPagesEnv bounds the leaderboard pages read per project.
	lfxMaxPagesEnv = "HIVE_HUB_LFX_INSIGHTS_MAX_PAGES"

	lfxEnabledDefault     = false
	lfxHourlyLimitDefault = lfxinsights.DefaultHourlyLimit
	lfxHourlyLimitMax     = 3600
	lfxCacheTTLDefault    = lfxinsights.DefaultCacheTTL
	lfxCacheTTLMin        = 5 * time.Minute
	lfxCacheTTLMax        = 7 * 24 * time.Hour
	lfxTimeoutDefault     = lfxinsights.DefaultTimeout
	lfxTimeoutMax         = 2 * time.Minute
	lfxMaxPagesDefault    = lfxinsights.DefaultMaxPages
	lfxMaxPagesMax        = 50
	// lfxMaxProjects bounds the parsed project list.
	lfxMaxProjects = 20
	// lfxLookupTimeout bounds one user's whole LFX step.
	lfxLookupTimeout = 3 * time.Minute
	// lfxTokenMaxBytes bounds the token file read.
	lfxTokenMaxBytes = 4 << 10

	// LFX roles, strongest first.
	lfxRoleMaintainer  = "maintainer"
	lfxRoleContributor = "contributor"
)

// lfxInsightsConfig is the hub's LFX Insights settings, read per refresh so
// a change needs no restart.
type lfxInsightsConfig struct {
	Enabled     bool
	Token       string
	BaseURL     string
	Projects    []string
	HourlyLimit int
	CacheTTL    time.Duration
	Timeout     time.Duration
	MaxPages    int
}

// lfxInsightsConfigFromEnv reads the settings. An error means the source
// cannot run (no usable token or a bad URL); it names the variable, never a
// value.
func lfxInsightsConfigFromEnv() (lfxInsightsConfig, error) {
	cfg := lfxInsightsConfig{
		Enabled:     envOnOff(lfxEnabledEnv, lfxEnabledDefault),
		Projects:    parseLFXProjects(os.Getenv(lfxProjectsEnv)),
		HourlyLimit: envIntBounded(lfxHourlyLimitEnv, lfxHourlyLimitDefault, 1, lfxHourlyLimitMax),
		CacheTTL:    envDuration(lfxCacheTTLEnv, lfxCacheTTLDefault, lfxCacheTTLMin, lfxCacheTTLMax),
		Timeout:     envDuration(lfxTimeoutEnv, lfxTimeoutDefault, time.Second, lfxTimeoutMax),
		MaxPages:    envIntBounded(lfxMaxPagesEnv, lfxMaxPagesDefault, 1, lfxMaxPagesMax),
	}
	if !cfg.Enabled {
		return cfg, nil
	}
	base, err := lfxAPIBase(os.Getenv(lfxAPIURLEnv))
	if err != nil {
		return cfg, err
	}
	cfg.BaseURL = base
	token, err := lfxToken()
	if err != nil {
		return cfg, err
	}
	cfg.Token = token
	return cfg, nil
}

// lfxAPIBase is the API base URL: the default, or an https override.
func lfxAPIBase(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return lfxinsights.DefaultBaseURL, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" {
		return "", errors.New(lfxAPIURLEnv + " is not an https URL")
	}
	return strings.TrimRight(raw, "/"), nil
}

// lfxToken is the token from the environment, else from the token file.
// An unset token is "" with no error; the source then stays inert.
func lfxToken() (string, error) {
	if v := strings.TrimSpace(os.Getenv(lfxTokenEnv)); v != "" {
		return v, nil
	}
	path := strings.TrimSpace(os.Getenv(lfxTokenFileEnv))
	if path == "" {
		return "", nil
	}
	f, err := os.Open(path)
	if err != nil {
		return "", errors.New(lfxTokenFileEnv + " is unreadable")
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, lfxTokenMaxBytes+1))
	if err != nil {
		return "", errors.New(lfxTokenFileEnv + " is unreadable")
	}
	if len(b) > lfxTokenMaxBytes {
		return "", errors.New(lfxTokenFileEnv + " is too large to be a token")
	}
	return strings.TrimSpace(string(b)), nil
}

// parseLFXProjects reads the project list. Blank and duplicate entries are
// dropped and the list is bounded.
func parseLFXProjects(raw string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, item := range strings.Split(raw, ",") {
		slug := strings.ToLower(strings.TrimSpace(item))
		if slug == "" || seen[slug] {
			continue
		}
		if len(out) >= lfxMaxProjects {
			break
		}
		seen[slug] = true
		out = append(out, slug)
	}
	return out
}

// lfxClient is the part of lfxinsights.Client the hub uses.
type lfxClient interface {
	ContributorByGitHubLogin(ctx context.Context, login string) (lfxinsights.Contributor, error)
	ProjectContributors(ctx context.Context, projectSlug string) ([]lfxinsights.Contributor, error)
	Organization(ctx context.Context, orgSlug string) (lfxinsights.Organization, error)
}

// lfxAffiliator owns the LFX Insights client for the life of the hub, so its
// cache, hourly budget and backoff carry across refreshes. A settings change
// (including a rotated token) builds a new client.
type lfxAffiliator struct {
	mu     sync.Mutex
	client lfxClient
	key    string
	// newClient builds the client; tests replace it.
	newClient func(lfxinsights.Options) lfxClient
	// lastConfigErr is the configuration error last logged, so a broken
	// setting is logged once rather than on every user's refresh.
	lastConfigErr string
}

// configErrorIsNew reports whether err differs from the configuration error
// last logged, and remembers it. A nil err resets it.
func (a *lfxAffiliator) configErrorIsNew(err error) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	isNew := msg != "" && msg != a.lastConfigErr
	a.lastConfigErr = msg
	return isNew
}

func newLFXAffiliator() *lfxAffiliator {
	return &lfxAffiliator{
		newClient: func(o lfxinsights.Options) lfxClient { return lfxinsights.New(o) },
	}
}

// clientFor returns the client for cfg, building one when the settings
// changed. The settings key holds a hash of the token, not the token.
func (a *lfxAffiliator) clientFor(cfg lfxInsightsConfig) lfxClient {
	sum := sha256.Sum256([]byte(cfg.Token))
	key := strings.Join([]string{cfg.BaseURL, hex.EncodeToString(sum[:]), strconv.Itoa(cfg.HourlyLimit),
		cfg.CacheTTL.String(), cfg.Timeout.String(), strconv.Itoa(cfg.MaxPages)}, "|")
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.client == nil || a.key != key {
		a.client = a.newClient(lfxinsights.Options{
			BaseURL: cfg.BaseURL, Token: cfg.Token,
			Timeout: cfg.Timeout, HourlyLimit: cfg.HourlyLimit, CacheTTL: cfg.CacheTTL, MaxPages: cfg.MaxPages,
		})
		a.key = key
	}
	return a.client
}

// lfxFacts is what LFX Insights added for one user.
type lfxFacts struct {
	Contributions int
	Role          string
	OrgMembership string
	// KeepPeople and KeepOrg are set when a lookup failed: the previous
	// values are kept rather than wiped.
	KeepPeople bool
	KeepOrg    bool
}

// lfxOrgSourceAllowed reports whether an Affiliation from source may be
// looked up: only one derived from public github.com data. A GHE or IdP
// fallback names a private instance or directory and is never sent.
func lfxOrgSourceAllowed(source string) bool {
	switch source {
	case affiliationSourceCompany, affiliationSourceOrgMembership, affiliationSourceContributions,
		affiliationSourceColonyGitdm, affiliationSourceColonyDevstats:
		return true
	}
	return false
}

// lookup asks LFX Insights about login (matched locally) and org. A failure
// keeps that half's previous facts and is returned for logging.
func (a *lfxAffiliator) lookup(ctx context.Context, login, org string, cfg lfxInsightsConfig) (lfxFacts, error) {
	var out lfxFacts
	if a == nil || login == "" {
		return out, nil
	}
	client := a.clientFor(cfg)
	var errs []error
	if ct, err := client.ContributorByGitHubLogin(ctx, login); err == nil {
		out.Contributions, out.Role = ct.Contributions, lfxStrongestRole(ct.Roles)
	} else if !errors.Is(err, lfxinsights.ErrNoLoginRoute) {
		out.KeepPeople = true
		errs = append(errs, err)
	} else {
		for _, project := range cfg.Projects {
			list, err := client.ProjectContributors(ctx, project)
			if err != nil {
				out.KeepPeople = true
				errs = append(errs, fmt.Errorf("project %s: %w", project, err))
				continue
			}
			if ct, ok := lfxinsights.FindContributor(list, login); ok {
				out.Contributions += ct.Contributions
				out.Role = lfxStrongerRole(out.Role, lfxStrongestRole(ct.Roles))
			}
		}
	}
	if slug := lfxinsights.Slugify(org); slug != "" {
		p, err := client.Organization(ctx, slug)
		switch {
		case errors.Is(err, lfxinsights.ErrNotFound):
		case err != nil:
			out.KeepOrg = true
			errs = append(errs, err)
		case strings.EqualFold(strings.TrimSpace(p.Name), strings.TrimSpace(org)):
			out.OrgMembership = truncateRunes(strings.TrimSpace(p.Membership), maxContactCompanyLen)
		}
	}
	return out, errors.Join(errs...)
}

// lfxStrongestRole is the strongest known role in roles.
func lfxStrongestRole(roles []string) string {
	best := ""
	for _, r := range roles {
		best = lfxStrongerRole(best, strings.ToLower(strings.TrimSpace(r)))
	}
	return best
}

func lfxStrongerRole(a, b string) string {
	rank := func(r string) int {
		switch r {
		case lfxRoleMaintainer:
			return 2
		case lfxRoleContributor:
			return 1
		}
		return 0
	}
	if rank(b) > rank(a) {
		return b
	}
	return a
}

// lfxInsightsEnrich runs the LFX step of a refresh for u under its own
// timeout and folds the answer into assoc. Off, or without a token, it
// leaves assoc's LFX fields empty, so stored facts are dropped as the
// devstats count is when devstats is off. Errors are logged without the
// login or the token and never fail the refresh.
func (s *HubServer) lfxInsightsEnrich(u *SaaSUser, p topRepoProfile, assoc topRepoAssociation) topRepoAssociation {
	assoc.LFXContributions, assoc.LFXRole, assoc.LFXOrgMembership = 0, "", ""
	if s == nil || s.lfxInsights == nil || u == nil {
		return assoc
	}
	cfg, err := lfxInsightsConfigFromEnv()
	if s.lfxInsights.configErrorIsNew(err) && s.logger != nil {
		s.logger.Warn("lfx insights enrichment not configured", "error", err)
	}
	if err != nil {
		return assoc
	}
	if !cfg.Enabled || cfg.Token == "" {
		return assoc
	}
	login := colonyLogin(u, p)
	if login == "" {
		return assoc
	}
	org := ""
	if lfxOrgSourceAllowed(assoc.AffiliationSource) {
		org = assoc.Affiliation
	}
	ctx, cancel := context.WithTimeout(context.Background(), lfxLookupTimeout)
	defer cancel()
	facts, err := s.lfxInsights.lookup(ctx, login, org, cfg)
	if err != nil && s.logger != nil {
		s.logger.Debug("lfx insights lookup failed", "error", err)
	}
	if facts.KeepPeople {
		assoc.LFXContributions, assoc.LFXRole = u.LFXContributions, u.LFXRole
	} else {
		assoc.LFXContributions, assoc.LFXRole = facts.Contributions, facts.Role
	}
	if facts.KeepOrg {
		assoc.LFXOrgMembership = u.LFXOrgMembership
	} else {
		assoc.LFXOrgMembership = facts.OrgMembership
	}
	return assoc
}
