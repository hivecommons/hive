package dashboard

import (
	"net/http"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// Managed-repository coverage for a worker role (hivecommons/hive#28769).
//
// A producer turn's repository list used to be a worker-side setting kept by
// hand (HIVE_PRODUCER_REPOS in the CronJob's ConfigMap), and on one hive it
// held 14 repositories while the hive managed 16: two repositories got no
// producer passes at all — no security sweep, no quality, operations, guide
// or telemetry findings — and nothing reported the difference. The rule from
// the owner is the opposite default: every repository a hive manages is
// covered by its producers, drainers and checkers, and the only exception is
// a setting that restricts the hive on that repository.
//
// GET /api/contribute/role-repos?role=<role> is the hive's own answer to "how
// many repositories does this role cover": the repositories the hive manages
// for the role (the role's own scope when it has one, project.repos
// otherwise), org-qualified and in project.repos order, minus every
// repository a repository setting restricts — with each restricted
// repository named together with the setting that restricts it, so a caller
// can tell "not covered" from "covered but held". bin/producer-entrypoint.sh
// and the lane worker's produce adapter substitute this list into the
// producer prompt template's @@REPOS@@/@@REPO_OF_RUN@@ placeholders and
// rotate over it, falling back to the worker-side list only while the hive
// cannot be reached. The in-pod agents of the same role see the same source:
// their $HIVE_REPOS is ActiveReposFor, the same config this reads.
//
// Like producer-allowed it is a status read answered by the same
// server-verified identity and Clanker grant gate: 200 with a refusal rather
// than a 403, and nothing about the hive's repositories to a caller the hive
// would not let run the role. It starts no turn and records nothing.
const (
	// roleRepoRestrictionPaused names an operator pause (project.paused_repos)
	// or a hive-recorded archived-repo pause: no agent work at all.
	roleRepoRestrictionPaused = "paused"
	// roleRepoRestrictionOpenPRsOff names repo_policies open_prs "off" (or
	// project.open_prs: false): no pull requests.
	roleRepoRestrictionOpenPRsOff = "open_prs:off"
	// roleRepoRestrictionOpenPRsWorkflowOnly names repo_policies open_prs
	// "workflow_only": only workflow hand-off pull requests.
	roleRepoRestrictionOpenPRsWorkflowOnly = "open_prs:workflow_only"
	// roleRepoRestrictionAutoMergeOff names repo_policies auto_merge: false
	// switched off by the owner at L6 or above.
	roleRepoRestrictionAutoMergeOff = "auto_merge:off"
)

// roleRepoRestriction is one managed repository a setting restricts, with the
// setting's machine-readable name. The operator's free-text pause reason is
// deliberately absent: like Drain mode's reason (#23234) it is owner-only,
// and the setting name is the handle a caller or the dashboard needs.
type roleRepoRestriction struct {
	Repo    string `json:"repo"`
	Setting string `json:"setting"`
}

// roleReposResponse is GET /api/contribute/role-repos.
type roleReposResponse struct {
	Role string `json:"role"`
	// Repos is every managed repository the role covers, org-qualified and
	// comma-joinable, in project.repos order. Empty is a real answer: the
	// hive manages nothing for this role, or a setting restricts every one.
	Repos []string `json:"repos"`
	// Restricted names each managed repository a setting restricts, with the
	// setting, so "not in repos" is distinguishable from "held".
	Restricted []roleRepoRestriction `json:"restricted,omitempty"`
	// GitHubUsername is the verified caller the answer was computed for.
	GitHubUsername string `json:"github_username,omitempty"`
	// Refusal/Reason are set when the caller may not ask at all.
	Refusal string `json:"refusal,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// repoRestrictionsFor lists the settings that restrict the hive on one
// managed repository. A repository with no entry is covered. The order is
// stable (pause, pull requests, auto-merge) so a caller's log reads the same
// way every turn.
func repoRestrictionsFor(cfg *config.Config, repo string) []string {
	var out []string
	if cfg.IsRepoPaused(repo) {
		out = append(out, roleRepoRestrictionPaused)
	}
	switch cfg.RepoOpenPRsMode(repo) {
	case config.RepoOpenPRsOff:
		out = append(out, roleRepoRestrictionOpenPRsOff)
	case config.RepoOpenPRsWorkflowOnly:
		out = append(out, roleRepoRestrictionOpenPRsWorkflowOnly)
	}
	if cfg.RepoAutoMergeSwitchedOff(repo) {
		out = append(out, roleRepoRestrictionAutoMergeOff)
	}
	return out
}

// handleContributeRoleRepos serves GET /api/contribute/role-repos?role=<role>.
func (s *Server) handleContributeRoleRepos(w http.ResponseWriter, r *http.Request) {
	rawRole := normalizeAgentRole(r.URL.Query().Get("role"))
	role := rawRole
	if role != "" {
		role = s.sanitizeClankerRole(rawRole)
	}
	resp := roleReposResponse{Role: role, Repos: []string{}}
	username := s.resolveVerifiedContributorIdentity(r)
	if username == "" {
		resp.Refusal = "identity_unknown"
		resp.Reason = "caller identity unknown: sign in or present a GitHub token; refusing"
		jsonResponse(w, resp)
		return
	}
	resp.GitHubUsername = username
	if role == "" || role != rawRole {
		resp.Refusal = taskUnavailableRoleNotPermitted
		resp.Reason = "unknown agent role: refusing"
		jsonResponse(w, resp)
		return
	}
	if allowed, reason, _ := s.localClankerGate(username, role); !allowed {
		resp.Refusal = taskUnavailableRoleNotPermitted
		resp.Reason = reason
		jsonResponse(w, resp)
		return
	}
	cfg := s.laneConfig()
	if cfg == nil {
		resp.Refusal = "config_unavailable"
		resp.Reason = "the hive's configuration is not loaded; refusing"
		jsonResponse(w, resp)
		return
	}
	// ReposForAgent is the same scoping the in-pod kick uses: project.repos
	// for an unscoped role, the role's own scope when it has one. A repo the
	// operator paused is skipped (and named) exactly as ActiveReposFor skips
	// it for the in-pod agent of the same role.
	for _, repo := range cfg.ReposForAgent(role) {
		full := config.QualifyRepo(cfg.Project.Org, repo)
		if strings.TrimSpace(full) == "" {
			continue
		}
		restrictions := repoRestrictionsFor(cfg, full)
		if len(restrictions) == 0 {
			resp.Repos = append(resp.Repos, full)
			continue
		}
		resp.Restricted = append(resp.Restricted, roleRepoRestriction{
			Repo:    full,
			Setting: strings.Join(restrictions, ","),
		})
	}
	jsonResponse(w, resp)
}
