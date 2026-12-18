package dashboard

import (
	"net/http"
	"strings"
	"sync"
	"time"
)

// Contributor self stats (hivecommons/hive#25051, Forager H15).
//
// GET /api/v1/contributor/me/stats answers one question for the caller: where
// do I stand on this hive. It is authenticated by the contributor registration
// token (as /api/contribute/token and /api/v1/contributor/me/waiting are) and
// the contributor is read from the token, never from the request, so it can
// only ever describe its caller.
//
// Every number is derived from data the hub already keeps:
//
//   - tasks_completed: the profile's completed task count, the figure the
//     public leaderboard ranks by.
//   - prs_opened: completions that reported a pull request (TasksWithPR), the
//     count tier auto-promotion reads.
//   - prs_merged: merged PRs in the clanker resolution ledger, the same n the
//     leaderboard's clanker stats show.
//   - tier: the stored trust tier, what it allows and the next tier's public
//     rule (docs/contributor-trust-and-roles.md), with the caller's progress.
//   - leaderboard: the caller's position among contributors, the ordering the
//     Me card uses. null when the contributor opted out of the leaderboard.

const (
	contributorStatsSchema = "hive.contributor.stats/v1"
	contributorStatsWindow = "all_time"

	// contributorStatsCacheTTL bounds how often one contributor's stats are
	// recomputed: the rank needs the full leaderboard build.
	contributorStatsCacheTTL = 60 * time.Second

	contributorStatsGrantRequirement = "granted by an operator"
)

// contributorStatsNow is the clock the cache reads; tests replace it.
var contributorStatsNow = time.Now

// contributorTierAllows is what each tier may do, from the public tier table.
var contributorTierAllows = map[string][]string{
	contributorTierNewcomer:    {"rate-limited task claims"},
	contributorTierContributor: {"rate-limited task claims", "default delegated roles (scanner, quality, outreach)"},
	contributorTierTrusted:     {"higher-trust workflows", "privileged delegated roles with explicit grants"},
	contributorTierMerger:      {"higher-trust workflows", "queue other people's PRs for auto-merge on green"},
	contributorTierAdvisor:     {"advisory and invite tier"},
}

type contributorStatsNext struct {
	Name     string         `json:"name"`
	Requires []string       `json:"requires"`
	Progress map[string]int `json:"progress"`
}

type contributorStatsTier struct {
	Name   string                `json:"name"`
	Allows []string              `json:"allows"`
	Next   *contributorStatsNext `json:"next"`
}

type contributorStatsLeaderboard struct {
	Rank    int  `json:"rank"`
	Of      int  `json:"of"`
	OptedIn bool `json:"opted_in"`
}

// contributorStats is the hive.contributor.stats/v1 document.
type contributorStats struct {
	Schema         string                       `json:"schema"`
	Contributor    string                       `json:"contributor"`
	Window         string                       `json:"window"`
	TasksCompleted int                          `json:"tasks_completed"`
	PRsOpened      int                          `json:"prs_opened"`
	PRsMerged      int                          `json:"prs_merged"`
	Tier           contributorStatsTier         `json:"tier"`
	Leaderboard    *contributorStatsLeaderboard `json:"leaderboard"`
}

// contributorStatsNextTier is the tier after the caller's and the public rule
// for reaching it; nil past the top. Only rules already documented are
// returned: the two numeric thresholds and "granted by an operator".
func contributorStatsNextTier(p *ContributorProfile) *contributorStatsNext {
	switch p.TrustTier {
	case contributorTierNewcomer:
		return &contributorStatsNext{
			Name:     contributorTierContributor,
			Requires: []string{"5 completed tasks that opened a pull request"},
			Progress: map[string]int{"tasks_with_pr": p.TasksWithPR, "tasks_with_pr_needed": contributorAutoPromoteAt},
		}
	case contributorTierContributor:
		return &contributorStatsNext{
			Name:     contributorTierTrusted,
			Requires: []string{"about 20 completed tasks that opened a pull request", contributorStatsGrantRequirement},
			Progress: map[string]int{"tasks_with_pr": p.TasksWithPR, "tasks_with_pr_needed": contributorTrustedAt},
		}
	case contributorTierTrusted:
		return &contributorStatsNext{Name: contributorTierMerger, Requires: []string{contributorStatsGrantRequirement}, Progress: map[string]int{}}
	case contributorTierMerger:
		return &contributorStatsNext{Name: contributorTierAdvisor, Requires: []string{contributorStatsGrantRequirement}, Progress: map[string]int{}}
	}
	return nil
}

// contributorLeaderboardPosition returns the caller's rank among contributors
// (agents excluded, as on the Me card) and how many there are; rank is 0 when
// the caller is not listed.
func (s *Server) contributorLeaderboardPosition(login string) (rank, of int) {
	for _, e := range s.LeaderboardForHub() {
		if e.IsAgent {
			continue
		}
		of++
		if strings.EqualFold(e.GitHubUsername, login) {
			rank = of
		}
	}
	return rank, of
}

func (s *Server) buildContributorStats(p *ContributorProfile) contributorStats {
	st := contributorStats{
		Schema:         contributorStatsSchema,
		Contributor:    p.GitHubUsername,
		Window:         contributorStatsWindow,
		TasksCompleted: p.TasksCompleted,
		PRsOpened:      p.TasksWithPR,
		Tier: contributorStatsTier{
			Name:   p.TrustTier,
			Allows: contributorTierAllows[p.TrustTier],
			Next:   contributorStatsNextTier(p),
		},
	}
	if st.Tier.Allows == nil {
		st.Tier.Allows = []string{}
	}
	if cs := clankerStatsFor(s.clankerStatsByUser(contributorStatsNow()), p.GitHubUsername); cs != nil {
		st.PRsMerged = cs.AllTime.N
	}
	if !p.LeaderboardOptOut {
		if rank, of := s.contributorLeaderboardPosition(p.GitHubUsername); rank > 0 {
			st.Leaderboard = &contributorStatsLeaderboard{Rank: rank, Of: of, OptedIn: true}
		}
	}
	return st
}

type contributorStatsCacheEntry struct {
	at    time.Time
	stats contributorStats
}

// contributorStatsCaches holds one cache per Server, keyed by lowercase login.
var contributorStatsCaches sync.Map // *Server -> *contributorStatsCache

type contributorStatsCache struct {
	mu      sync.Mutex
	entries map[string]contributorStatsCacheEntry
}

func (s *Server) contributorStatsCached(p *ContributorProfile) contributorStats {
	v, _ := contributorStatsCaches.LoadOrStore(s, &contributorStatsCache{entries: map[string]contributorStatsCacheEntry{}})
	c, ok := v.(*contributorStatsCache)
	if !ok {
		return s.buildContributorStats(p)
	}
	key := strings.ToLower(p.GitHubUsername)
	now := contributorStatsNow()
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, hit := c.entries[key]; hit && now.Sub(e.at) < contributorStatsCacheTTL {
		return e.stats
	}
	st := s.buildContributorStats(p)
	c.entries[key] = contributorStatsCacheEntry{at: now, stats: st}
	return st
}

// handleContributorStats serves GET /api/v1/contributor/me/stats.
func (s *Server) handleContributorStats(w http.ResponseWriter, r *http.Request) {
	p, reason := authenticateContributorToken(registrationTokenFromAuthorization(r), s.contributorTokenPolicy())
	if p == nil {
		jsonError(w, reason, http.StatusUnauthorized)
		return
	}
	if p.TrustTier == contributorTierRevoked {
		jsonError(w, "Access has been revoked", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=60")
	jsonResponse(w, s.contributorStatsCached(p))
}
