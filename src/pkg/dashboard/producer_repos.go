package dashboard

import (
	"net/http"
	"sort"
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
// repository a pause holds back entirely — while each repository a
// write-restricting setting holds (pull requests off or workflow-only,
// auto-merge off) stays covered and is named together with the setting that
// restricts it, so a caller can tell "not covered" from "covered but held".
// bin/producer-entrypoint.sh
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

	// repoCoverageSettingScope names the dashboard-only reason a role does
	// not cover a repository that no repository setting restricts: the role's
	// own declared repo scope (#6204) excludes it. It is a hive-side scoping
	// choice, not a repository restriction, which is why the role-repos
	// answer does not name it — a caller asks for its own role — while the
	// per-repo view must explain every role's row.
	repoCoverageSettingScope = "scope"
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
	// comma-joinable, in project.repos order: everything the hive manages
	// for the role minus the repositories a pause holds back entirely.
	// Empty is a real answer: the hive manages nothing for this role, or
	// every managed repository is paused.
	Repos []string `json:"repos"`
	// Restricted names each managed repository a setting restricts, with the
	// setting. A repository absent from Repos (a pause) is not covered; one
	// that appears in both is covered with its writes held back (pull
	// requests off or workflow-only, auto-merge off), which is why the
	// setting is named.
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
	// it for the in-pod agent of the same role. A pause is the only setting
	// that does that, because it is the only one that holds back all agent
	// work: the others hold back writes. open_prs off or workflow_only — per
	// repo, or project.open_prs: false hive-wide, which resolves every repo
	// to off — expressly allows the analyse-comment-file-issues work a
	// producer turn is for, and auto_merge:off still allows pull requests;
	// dropping such a repo from the answer would end its producer coverage
	// entirely (an authoritative empty answer runs no turn at all), which is
	// the #28769 incident this route exists to prevent. The repo stays
	// covered and the restriction is still named, so a caller knows which
	// writes are held.
	for _, repo := range cfg.ReposForAgent(role) {
		full := config.QualifyRepo(cfg.Project.Org, repo)
		if strings.TrimSpace(full) == "" {
			continue
		}
		restrictions := repoRestrictionsFor(cfg, full)
		if len(restrictions) > 0 {
			resp.Restricted = append(resp.Restricted, roleRepoRestriction{
				Repo:    full,
				Setting: strings.Join(restrictions, ","),
			})
		}
		if !cfg.IsRepoPaused(full) {
			resp.Repos = append(resp.Repos, full)
		}
	}
	jsonResponse(w, resp)
}

// FrontendRepoRoleCoverage is one hive agent role's coverage of one managed
// repository on the dashboard (#28769): the per-repo transpose of the
// role-repos answer the workers act on, so the operator sees the same
// coverage a worker's turn gets.
type FrontendRepoRoleCoverage struct {
	Role string `json:"role"`
	// Covered is true when the hive hands the role work on the repository:
	// the role's scope includes it and no pause holds the repository back.
	Covered bool `json:"covered"`
	// Setting names the restriction when Covered is false: "paused" — the
	// one repository setting that holds back all agent work — or "scope" —
	// the role's own declared repo scope excludes the repository. The
	// operator's free-text pause reason is owner-only (#23234) and never
	// reaches the payload.
	Setting string `json:"setting,omitempty"`
}

// repoCoverageRoles lists the hive's running agent roles, sorted by name: the
// roles whose coverage of a managed repository the dashboard reports. A role
// the operator disabled or paused hive-side runs no turns anywhere, so it is
// not a per-repository question (the Agents section carries its state), and a
// role that cannot run must not be shown covering repositories it would never
// visit — the dishonesty #28769 opened on, seen from the other side.
func repoCoverageRoles(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	out := make([]string, 0, len(cfg.Agents))
	for name, agent := range cfg.Agents {
		if !agent.Enabled || agent.Paused {
			continue
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// buildRepoRoleCoverage is the per-repository transpose of the role-repos
// answer (#28769): for each running role, whether it covers repoName, and the
// setting that restricts it when it does not. A repository is covered by a
// role when the hive hands the role work on it — ReposForAgent, the same
// scoping the in-pod kick and the role-repos answer read — and no pause holds
// the repository back entirely. Only a pause removes coverage; the
// write-restricting settings hold writes back and are named separately by
// repoCoverageHeld, so "covered but held" stays distinguishable from "not
// covered" on the dashboard exactly as it is in the worker's answer.
func buildRepoRoleCoverage(cfg *config.Config, roles []string, repoName string) []FrontendRepoRoleCoverage {
	if cfg == nil || len(roles) == 0 {
		return nil
	}
	paused := cfg.IsRepoPaused(repoName)
	rows := make([]FrontendRepoRoleCoverage, 0, len(roles))
	for _, role := range roles {
		row := FrontendRepoRoleCoverage{Role: role}
		inScope := false
		for _, r := range cfg.ReposForAgent(role) {
			if r == repoName {
				inScope = true
				break
			}
		}
		switch {
		case paused:
			row.Setting = roleRepoRestrictionPaused
		case !inScope:
			row.Setting = repoCoverageSettingScope
		default:
			row.Covered = true
		}
		rows = append(rows, row)
	}
	return rows
}

// repoCoverageHeld names the write-restricting settings in force on one
// managed repository, in the role-repos vocabulary: the repository stays
// covered by its roles while these hold its writes back, and the dashboard
// names the setting rather than letting a held repository read as a gap.
func repoCoverageHeld(cfg *config.Config, full string) []string {
	var out []string
	for _, setting := range repoRestrictionsFor(cfg, full) {
		if setting != roleRepoRestrictionPaused {
			out = append(out, setting)
		}
	}
	return out
}
