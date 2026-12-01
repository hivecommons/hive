package hub

// Hub Colony enrichment from LFX Insights (hivecommons/hive#20878).
//
// A third source for the daily affiliation refresh, after colony gitdm and
// devstats (affiliation_colony.go). Off by default, and inert without a
// token. With it on, for a user whose public github.com login GitHub
// sign-in proved:
//
//   - People facts. The contributor leaderboard of each LFX project the
//     hub derives from the joined hives' public repos, plus the ones the
//     operator pins (HIVE_HUB_LFX_INSIGHTS_PROJECTS) and minus the ones the
//     operator excludes (affiliation_lfx_projects.go), is read, and the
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
	"slices"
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
	lfxTokenEnv = "HIVE_HUB_LFX_INSIGHTS_TOKEN" // #nosec G101 -- the name of an environment variable, not a credential
	// lfxTokenFileEnv names a file holding the token, such as a mounted
	// Secret key. Read on each refresh, so a rotated Secret needs no
	// restart.
	lfxTokenFileEnv = "HIVE_HUB_LFX_INSIGHTS_TOKEN_FILE" // #nosec G101 -- the name of an environment variable, not a credential
	// lfxAPIURLEnv overrides the API base URL. It must be https.
	lfxAPIURLEnv = "HIVE_HUB_LFX_INSIGHTS_API_URL"
	// lfxProjectsEnv pins LFX project slugs whose contributor leaderboards
	// are always matched, comma-separated, on top of the projects derived
	// from the joined hives' repos (affiliation_lfx_projects.go).
	lfxProjectsEnv = "HIVE_HUB_LFX_INSIGHTS_PROJECTS"
	// lfxHourlyLimitEnv caps API requests in one hour.
	lfxHourlyLimitEnv = "HIVE_HUB_LFX_INSIGHTS_HOURLY_LIMIT"
	// lfxCacheTTLEnv is how long an API answer is reused (Go duration).
	lfxCacheTTLEnv = "HIVE_HUB_LFX_INSIGHTS_CACHE_TTL"
	// lfxTimeoutEnv bounds one API request (Go duration).
	lfxTimeoutEnv = "HIVE_HUB_LFX_INSIGHTS_TIMEOUT"
	// lfxMaxPagesEnv bounds the leaderboard pages read per project.
	lfxMaxPagesEnv = "HIVE_HUB_LFX_INSIGHTS_MAX_PAGES"
	// lfxPerLoginEnv allows the per-GitHub-login route once LFX Insights
	// ships one (linuxfoundation/insights#2573). That route would send each
	// user's login to LFX, so it needs its own opt-in. Off by default.
	lfxPerLoginEnv = "HIVE_HUB_LFX_INSIGHTS_PER_LOGIN"

	lfxEnabledDefault     = false
	lfxPerLoginDefault    = false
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

// lfxRoleOrder lists the known roles weakest first; a role's index is its
// rank, and an unknown role ranks below all of them.
var lfxRoleOrder = []string{lfxRoleContributor, lfxRoleMaintainer}

// lfxInsightsConfig is the hub's LFX Insights settings, read per refresh so
// a change needs no restart.
type lfxInsightsConfig struct {
	Enabled     bool
	PerLogin    bool
	Token       string
	BaseURL     string
	Projects    []string
	HourlyLimit int
	CacheTTL    time.Duration
	Timeout     time.Duration
	MaxPages    int
	// Projects is the pin list until lfxInsightsEnrich swaps in the
	// effective set (pins + derived - excluded).
	Exclude       []string
	AutoProjects  bool
	ProjectMapTTL time.Duration
	ListMaxPages  int
	MaxProjects   int
	VerifyPerPass int
}

// lfxInsightsConfigFromEnv reads the settings. An error means the source
// cannot run (no usable token or a bad URL); it names the variable, never a
// value.
func lfxInsightsConfigFromEnv() (lfxInsightsConfig, error) {
	cfg := lfxInsightsConfig{
		Enabled:     envOnOff(lfxEnabledEnv, lfxEnabledDefault),
		PerLogin:    envOnOff(lfxPerLoginEnv, lfxPerLoginDefault),
		Projects:    parseLFXProjects(os.Getenv(lfxProjectsEnv)),
		HourlyLimit: envIntBounded(lfxHourlyLimitEnv, lfxHourlyLimitDefault, 1, lfxHourlyLimitMax),
		CacheTTL:    envDuration(lfxCacheTTLEnv, lfxCacheTTLDefault, lfxCacheTTLMin, lfxCacheTTLMax),
		Timeout:     envDuration(lfxTimeoutEnv, lfxTimeoutDefault, time.Second, lfxTimeoutMax),
		MaxPages:    envIntBounded(lfxMaxPagesEnv, lfxMaxPagesDefault, 1, lfxMaxPagesMax),

		Exclude:       parseLFXSlugList(os.Getenv(lfxExcludeEnv), lfxMaxExcludedProjects),
		AutoProjects:  envOnOff(lfxAutoProjectsEnv, lfxAutoProjectsDefault),
		ProjectMapTTL: envDuration(lfxProjectMapTTLEnv, lfxProjectMapTTLDefault, lfxProjectMapTTLMin, lfxProjectMapTTLMax),
		ListMaxPages:  envIntBounded(lfxListMaxPagesEnv, lfxListMaxPagesDefault, 1, lfxListMaxPagesMax),
		MaxProjects:   envIntBounded(lfxMaxProjectsEnv, lfxMaxProjectsDefault, 1, lfxMaxProjectsCeiling),
		VerifyPerPass: envIntBounded(lfxVerifyPerPassEnv, lfxVerifyPerPassDefault, 1, lfxVerifyPerPassMax),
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
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return "", errors.New(lfxAPIURLEnv + " is not an https URL")
	}
	return u.Scheme + "://" + u.Host + strings.TrimRight(u.EscapedPath(), "/"), nil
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
	f, err := os.Open(path) // #nosec G304 G703 -- the operator-set token file path from the hub environment, read size-bounded and never echoed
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

// parseLFXProjects reads the pinned project list. Blank and duplicate
// entries are dropped and the list is bounded.
func parseLFXProjects(raw string) []string {
	return parseLFXSlugList(raw, lfxMaxProjects)
}

// parseLFXSlugList reads a comma-separated slug list, lower-cased, without
// blank or duplicate entries, and at most limit long.
func parseLFXSlugList(raw string, limit int) []string {
	var out []string
	seen := make(map[string]bool)
	for _, item := range strings.Split(raw, ",") {
		slug := strings.ToLower(strings.TrimSpace(item))
		if slug == "" || seen[slug] {
			continue
		}
		if len(out) >= limit {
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
	ListProjectsFrom(ctx context.Context, cursor string, maxPages int) (lfxinsights.ProjectListChunk, error)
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
	// authWarned is set once a refused token has been logged, until a
	// lookup succeeds again.
	authWarned bool
	// projects is the derived project list's state, created on first use
	// (affiliation_lfx_projects.go).
	projects *lfxProjectState
	// now is the clock for the project derivation; tests replace it.
	now func() time.Time
}

// authFailureIsNew reports whether a refused token should be logged now:
// the first refusal after a success. Every other call only records state.
func (a *lfxAffiliator) authFailureIsNew(refused bool) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	isNew := refused && !a.authWarned
	a.authWarned = refused
	return isNew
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
	// The per-login route sends the login, so it is asked only with its own
	// opt-in; otherwise the login is matched locally against leaderboards.
	loginErr := lfxinsights.ErrNoLoginRoute
	var byLogin lfxinsights.Contributor
	if cfg.PerLogin {
		byLogin, loginErr = client.ContributorByGitHubLogin(ctx, login)
	}
	if loginErr == nil {
		out.Contributions, out.Role = byLogin.Contributions, lfxStrongestRole(byLogin.Roles)
	} else if !errors.Is(loginErr, lfxinsights.ErrNoLoginRoute) {
		out.KeepPeople = true
		errs = append(errs, loginErr)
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
	if slices.Index(lfxRoleOrder, b) > slices.Index(lfxRoleOrder, a) {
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
		// A setting that is on but cannot be used (an unreadable token file
		// during a remount, a bad URL) keeps the stored facts; only an
		// explicit off or an absent token clears them.
		assoc.LFXContributions, assoc.LFXRole, assoc.LFXOrgMembership = u.LFXContributions, u.LFXRole, u.LFXOrgMembership
		return assoc
	}
	if !cfg.Enabled || cfg.Token == "" {
		return assoc
	}
	login := colonyLogin(u, p)
	if login == "" {
		return assoc
	}
	// The leaderboards read are the effective set: pins, plus the projects
	// derived from the joined hives' public repos, minus exclusions. It is
	// read from memory; the listing is fetched only in the background.
	cfg.Projects, _ = s.lfxInsights.effectiveProjects(cfg)
	org := ""
	if lfxOrgSourceAllowed(assoc.AffiliationSource) {
		org = assoc.Affiliation
	}
	ctx, cancel := context.WithTimeout(context.Background(), lfxLookupTimeout)
	defer cancel()
	facts, err := s.lfxInsights.lookup(ctx, login, org, cfg)
	refused := errors.Is(err, lfxinsights.ErrUnauthorized)
	if s.lfxInsights.authFailureIsNew(refused) && s.logger != nil {
		s.logger.Warn("lfx insights refused the API token; check " + lfxTokenEnv + " or " + lfxTokenFileEnv)
	}
	if err != nil && s.logger != nil {
		s.logger.Debug("lfx insights lookup failed", "error", err)
	}
	// Until the derived project set is known (just after a restart, or while
	// the listing has never been read), the pins alone would undercount, so
	// the stored people facts are kept.
	if facts.KeepPeople || s.lfxInsights.derivationPending(cfg) {
		assoc.LFXContributions, assoc.LFXRole = u.LFXContributions, u.LFXRole
	} else {
		assoc.LFXContributions, assoc.LFXRole = facts.Contributions, facts.Role
	}
	// The stored level is kept only for the same organization: after the
	// Affiliation changed it would describe a different one.
	if facts.KeepOrg && strings.EqualFold(strings.TrimSpace(u.Affiliation), strings.TrimSpace(assoc.Affiliation)) {
		assoc.LFXOrgMembership = u.LFXOrgMembership
	} else {
		assoc.LFXOrgMembership = facts.OrgMembership
	}
	return assoc
}
