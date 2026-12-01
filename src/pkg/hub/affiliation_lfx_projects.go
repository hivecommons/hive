package hub

// The LFX Insights project list, derived from the joined hives' repos
// (hivecommons/hive#20968).
//
// The leaderboard step of the LFX Insights source (affiliation_lfx.go) reads
// the contributor leaderboards of a list of LFX projects. That list used to
// be only the operator's HIVE_HUB_LFX_INSIGHTS_PROJECTS. It is now:
//
//	derived projects + pinned projects - excluded projects
//
//   - Derived. The union of repos the registered hives manage, kept to
//     public github.com repos (the same hive rules as the DIBS feed, and a
//     repo must be verifiably public: a private repo, or one whose
//     visibility is not yet known, is skipped). LFX Insights has no route
//     that maps a repo to its project, so the hub reads the project listing
//     (each project with its repository URLs) once per map TTL and matches
//     locally. No fleet repo name is sent to LFX. A repo that matches no
//     project is a cached negative answer until the map is read again.
//   - Pinned. HIVE_HUB_LFX_INSIGHTS_PROJECTS, always included.
//   - Excluded. HIVE_HUB_LFX_INSIGHTS_EXCLUDE, never included, even pinned.
//
// The listing is read in the background (lfxProjectsLoop), never during a
// user's refresh, one page at a time inside the client's hourly budget. A
// failed read keeps the last good map and derived set and retries after
// lfxProjectMapRetry. A derived project stays until no joined hive has
// managed a matching repo for one map TTL. Admins see the effective set and
// where each entry came from at GET /api/saas/admin/lfx-insights-projects.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// lfxAutoProjectsEnv switches the derivation. On by default whenever the
	// LFX Insights source itself is on.
	lfxAutoProjectsEnv = "HIVE_HUB_LFX_INSIGHTS_AUTO_PROJECTS"
	// lfxExcludeEnv lists LFX project slugs never read, comma-separated.
	lfxExcludeEnv = "HIVE_HUB_LFX_INSIGHTS_EXCLUDE"
	// lfxProjectMapTTLEnv is how long the repo-to-project map (and a derived
	// project no hive matches any more) is kept (Go duration).
	lfxProjectMapTTLEnv = "HIVE_HUB_LFX_INSIGHTS_PROJECT_MAP_TTL"
	// lfxListMaxPagesEnv bounds the pages read from the project listing.
	lfxListMaxPagesEnv = "HIVE_HUB_LFX_INSIGHTS_LIST_MAX_PAGES"
	// lfxMaxProjectsEnv caps the effective project list. Pinned projects
	// come first, then derived ones by the number of matching repos.
	lfxMaxProjectsEnv = "HIVE_HUB_LFX_INSIGHTS_MAX_PROJECTS"

	lfxAutoProjectsDefault  = true
	lfxProjectMapTTLDefault = 24 * time.Hour
	lfxProjectMapTTLMin     = time.Hour
	lfxProjectMapTTLMax     = 7 * 24 * time.Hour
	lfxListMaxPagesDefault  = 100
	lfxListMaxPagesMax      = 500
	lfxMaxProjectsDefault   = 40
	lfxMaxProjectsCeiling   = 200
	lfxMaxExcludedProjects  = 200
	lfxProjectMapRetry      = 30 * time.Minute
	lfxProjectsRefreshEvery = 10 * time.Minute
	// lfxListBudgetShare: the listing may spend at most 1/lfxListBudgetShare
	// of the hourly request limit, so it always fits in one hour's budget
	// and leaves the rest to the leaderboards.
	lfxListBudgetShare        = 2
	lfxProjectsRefreshTimeout = 10 * time.Minute
	// lfxMaxSlugLen bounds a project slug read from the listing.
	lfxMaxSlugLen = 200

	// Where an effective-set entry came from.
	lfxProjectSourcePinned  = "pinned"
	lfxProjectSourceDerived = "derived"
	// Why an entry is not in the effective set.
	lfxProjectDroppedExcluded = "excluded"
	lfxProjectDroppedCap      = "over_cap"
)

// errLFXEmptyListing: the project listing came back empty.
var errLFXEmptyListing = errors.New("lfx insights: the project listing is empty")

// lfxDerivedProject is one project matched by a fleet repo.
type lfxDerivedProject struct {
	// Repos are the fleet repos ("owner/repo") that matched on the last
	// pass that matched any.
	Repos    []string
	LastSeen time.Time
}

// lfxProjectMap is one successful read of the project listing.
type lfxProjectMap struct {
	// byRepo maps a lower-case "owner/repo" to its project slugs.
	byRepo    map[string][]string
	projects  int
	truncated bool
	fetchedAt time.Time
}

// lfxProjectState is the derivation's memory: the last good map, when to
// read the listing again, and the derived projects.
type lfxProjectState struct {
	mu        sync.Mutex
	pmap      *lfxProjectMap
	nextFetch time.Time
	lastErr   string
	lastErrAt time.Time
	derived   map[string]*lfxDerivedProject
	derivedAt time.Time
	repoCount int
}

func (a *lfxAffiliator) projectState() *lfxProjectState {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.projects == nil {
		a.projects = &lfxProjectState{derived: make(map[string]*lfxDerivedProject)}
	}
	return a.projects
}

func (a *lfxAffiliator) clock() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

// lfxRepoKey turns a repository URL from the listing into the lower-case
// "owner/repo" the fleet uses. Only public github.com URLs match.
func lfxRepoKey(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", false
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	if host != publicGitHubHost {
		return "", false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", false
	}
	return strings.ToLower(parts[0] + "/" + strings.TrimSuffix(parts[1], ".git")), true
}

// lfxFleetPublicRepos is the union of the registered hives' repos that are
// verifiably public on github.com, lower-cased and sorted. Unlike the DIBS
// feed, a hive's is_public flag alone does not admit a repo: each repo needs
// a public verdict, so a private repo name never enters the derivation.
// isPublic never blocks; an unverified repo joins on a later pass.
func (s *HubServer) lfxFleetPublicRepos() []string {
	seen := make(map[string]bool)
	var out []string
	for _, sh := range listSaaSHives() {
		if !s.saasHiveOnPublicGitHub(&sh) {
			continue
		}
		for _, repoID := range saasHiveRepoIDs(&sh) {
			key := strings.ToLower(repoID)
			if seen[key] {
				continue
			}
			seen[key] = true
			if !s.dibsChecker().isPublic(repoID) {
				continue
			}
			out = append(out, key)
		}
	}
	sort.Strings(out)
	return out
}

// refreshProjects reads the listing when the map is due, then matches repos
// against the last good map and prunes derived projects no repo has matched
// for one map TTL. A failed read keeps the last good map.
func (a *lfxAffiliator) refreshProjects(ctx context.Context, client lfxClient, cfg lfxInsightsConfig, repos []string) error {
	st := a.projectState()
	now := a.clock()
	st.mu.Lock()
	due := st.pmap == nil || !now.Before(st.nextFetch)
	st.mu.Unlock()

	var fetchErr error
	if due {
		list, truncated, err := client.ListProjects(ctx, lfxListPages(cfg))
		if err == nil && len(list) == 0 {
			// An empty listing is an upstream fault, not a world with no
			// projects: keep the last good map.
			err = errLFXEmptyListing
		}
		st.mu.Lock()
		if err != nil {
			fetchErr = err
			st.lastErr = redactToken(err.Error(), cfg.Token)
			st.lastErrAt = now
			st.nextFetch = now.Add(lfxProjectMapRetry)
		} else {
			m := &lfxProjectMap{byRepo: make(map[string][]string), projects: len(list), truncated: truncated, fetchedAt: now}
			for _, p := range list {
				slug := strings.ToLower(strings.TrimSpace(p.Slug))
				if slug == "" || len(slug) > lfxMaxSlugLen {
					continue
				}
				for _, r := range p.Repositories {
					if key, ok := lfxRepoKey(r.URL); ok && !slices.Contains(m.byRepo[key], slug) {
						m.byRepo[key] = append(m.byRepo[key], slug)
					}
				}
			}
			st.pmap = m
			st.lastErr = ""
			st.lastErrAt = time.Time{}
			st.nextFetch = now.Add(cfg.ProjectMapTTL)
		}
		st.mu.Unlock()
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	st.repoCount = len(repos)
	// A derived entry not matched this pass keeps only the repos the fleet
	// still reports as public, so a repo that went private or left the fleet
	// is not shown while the project ages out.
	current := make(map[string]bool, len(repos))
	for _, r := range repos {
		current[strings.ToLower(r)] = true
	}
	for _, d := range st.derived {
		kept := d.Repos[:0:0]
		for _, r := range d.Repos {
			if current[strings.ToLower(r)] {
				kept = append(kept, r)
			}
		}
		d.Repos = kept
	}
	if st.pmap != nil {
		matched := make(map[string][]string)
		for _, repo := range repos {
			for _, slug := range st.pmap.byRepo[strings.ToLower(repo)] {
				matched[slug] = append(matched[slug], repo)
			}
		}
		for slug, rs := range matched {
			sort.Strings(rs)
			st.derived[slug] = &lfxDerivedProject{Repos: rs, LastSeen: now}
		}
		st.derivedAt = now
	}
	for slug, d := range st.derived {
		if now.Sub(d.LastSeen) >= cfg.ProjectMapTTL {
			delete(st.derived, slug)
		}
	}
	return fetchErr
}

// lfxListPages is the listing's page bound: the configured one, clamped to
// a share of the hourly request limit so one listing can always complete.
func lfxListPages(cfg lfxInsightsConfig) int {
	pages := cfg.ListMaxPages
	if limit := cfg.HourlyLimit / lfxListBudgetShare; limit >= 1 && pages > limit {
		pages = limit
	}
	return pages
}

// derivationPending reports whether the derived set is not known yet: the
// derivation is on but no listing has been read since the hub started. A
// user's refresh then keeps their stored people facts rather than rewriting
// them from the pins alone.
func (a *lfxAffiliator) derivationPending(cfg lfxInsightsConfig) bool {
	if a == nil || !cfg.AutoProjects {
		return false
	}
	st := a.projectState()
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.pmap == nil
}

// redactToken keeps the token out of a stored error, should one ever echo it.
func redactToken(msg, token string) string {
	if token == "" {
		return msg
	}
	return strings.ReplaceAll(msg, token, "[redacted]")
}

// lfxProjectEntry is one row of the effective-set report.
type lfxProjectEntry struct {
	Slug     string     `json:"slug"`
	Sources  []string   `json:"sources"`
	Repos    []string   `json:"repos,omitempty"`
	LastSeen *time.Time `json:"last_seen,omitempty"`
	Included bool       `json:"included"`
	Dropped  string     `json:"dropped,omitempty"`
}

// effectiveProjects merges pinned and derived projects, drops excluded ones
// and caps the list: pinned first in their order, then derived by the number
// of matching repos, then slug. It reads memory only, never the network.
func (a *lfxAffiliator) effectiveProjects(cfg lfxInsightsConfig) ([]string, []lfxProjectEntry) {
	excluded := make(map[string]bool, len(cfg.Exclude))
	for _, slug := range cfg.Exclude {
		excluded[slug] = true
	}
	byslug := make(map[string]*lfxProjectEntry)
	var order []*lfxProjectEntry
	add := func(slug, source string) *lfxProjectEntry {
		e := byslug[slug]
		if e == nil {
			e = &lfxProjectEntry{Slug: slug}
			byslug[slug] = e
			order = append(order, e)
		}
		e.Sources = append(e.Sources, source)
		return e
	}
	for _, slug := range cfg.Projects {
		add(slug, lfxProjectSourcePinned)
	}
	if cfg.AutoProjects && a != nil {
		st := a.projectState()
		st.mu.Lock()
		type derived struct {
			slug string
			d    lfxDerivedProject
		}
		var ds []derived
		for slug, d := range st.derived {
			ds = append(ds, derived{slug, *d})
		}
		st.mu.Unlock()
		sort.Slice(ds, func(i, j int) bool {
			if len(ds[i].d.Repos) != len(ds[j].d.Repos) {
				return len(ds[i].d.Repos) > len(ds[j].d.Repos)
			}
			return ds[i].slug < ds[j].slug
		})
		for _, d := range ds {
			e := add(d.slug, lfxProjectSourceDerived)
			e.Repos = append([]string(nil), d.d.Repos...)
			seen := d.d.LastSeen
			e.LastSeen = &seen
		}
	}
	var out []string
	entries := make([]lfxProjectEntry, 0, len(order))
	for _, e := range order {
		switch {
		case excluded[e.Slug]:
			e.Dropped = lfxProjectDroppedExcluded
		case len(out) >= cfg.MaxProjects:
			e.Dropped = lfxProjectDroppedCap
		default:
			e.Included = true
			out = append(out, e.Slug)
		}
		entries = append(entries, *e)
	}
	// Excluded slugs that nothing pinned or derived still show, so an
	// operator can see the exclusion is set.
	for _, slug := range cfg.Exclude {
		if byslug[slug] == nil {
			entries = append(entries, lfxProjectEntry{Slug: slug, Dropped: lfxProjectDroppedExcluded})
		}
	}
	return out, entries
}

// lfxProjectsLoop refreshes the derived projects in the background until the
// hub stops. Each pass is a no-op unless the source and the derivation are
// on with a token.
func (s *HubServer) lfxProjectsLoop() {
	s.refreshLFXProjects()
	t := time.NewTicker(lfxProjectsRefreshEvery)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			s.refreshLFXProjects()
		case <-s.saveLoopStop:
			return
		}
	}
}

func (s *HubServer) refreshLFXProjects() {
	if s == nil || s.lfxInsights == nil {
		return
	}
	cfg, err := lfxInsightsConfigFromEnv()
	if err != nil || !cfg.Enabled || cfg.Token == "" || !cfg.AutoProjects {
		return
	}
	repos := s.lfxFleetPublicRepos()
	ctx, cancel := context.WithTimeout(context.Background(), lfxProjectsRefreshTimeout)
	defer cancel()
	if err := s.lfxInsights.refreshProjects(ctx, s.lfxInsights.clientFor(cfg), cfg, repos); err != nil && s.logger != nil {
		// The client keeps the token out of its errors; repos are not logged.
		s.logger.Warn("lfx insights project listing failed; keeping the last good project map",
			"error", redactToken(err.Error(), cfg.Token))
	}
}

// lfxProjectsReport is the admin view of the effective project set.
type lfxProjectsReport struct {
	Enabled      bool              `json:"enabled"`
	AutoProjects bool              `json:"auto_projects"`
	ConfigError  string            `json:"config_error,omitempty"`
	Effective    []string          `json:"effective"`
	Projects     []lfxProjectEntry `json:"projects"`
	MaxProjects  int               `json:"max_projects"`
	FleetRepos   int               `json:"fleet_public_repos"`
	DerivedAt    *time.Time        `json:"derived_at,omitempty"`
	Map          lfxProjectMapView `json:"project_map"`
}

type lfxProjectMapView struct {
	Projects  int        `json:"projects"`
	Truncated bool       `json:"truncated,omitempty"`
	FetchedAt *time.Time `json:"fetched_at,omitempty"`
	NextFetch *time.Time `json:"next_fetch,omitempty"`
	TTL       string     `json:"ttl"`
	LastError string     `json:"last_error,omitempty"`
	ErrorAt   *time.Time `json:"last_error_at,omitempty"`
}

func lfxTimePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// lfxProjectsStatus builds the admin report. It never carries the token.
func (s *HubServer) lfxProjectsStatus() lfxProjectsReport {
	cfg, err := lfxInsightsConfigFromEnv()
	rep := lfxProjectsReport{
		Enabled:      cfg.Enabled,
		AutoProjects: cfg.AutoProjects,
		MaxProjects:  cfg.MaxProjects,
		Map:          lfxProjectMapView{TTL: cfg.ProjectMapTTL.String()},
		Effective:    []string{},
		Projects:     []lfxProjectEntry{},
	}
	if err != nil {
		rep.ConfigError = err.Error()
	}
	if s == nil || s.lfxInsights == nil {
		return rep
	}
	rep.Effective, rep.Projects = s.lfxInsights.effectiveProjects(cfg)
	if rep.Effective == nil {
		rep.Effective = []string{}
	}
	st := s.lfxInsights.projectState()
	st.mu.Lock()
	defer st.mu.Unlock()
	rep.FleetRepos = st.repoCount
	rep.DerivedAt = lfxTimePtr(st.derivedAt)
	if st.pmap != nil {
		rep.Map.Projects, rep.Map.Truncated = st.pmap.projects, st.pmap.truncated
		rep.Map.FetchedAt = lfxTimePtr(st.pmap.fetchedAt)
	}
	rep.Map.NextFetch = lfxTimePtr(st.nextFetch)
	rep.Map.LastError = redactToken(st.lastErr, cfg.Token)
	rep.Map.ErrorAt = lfxTimePtr(st.lastErrAt)
	return rep
}

// handleAdminLFXProjects serves the effective LFX Insights project set and
// where each entry came from. Admin-only (requireAdmin at registration).
func (s *HubServer) handleAdminLFXProjects(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(s.lfxProjectsStatus())
}
