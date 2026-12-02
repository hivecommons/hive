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
//   - Derived. The union of repos the registered hives manage (hosted
//     records, plus hives known only from heartbeats that report
//     github.com), kept to public github.com repos (the same hive rules as
//     the DIBS feed, and a repo must be verifiably public: a private repo,
//     or one whose visibility is not yet known, is skipped). The derivation
//     asks GitHub itself about repos with no verdict yet, a bounded number
//     per pass, so a cold cache after a restart does not hide the fleet.
//     LFX Insights has no route that maps a repo to its project (the
//     listing filters only by project name), so the hub reads the project
//     listing (each project with its repository URLs) once per map TTL and
//     matches locally. No fleet repo name is sent to LFX. A repo that
//     matches no project is a cached negative answer until the map is read
//     again.
//   - Pinned. HIVE_HUB_LFX_INSIGHTS_PROJECTS, always included.
//   - Excluded. HIVE_HUB_LFX_INSIGHTS_EXCLUDE, never included, even pinned.
//
// The listing is read in the background (lfxProjectsLoop), never during a
// user's refresh, one page at a time. It is larger than one hour's request
// budget, so it is walked across refresh passes: the cursor and the partial
// map carry from one pass to the next, each rolling hour spends at most
// 1/lfxListBudgetShare of the hourly limit on it, and the new map replaces
// the last good one only once the walk reaches the end. A failed page keeps
// the walk's progress and the last good map, and the walk resumes after
// lfxProjectMapRetry. A derived project stays until no joined hive has
// managed a matching repo for one map TTL. Admins see the effective set and
// where each entry came from at GET /api/saas/admin/lfx-insights-projects.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/lfxinsights"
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
	// lfxListMaxPagesEnv bounds the pages of one full walk of the project
	// listing (lfxinsights.ListPageSize projects a page). A walk that hits
	// it is reported truncated, with a warning in the log and the report.
	lfxListMaxPagesEnv = "HIVE_HUB_LFX_INSIGHTS_LIST_MAX_PAGES"
	// lfxVerifyPerPassEnv bounds the GitHub visibility checks one pass makes
	// for fleet repos with no verdict yet.
	lfxVerifyPerPassEnv = "HIVE_HUB_LFX_INSIGHTS_VERIFY_PER_PASS" // #nosec G101 -- the name of an environment variable, not a credential
	// lfxMaxProjectsEnv caps the effective project list. Pinned projects
	// come first, then derived ones by the number of matching repos.
	lfxMaxProjectsEnv = "HIVE_HUB_LFX_INSIGHTS_MAX_PROJECTS"

	lfxAutoProjectsDefault  = true
	lfxProjectMapTTLDefault = 24 * time.Hour
	lfxProjectMapTTLMin     = time.Hour
	lfxProjectMapTTLMax     = 7 * 24 * time.Hour
	lfxListMaxPagesDefault  = 1000
	lfxListMaxPagesMax      = 5000
	lfxVerifyPerPassDefault = 50
	lfxVerifyPerPassMax     = 500
	lfxMaxProjectsDefault   = 40
	lfxMaxProjectsCeiling   = 200
	lfxMaxExcludedProjects  = 200
	lfxProjectMapRetry      = 30 * time.Minute
	lfxProjectsRefreshEvery = 10 * time.Minute
	// lfxListBudgetShare: the listing may spend at most 1/lfxListBudgetShare
	// of the hourly request limit in any rolling hour, leaving the rest to
	// the leaderboards.
	lfxListBudgetShare        = 2
	lfxListBudgetWindow       = time.Hour
	lfxProjectsRefreshTimeout = 10 * time.Minute
	// lfxVerifyTimeout bounds one pass's GitHub visibility checks.
	lfxVerifyTimeout = 2 * time.Minute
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

// Reasons the fleet scan leaves a hive out, beyond saasHivePublicGitHubSkip.
const (
	// lfxSkipUnknownHost: a hive known only from heartbeats that does not
	// report github.com explicitly.
	lfxSkipUnknownHost = "unknown_host"
	// lfxSkipNoRepos: an eligible hive with no repo recorded.
	lfxSkipNoRepos = "no_repos"
)

// lfxFleetSkips counts what the fleet scan left out, by reason. Counts only:
// the report never names a skipped repo or hive.
type lfxFleetSkips struct {
	// Hives is the number of hives scanned.
	Hives int `json:"hives"`
	// PrivateRepos: GitHub says private (or not found).
	PrivateRepos int `json:"private_repos"`
	// UnverifiedRepos: no visibility verdict yet; checked on a later pass.
	UnverifiedRepos  int `json:"unverified_repos"`
	GHEHives         int `json:"ghe_hives"`
	UnknownHostHives int `json:"unknown_host_hives"`
	OtherForgeHives  int `json:"other_forge_hives"`
	PlaceholderHives int `json:"placeholder_hives"`
	NoRepoHives      int `json:"no_repo_hives"`
}

func (k *lfxFleetSkips) addHive(reason string) {
	switch reason {
	case hiveSkipGHE:
		k.GHEHives++
	case hiveSkipOtherForge:
		k.OtherForgeHives++
	case hiveSkipPlaceholder:
		k.PlaceholderHives++
	case lfxSkipUnknownHost:
		k.UnknownHostHives++
	case lfxSkipNoRepos:
		k.NoRepoHives++
	}
}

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
	pages     int
	truncated bool
	fetchedAt time.Time
}

// lfxListingWalk is a read of the listing in progress across passes.
type lfxListingWalk struct {
	// cursor is where the next page starts; "" with pages == 0 is the start.
	cursor    string
	byRepo    map[string][]string
	projects  int
	pages     int
	startedAt time.Time
}

// add indexes one chunk of the listing by repo.
func (w *lfxListingWalk) add(list []lfxinsights.ProjectRepositories) {
	for _, p := range list {
		w.projects++
		slug := strings.ToLower(strings.TrimSpace(p.Slug))
		if slug == "" || len(slug) > lfxMaxSlugLen {
			continue
		}
		for _, r := range p.Repositories {
			if key, ok := lfxRepoKey(r.URL); ok && !slices.Contains(w.byRepo[key], slug) {
				w.byRepo[key] = append(w.byRepo[key], slug)
			}
		}
	}
}

// lfxListingStep is what one pass of the listing walk did.
type lfxListingStep struct {
	pages     int
	completed bool
	truncated bool
	// stalled: the pass ended (deadline or client budget) before any page.
	stalled bool
}

// lfxProjectState is the derivation's memory: the last good map, when to
// read the listing again, and the derived projects.
type lfxProjectState struct {
	mu        sync.Mutex
	pmap      *lfxProjectMap
	walk      *lfxListingWalk
	nextFetch time.Time
	// listSpent holds when each listing page of the last budget window was
	// read.
	listSpent []time.Time
	lastErr   string
	lastErrAt time.Time
	derived   map[string]*lfxDerivedProject
	derivedAt time.Time
	repoCount int
	skips     lfxFleetSkips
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

// lfxFleetHives is every hive the derivation scans: the hosted records, plus
// hives known only from heartbeats (self-hosted spokes without a hosted
// record). A heartbeat-only hive joins only when it reports github.com and
// the github forge kind explicitly: an old spoke that reports no host or no
// kind may be on GitHub Enterprise or another forge, whose repo names must
// not be sent to github.com to check.
func (s *HubServer) lfxFleetHives() (hives []SaaSHive, unknownHost int) {
	hives = listSaaSHives()
	hosted := make(map[string]bool, len(hives))
	for i := range hives {
		hosted[hives[i].ID] = true
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for i := range s.registry.Hives {
		e := &s.registry.Hives[i]
		if e.ID == "" || hosted[e.ID] {
			continue
		}
		// A spoke on another forge reports the github.com default host
		// with an empty github block, and spokes older than forge_kind
		// report no kind at all, so the kind must say github too.
		if e.GitHubHost == "" || !sameGitHubHost(e.GitHubHost, publicGitHubHost) || e.ForgeKind != string(ForgeGitHub) {
			unknownHost++
			continue
		}
		hives = append(hives, SaaSHive{
			ID:          e.ID,
			Org:         e.Org,
			Repos:       append([]string(nil), e.Repos...),
			PrimaryRepo: e.PrimaryRepo,
			GitHubHost:  e.GitHubHost,
			Forge:       e.ForgeKind,
		})
	}
	return hives, unknownHost
}

// lfxFleetCandidates is the union of repos of the hives on public github.com
// under a real org, deduplicated ignoring case (the first spelling is kept,
// as the visibility cache keys on it), with the hives left out counted by
// reason. Visibility is not judged here.
func (s *HubServer) lfxFleetCandidates() ([]string, lfxFleetSkips) {
	hives, unknownHost := s.lfxFleetHives()
	skips := lfxFleetSkips{Hives: len(hives) + unknownHost, UnknownHostHives: unknownHost}
	seen := make(map[string]bool)
	var out []string
	for i := range hives {
		sh := &hives[i]
		if reason := s.saasHivePublicGitHubSkip(sh); reason != "" {
			skips.addHive(reason)
			continue
		}
		ids := saasHiveRepoIDs(sh)
		if len(ids) == 0 {
			skips.addHive(lfxSkipNoRepos)
			continue
		}
		for _, repoID := range ids {
			key := strings.ToLower(repoID)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, repoID)
		}
	}
	return out, skips
}

// lfxFleetRepos is the candidates that are verifiably public on github.com,
// lower-cased and sorted, with the skip counts. Unlike the DIBS feed, a
// hive's is_public flag alone does not admit a repo: each repo needs a
// public verdict, so a private repo name never enters the derivation. It
// never blocks: a repo without a verdict is counted unverified and a lazy
// check is scheduled (refreshLFXProjects also checks a bounded number of
// them itself before the listing step).
func (s *HubServer) lfxFleetRepos() ([]string, lfxFleetSkips) {
	candidates, skips := s.lfxFleetCandidates()
	checker := s.dibsChecker()
	var out []string
	for _, repoID := range candidates {
		if checker.isPublic(repoID) {
			out = append(out, strings.ToLower(repoID))
			continue
		}
		if _, known := checker.verdict(repoID); known {
			skips.PrivateRepos++
		} else {
			skips.UnverifiedRepos++
		}
	}
	sort.Strings(out)
	return out, skips
}

// lfxFleetPublicRepos is lfxFleetRepos without the counts.
func (s *HubServer) lfxFleetPublicRepos() []string {
	repos, _ := s.lfxFleetRepos()
	return repos
}

// refreshProjects advances the listing walk, then matches repos. The hub's
// loop (refreshLFXProjects) runs the two steps itself so it can read the
// fleet after the listing step; tests use this.
func (a *lfxAffiliator) refreshProjects(ctx context.Context, client lfxClient, cfg lfxInsightsConfig, repos []string) error {
	_, err := a.advanceListing(ctx, client, cfg)
	a.matchProjects(cfg, repos, lfxFleetSkips{})
	return err
}

// advanceListing reads the next chunk of the listing when a read is due,
// inside the listing's share of the hourly budget. A walk that reaches the
// end (or the ListMaxPages bound) replaces the map. A failed page keeps the
// walk's progress and the last good map, and the walk resumes after
// lfxProjectMapRetry. Running out of pass time or of the client's budget is
// not a failure: the next pass continues.
func (a *lfxAffiliator) advanceListing(ctx context.Context, client lfxClient, cfg lfxInsightsConfig) (lfxListingStep, error) {
	st := a.projectState()
	now := a.clock()
	maxPages := cfg.ListMaxPages
	if maxPages <= 0 {
		maxPages = lfxListMaxPagesDefault
	}

	st.mu.Lock()
	if now.Before(st.nextFetch) {
		st.mu.Unlock()
		return lfxListingStep{}, nil
	}
	kept := st.listSpent[:0]
	for _, at := range st.listSpent {
		if now.Sub(at) < lfxListBudgetWindow {
			kept = append(kept, at)
		}
	}
	st.listSpent = kept
	if st.walk == nil {
		st.walk = &lfxListingWalk{byRepo: make(map[string][]string), startedAt: now}
	}
	w := st.walk
	if w.pages >= maxPages {
		// The bound was lowered below a walk in progress: end it as
		// truncated rather than stall.
		step := lfxListingStep{}
		a.finishWalkLocked(st, w, true, now, cfg, &step)
		st.mu.Unlock()
		return step, nil
	}
	allowance := min(lfxListHourlyPages(cfg)-len(st.listSpent), maxPages-w.pages)
	cursor := w.cursor
	st.mu.Unlock()
	if allowance <= 0 {
		// This hour's share is spent: the next pass continues.
		return lfxListingStep{}, nil
	}

	chunk, err := client.ListProjectsFrom(ctx, cursor, allowance)

	st.mu.Lock()
	defer st.mu.Unlock()
	if st.walk != w {
		// Another pass replaced the walk meanwhile; its state wins.
		return lfxListingStep{}, nil
	}
	now = a.clock()
	spent := chunk.Pages
	if err != nil && !errors.Is(err, lfxinsights.ErrBudgetSpent) && !errors.Is(err, lfxinsights.ErrRateLimited) &&
		!errors.Is(err, lfxinsights.ErrUnauthorized) {
		// The failed request cost a request too (a refusal from the
		// client's own budget or backoff sent nothing).
		spent++
	}
	for range spent {
		st.listSpent = append(st.listSpent, now)
	}
	w.add(chunk.Projects)
	w.pages += chunk.Pages
	if err == nil || chunk.Pages > 0 {
		// On an error with no page read the cursor stays where it was, so
		// an empty cursor never restarts a walk part way through.
		w.cursor = chunk.NextCursor
	}
	step := lfxListingStep{pages: chunk.Pages}
	if chunk.Pages > 0 && st.lastErr != "" {
		// A page read again: the walk is moving, so an old error is stale.
		st.lastErr, st.lastErrAt = "", time.Time{}
	}
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, lfxinsights.ErrBudgetSpent) {
			// Out of pass time, or the leaderboards spent the client's
			// budget: keep the progress and continue on the next pass.
			step.stalled = chunk.Pages == 0
			return step, nil
		}
		st.lastErr = redactToken(err.Error(), cfg.Token)
		st.lastErrAt = now
		st.nextFetch = now.Add(lfxProjectMapRetry)
		return step, err
	}
	if chunk.NextCursor != "" && w.pages < maxPages {
		// More pages: the next pass continues the walk.
		return step, nil
	}
	if ferr := a.finishWalkLocked(st, w, chunk.NextCursor != "", now, cfg, &step); ferr != nil {
		return step, ferr
	}
	return step, nil
}

// finishWalkLocked ends walk w: an empty walk keeps the last good map and
// reports errLFXEmptyListing; otherwise its map replaces the last good one.
// Called with st.mu held.
func (a *lfxAffiliator) finishWalkLocked(st *lfxProjectState, w *lfxListingWalk, truncated bool, now time.Time, cfg lfxInsightsConfig, step *lfxListingStep) error {
	st.walk = nil
	if w.projects == 0 {
		// An empty listing is an upstream fault, not a world with no
		// projects: keep the last good map.
		st.lastErr = errLFXEmptyListing.Error()
		st.lastErrAt = now
		st.nextFetch = now.Add(lfxProjectMapRetry)
		return errLFXEmptyListing
	}
	step.completed = true
	step.truncated = truncated
	st.pmap = &lfxProjectMap{byRepo: w.byRepo, projects: w.projects, pages: w.pages, truncated: truncated, fetchedAt: now}
	st.lastErr = ""
	st.lastErrAt = time.Time{}
	st.nextFetch = now.Add(cfg.ProjectMapTTL)
	return nil
}

// matchProjects matches repos against the last good map and the walk in
// progress (a match found part way through a walk is real), and prunes
// derived projects no repo has matched for one map TTL.
func (a *lfxAffiliator) matchProjects(cfg lfxInsightsConfig, repos []string, skips lfxFleetSkips) {
	st := a.projectState()
	now := a.clock()
	st.mu.Lock()
	defer st.mu.Unlock()
	st.repoCount = len(repos)
	st.skips = skips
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
	var maps []map[string][]string
	if st.pmap != nil {
		maps = append(maps, st.pmap.byRepo)
	}
	if st.walk != nil && st.walk.pages > 0 {
		maps = append(maps, st.walk.byRepo)
	}
	if len(maps) > 0 {
		matched := make(map[string][]string)
		for _, repo := range repos {
			key := strings.ToLower(repo)
			var slugs []string
			for _, m := range maps {
				for _, slug := range m[key] {
					if !slices.Contains(slugs, slug) {
						slugs = append(slugs, slug)
					}
				}
			}
			for _, slug := range slugs {
				matched[slug] = append(matched[slug], repo)
			}
		}
		for slug, rs := range matched {
			sort.Strings(rs)
			st.derived[slug] = &lfxDerivedProject{Repos: rs, LastSeen: now}
		}
		st.derivedAt = now
	}
	ttl := cfg.ProjectMapTTL
	if ttl <= 0 {
		ttl = lfxProjectMapTTLDefault
	}
	for slug, d := range st.derived {
		if now.Sub(d.LastSeen) >= ttl {
			delete(st.derived, slug)
		}
	}
}

// lfxListHourlyPages is the listing's share of the hourly request limit:
// the pages it may read in any rolling hour.
func lfxListHourlyPages(cfg lfxInsightsConfig) int {
	limit := cfg.HourlyLimit
	if limit <= 0 {
		limit = lfxHourlyLimitDefault
	}
	return max(1, limit/lfxListBudgetShare)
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
	// Ask GitHub about fleet repos with no visibility verdict yet, a bounded
	// number per pass, so a cold cache after a restart does not leave every
	// repo unverified (isPublic alone starts only a few lazy checks).
	if candidates, _ := s.lfxFleetCandidates(); len(candidates) > 0 {
		vctx, vcancel := context.WithTimeout(context.Background(), lfxVerifyTimeout)
		s.dibsChecker().verifyUnknown(vctx, candidates, cfg.VerifyPerPass)
		vcancel()
	}
	ctx, cancel := context.WithTimeout(context.Background(), lfxProjectsRefreshTimeout)
	defer cancel()
	step, err := s.lfxInsights.advanceListing(ctx, s.lfxInsights.clientFor(cfg), cfg)
	if err != nil && s.logger != nil {
		// The client keeps the token out of its errors; repos are not logged.
		s.logger.Warn("lfx insights project listing failed; keeping the last good project map",
			"error", redactToken(err.Error(), cfg.Token))
	}
	if step.stalled && s.logger != nil {
		s.logger.Info("lfx insights project listing pass ended before reading a page; continuing next pass")
	}
	if step.truncated && s.logger != nil {
		s.logger.Warn("lfx insights project listing hit its page bound; projects past it are not matched",
			"pages", cfg.ListMaxPages, "raise", lfxListMaxPagesEnv)
	}
	// The fleet is read after the listing step, which can take minutes, so
	// the match uses the verdicts gathered meanwhile.
	repos, skips := s.lfxFleetRepos()
	s.lfxInsights.matchProjects(cfg, repos, skips)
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
	// FleetSkipped counts what the fleet scan left out, by reason. It
	// never names a repo or a hive.
	FleetSkipped lfxFleetSkips     `json:"fleet_skipped"`
	DerivedAt    *time.Time        `json:"derived_at,omitempty"`
	Map          lfxProjectMapView `json:"project_map"`
	// Warnings are conditions an operator should act on or wait out.
	Warnings []string `json:"warnings,omitempty"`
}

type lfxProjectMapView struct {
	Projects  int        `json:"projects"`
	Pages     int        `json:"pages,omitempty"`
	Truncated bool       `json:"truncated,omitempty"`
	FetchedAt *time.Time `json:"fetched_at,omitempty"`
	NextFetch *time.Time `json:"next_fetch,omitempty"`
	TTL       string     `json:"ttl"`
	// HourlyPages is the listing's share of the hourly request limit.
	HourlyPages int `json:"hourly_pages"`
	// MaxPages bounds one full walk (HIVE_HUB_LFX_INSIGHTS_LIST_MAX_PAGES).
	MaxPages int `json:"max_pages"`
	// Walk is the read of the listing in progress, if any.
	Walk      *lfxListingWalkView `json:"walk,omitempty"`
	LastError string              `json:"last_error,omitempty"`
	ErrorAt   *time.Time          `json:"last_error_at,omitempty"`
}

// lfxListingWalkView is the progress of a listing walk.
type lfxListingWalkView struct {
	Pages     int       `json:"pages"`
	Projects  int       `json:"projects"`
	StartedAt time.Time `json:"started_at"`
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
		Map: lfxProjectMapView{
			TTL:         cfg.ProjectMapTTL.String(),
			HourlyPages: lfxListHourlyPages(cfg),
			MaxPages:    cfg.ListMaxPages,
		},
		Effective: []string{},
		Projects:  []lfxProjectEntry{},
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
	rep.FleetSkipped = st.skips
	rep.DerivedAt = lfxTimePtr(st.derivedAt)
	if st.pmap != nil {
		rep.Map.Projects, rep.Map.Pages, rep.Map.Truncated = st.pmap.projects, st.pmap.pages, st.pmap.truncated
		rep.Map.FetchedAt = lfxTimePtr(st.pmap.fetchedAt)
	}
	if st.walk != nil {
		rep.Map.Walk = &lfxListingWalkView{Pages: st.walk.pages, Projects: st.walk.projects, StartedAt: st.walk.startedAt}
	}
	rep.Map.NextFetch = lfxTimePtr(st.nextFetch)
	rep.Map.LastError = redactToken(st.lastErr, cfg.Token)
	rep.Map.ErrorAt = lfxTimePtr(st.lastErrAt)
	rep.Warnings = lfxProjectsWarnings(cfg, st)
	return rep
}

// lfxProjectsWarnings lists what the operator should know about the
// derivation's coverage. Called with st.mu held.
func lfxProjectsWarnings(cfg lfxInsightsConfig, st *lfxProjectState) []string {
	if !cfg.AutoProjects {
		return nil
	}
	var out []string
	if st.pmap != nil && st.pmap.truncated {
		out = append(out, fmt.Sprintf("the project listing stopped at %d pages (%s), so projects past them are not matched; raise it",
			st.pmap.pages, lfxListMaxPagesEnv))
	}
	if st.pmap == nil && st.walk != nil {
		out = append(out, fmt.Sprintf("the first project listing is still being read (%d pages so far, at most %d an hour); derived projects fill in as it goes",
			st.walk.pages, lfxListHourlyPages(cfg)))
	}
	if n := st.skips.UnverifiedRepos; n > 0 {
		out = append(out, fmt.Sprintf("%d fleet repos have no GitHub visibility verdict yet; up to %d are checked each pass", n, cfg.VerifyPerPass))
	}
	return out
}

// handleAdminLFXProjects serves the effective LFX Insights project set and
// where each entry came from. Admin-only (requireAdmin at registration).
func (s *HubServer) handleAdminLFXProjects(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(s.lfxProjectsStatus())
}
