package dashboard

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/hub/spoke"
)

// LeaderboardEntry is the JSON shape returned by the leaderboard API.
type LeaderboardEntry struct {
	Rank           int                      `json:"rank"`
	GitHubUsername string                   `json:"github_username"`
	AvatarURL      string                   `json:"avatar_url"`
	TrustTier      string                   `json:"trust_tier"`
	TasksCompleted int                      `json:"tasks_completed"`
	TasksFailed    int                      `json:"tasks_failed"`
	Abandoned      int                      `json:"abandoned"`
	Findings       int                      `json:"findings,omitempty"`
	RegisteredAt   string                   `json:"registered_at"`
	Team           *ContributorTeamMetadata `json:"team,omitempty"`
	// EquippedTitle is the contributor's self-chosen dossier title (e.g.
	// "WOLFHERDER"); rendered as a small accent after the name. Optional.
	EquippedTitle string `json:"equipped_title,omitempty"`
	Active        bool   `json:"active,omitempty"`
	CurrentTask   string `json:"current_task,omitempty"`
	IsAgent       bool   `json:"is_agent,omitempty"`
	Emoji         string `json:"emoji,omitempty"`
	// StagesCompleted is the number of run stage completions credited to this
	// identity from the lifecycle timeline (#8349). A pointer so a consumer can
	// tell "this spoke reported zero" from "this spoke never reported" (nil).
	StagesCompleted *int                          `json:"stages_completed,omitempty"`
	Achievement2    ContributorAchievementSummary `json:"achievement_2"`
	// ClankerStats is the clanker's MTTR and rework over all-time and the
	// last 30 days, with sample sizes (hivecommons/hive#20604). Aggregates
	// only: the per-PR rows stay on the authenticated contributors API.
	// Absent until the clanker has a resolved PR on this hive.
	ClankerStats *spoke.ClankerStats `json:"clanker_stats,omitempty"`
}

// attachClankerStats fills ClankerStats on the contributor (non-agent)
// entries.
func (s *Server) attachClankerStats(entries []LeaderboardEntry) {
	if len(entries) == 0 {
		return
	}
	all := s.clankerStatsByUser(time.Now())
	if len(all) == 0 {
		return
	}
	for i := range entries {
		if entries[i].IsAgent {
			continue
		}
		entries[i].ClankerStats = clankerStatsFor(all, entries[i].GitHubUsername)
	}
}

// buildLeaderboard loads all contributor profiles, sorts by tasks completed
// descending, and returns ranked entries with secrets stripped.
func buildLeaderboardWithActivity(activity []ActivityEntry) []LeaderboardEntry {
	return buildLeaderboardWithInputs(achievement2Inputs{Activity: activity})
}

func buildLeaderboardWithInputs(inputs achievement2Inputs) []LeaderboardEntry {
	profiles := listContributorProfiles()
	sort.Slice(profiles, func(i, j int) bool {
		return profiles[i].TasksCompleted > profiles[j].TasksCompleted
	})

	entries := make([]LeaderboardEntry, 0, len(profiles))
	rank := 0
	for _, p := range profiles {
		// Revoked contributors should not appear on the leaderboard.
		if p.TrustTier == "revoked" {
			continue
		}
		rank++
		profileInputs := inputs
		profileInputs.Hives = buildContributorHives(p.GitHubUsername, inputs.LocalHiveID)
		_, achievementSummary := buildAchievements2WithInputs(&p, profileInputs)
		var team *ContributorTeamMetadata
		if p.Team != nil && teamMetadataDeclared(*p.Team) {
			hydrated := hydrateContributorTeam(*p.Team, p.Team.AgentBackend)
			team = &hydrated
		}
		entries = append(entries, LeaderboardEntry{
			Rank:           rank,
			GitHubUsername: p.GitHubUsername,
			AvatarURL:      fmt.Sprintf("https://github.com/%s.png", p.GitHubUsername),
			TrustTier:      p.TrustTier,
			TasksCompleted: p.TasksCompleted,
			TasksFailed:    p.TasksFailed,
			Abandoned:      p.Abandoned,
			RegisteredAt:   p.RegisteredAt,
			Team:           team,
			EquippedTitle:  p.EquippedTitle,
			Achievement2:   achievementSummary,
		})
	}
	return entries
}

func buildLeaderboard() []LeaderboardEntry {
	return buildLeaderboardWithActivity(nil)
}

func (s *Server) handleLeaderboardAPI(w http.ResponseWriter, _ *http.Request) {
	contributors := buildLeaderboardWithInputs(s.achievement2BaseInputs())
	s.attachClankerStats(contributors)
	agents := s.buildAgentLeaderboardEntries()
	jsonResponse(w, map[string]any{
		"leaderboard": contributors,
		"agents":      agents,
	})
}

func (s *Server) ContributorSummary() (registered, active int) {
	profiles := listContributorProfiles()
	registered = len(profiles)
	if s.contributeHub != nil {
		for _, ls := range s.contributeHub.LiveStates() {
			if ls.Active {
				active++
			}
		}
	}
	return
}

func (s *Server) LeaderboardForHub() []LeaderboardEntry {
	entries := buildLeaderboardWithInputs(s.achievement2BaseInputs())
	s.attachClankerStats(entries)
	if s.contributeHub != nil {
		liveStates := s.contributeHub.LiveStates()
		profiles := listContributorProfiles()
		liveByUsername := make(map[string]ContributorLiveState)
		for _, p := range profiles {
			if ls, ok := liveStates[p.ContributorID]; ok {
				liveByUsername[p.GitHubUsername] = ls
			}
		}
		for i := range entries {
			if ls, ok := liveByUsername[entries[i].GitHubUsername]; ok {
				entries[i].Active = ls.Active
				if ls.CurrentTask != nil {
					entries[i].CurrentTask = ls.CurrentTask.Title
				}
			}
		}
	}
	agentEntries := s.buildAgentLeaderboardEntries()
	entries = append(agentEntries, entries...)
	s.applyStageCredit(entries)
	for i := range entries {
		entries[i].Rank = i + 1
	}
	return entries
}

// applyStageCredit stamps StagesCompleted on every entry from the timeline's
// stage completions (#8349). Lease identities are contributor ids, so the
// count is looked up by contributor id first and by username as a fallback
// (agents lease under their agent name, which is also their username here).
// Every entry gets a non-nil value: this spoke knows its own timeline, so
// zero is a real zero; only a spoke too old to send the field leaves it nil.
func (s *Server) applyStageCredit(entries []LeaderboardEntry) {
	counts := s.stageCompletionsByIdentity()
	idByUsername := map[string]string{}
	for _, p := range listContributorProfiles() {
		idByUsername[p.GitHubUsername] = p.ContributorID
	}
	for i := range entries {
		n := counts[entries[i].GitHubUsername]
		if id, ok := idByUsername[entries[i].GitHubUsername]; ok && id != entries[i].GitHubUsername {
			n += counts[id]
		}
		v := n
		entries[i].StagesCompleted = &v
	}
}

func (s *Server) recentContributionActivity() []ActivityEntry {
	if s == nil || s.contributeHub == nil {
		return nil
	}
	return s.contributeHub.RecentActivity()
}

const (
	ghPRExternalRefPrefix    = "gh-"
	agentTierLabel           = "agent"
	agentAvatarURLTemplate   = "https://github.com/identicons/%s.png"
	leaderboardURLPathPrefix = "/leaderboard"
)

func (s *Server) buildAgentLeaderboardEntries() []LeaderboardEntry {
	if s.deps == nil || s.deps.AgentMgr == nil {
		return nil
	}

	agents := s.deps.AgentMgr.AllStatuses()
	entries := make([]LeaderboardEntry, 0, len(agents))

	for name, proc := range agents {
		if !proc.Config.Enabled {
			continue
		}

		prsOpened, issuesFixed, totalFindings := s.countAgentActivity(name)
		tasksCompleted := prsOpened + issuesFixed

		emoji := proc.Config.Emoji
		if emoji == "" {
			emoji = "\U0001F916"
		}

		entries = append(entries, LeaderboardEntry{
			GitHubUsername: name,
			AvatarURL:      fmt.Sprintf(agentAvatarURLTemplate, name),
			TrustTier:      agentTierLabel,
			TasksCompleted: tasksCompleted,
			TasksFailed:    proc.RestartCount,
			Findings:       totalFindings,
			RegisteredAt:   "",
			Team:           ptrContributorTeam(hydrateContributorTeam(ContributorTeamMetadata{AgentBackend: name}, name)),
			IsAgent:        true,
			Emoji:          emoji,
		})
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].TasksCompleted > entries[j].TasksCompleted
	})

	return entries
}

func (s *Server) countAgentActivity(agentName string) (prs, issues, findings int) {
	if s.deps == nil || s.deps.BeadStores == nil {
		return
	}

	store, ok := s.deps.BeadStores[agentName]
	if !ok {
		return
	}

	actor := agentName
	allBeads := store.List(beads.ListFilter{Actor: &actor})
	findings = len(allBeads)
	for _, b := range allBeads {
		if strings.HasPrefix(b.ExternalRef, ghPRExternalRefPrefix) {
			prs++
		}
		if b.Status == beads.StatusDone {
			issues++
		}
	}
	return
}

// handleLeaderboardPage is kept for backward compatibility with the /leaderboard
// route and any external bookmarks. The leaderboard now lives INLINE as a tab on
// the /contribute page (hydrated from GET /api/leaderboard), so this handler is a
// deep-link shim: it redirects to the canonical path-style tab URL
// /contribute/leaderboard, where the tab JS reads location.pathname on load and
// opens the Leaderboard tab. The former standalone full-page render was folded
// into that tab to avoid a duplicate. (The legacy /contribute?tab=leaderboard
// query form still works on load for back-compat, but the canonical shareable
// URL is now the path form.)
func (s *Server) handleLeaderboardPage(w http.ResponseWriter, r *http.Request) {
	target := "/contribute/leaderboard"
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, target, http.StatusFound)
}
