package dashboard

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// GET /api/contribute/role-repos (hivecommons/hive#28769). The invariant: a
// worker role's repository list is the hive's own managed repositories, never
// a worker-side hand-kept list, and a repository leaves it only when one of
// its settings restricts the hive — with the setting named so "not covered"
// is distinguishable from "covered but held".

// roleReposServer is a hive managing four repositories under myorg, with the
// quality role allowed as a Clanker agent and granted to alice. No repo
// scope, no repo policy: the default every fresh hive ships.
func roleReposServer(t *testing.T) *Server {
	t.Helper()
	s := roleWorkTestServer(t)
	cfg := s.deps.Config
	cfg.Project.Org = "myorg"
	cfg.Project.Repos = []string{"repo1", "repo2", "repo3", "repo4"}
	cfg.Agents["quality"] = config.AgentConfig{Role: "quality", Enabled: true}
	cfg.Hub.ClankerAgentRoles = append(cfg.Hub.ClankerAgentRoles, "quality")
	cfg.Hub.ClankerAgentGrants = append(cfg.Hub.ClankerAgentGrants,
		config.ClankerAgentGrant{Login: "alice", Role: "quality"})
	return s
}

func roleReposGet(t *testing.T, s *Server, query, user string) roleReposResponse {
	t.Helper()
	rec := roleWorkGet(t, s, "/api/contribute/role-repos?"+query, user)
	if rec.Code != http.StatusOK {
		t.Fatalf("role-repos %s: status %d, want 200 so the caller reads the refusal: %s", query, rec.Code, rec.Body.String())
	}
	var out roleReposResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return out
}

func joinRepos(repos []string) string { return strings.Join(repos, ",") }

// A fresh hive with N managed repositories must answer all N for every role
// with no worker-side or per-role list set (#28769 acceptance): the incident
// behind the issue was a hand-kept list of 14 on a hive managing 16.
func TestRoleReposServesEveryManagedRepositoryByDefault(t *testing.T) {
	s := roleReposServer(t)
	got := roleReposGet(t, s, "role=quality", "alice")
	if got.Refusal != "" || got.Reason != "" || len(got.Restricted) != 0 {
		t.Fatalf("answer = %+v, want no refusal and no restrictions", got)
	}
	want := "myorg/repo1,myorg/repo2,myorg/repo3,myorg/repo4"
	if joinRepos(got.Repos) != want {
		t.Fatalf("repos = %q, want %q (every managed repository, org-qualified, in project.repos order)", joinRepos(got.Repos), want)
	}
	if got.GitHubUsername != "alice" || got.Role != "quality" {
		t.Fatalf("answer = %+v, want the caller's login and the asked role", got)
	}
	// A repository added to the hive is offered on the very next ask, with
	// no worker-side change (#28769 acceptance).
	s.deps.Config.Project.Repos = append(s.deps.Config.Project.Repos, "repo5")
	got = roleReposGet(t, s, "role=quality", "alice")
	if joinRepos(got.Repos) != want+",myorg/repo5" {
		t.Fatalf("repos after adding one = %q, want repo5 offered too", joinRepos(got.Repos))
	}
}

// A repository setting restricts the hive: each restricted repository is
// absent from repos and present in restricted with the setting that holds it,
// and only those repositories move (#28769 acceptance: turning a setting off
// removes exactly what it restricts, and the setting is named).
func TestRoleReposNamesTheSettingThatRestrictsARepository(t *testing.T) {
	s := roleReposServer(t)
	cfg := s.deps.Config
	cfg.Project.PausedRepos = []config.RepoPause{{Repo: "repo2", By: "owner", Reason: "release freeze"}}
	off := false
	level := 6
	cfg.ACMMLevel = &level
	cfg.Project.RepoPolicies = []config.RepoPolicy{
		{Repo: "repo3", OpenPRs: "off"},
		{Repo: "repo4", AutoMerge: &off},
	}

	got := roleReposGet(t, s, "role=quality", "alice")
	if joinRepos(got.Repos) != "myorg/repo1" {
		t.Fatalf("repos = %q, want only myorg/repo1: the other three are restricted", joinRepos(got.Repos))
	}
	if len(got.Restricted) != 3 {
		t.Fatalf("restricted = %+v, want the three restricted repositories", got.Restricted)
	}
	byRepo := map[string]string{}
	for _, r := range got.Restricted {
		byRepo[r.Repo] = r.Setting
	}
	if byRepo["myorg/repo2"] != roleRepoRestrictionPaused {
		t.Errorf("repo2 setting = %q, want %q", byRepo["myorg/repo2"], roleRepoRestrictionPaused)
	}
	if byRepo["myorg/repo3"] != roleRepoRestrictionOpenPRsOff {
		t.Errorf("repo3 setting = %q, want %q", byRepo["myorg/repo3"], roleRepoRestrictionOpenPRsOff)
	}
	if byRepo["myorg/repo4"] != roleRepoRestrictionAutoMergeOff {
		t.Errorf("repo4 setting = %q, want %q", byRepo["myorg/repo4"], roleRepoRestrictionAutoMergeOff)
	}
	// The operator's free-text pause reason is owner-only (#23234): the
	// setting name is the handle, the reason never reaches the worker.
	rec := roleWorkGet(t, s, "/api/contribute/role-repos?role=quality", "alice")
	if strings.Contains(rec.Body.String(), "release freeze") {
		t.Errorf("answer leaks the owner-only pause reason: %s", rec.Body.String())
	}
}

// A workflow-only open-PRs mode is a restriction too ("opening change
// requests off or restricted"), and a repository may carry more than one
// restricting setting at once.
func TestRoleReposCombinesRestrictionsOnOneRepository(t *testing.T) {
	s := roleReposServer(t)
	cfg := s.deps.Config
	cfg.Project.RepoPolicies = []config.RepoPolicy{{Repo: "repo1", OpenPRs: "workflow_only"}}
	cfg.Project.PausedRepos = []config.RepoPause{{Repo: "repo1"}}

	got := roleReposGet(t, s, "role=quality", "alice")
	if joinRepos(got.Repos) != "myorg/repo2,myorg/repo3,myorg/repo4" {
		t.Fatalf("repos = %q, want repo1 held out", joinRepos(got.Repos))
	}
	if len(got.Restricted) != 1 || got.Restricted[0].Repo != "myorg/repo1" {
		t.Fatalf("restricted = %+v, want only repo1", got.Restricted)
	}
	want := roleRepoRestrictionPaused + "," + roleRepoRestrictionOpenPRsWorkflowOnly
	if got.Restricted[0].Setting != want {
		t.Fatalf("repo1 setting = %q, want %q", got.Restricted[0].Setting, want)
	}
}

// The role's own scope still narrows the answer the way it narrows the
// in-pod kick (#6204): a repo-scoped agent is handed its scope, not the
// whole hive. The scope is a hive-side setting, not a worker-side list.
func TestRoleReposKeepsTheRoleOwnScope(t *testing.T) {
	s := roleReposServer(t)
	quality := s.deps.Config.Agents["quality"]
	quality.Repos = []string{"repo2", "repo4"}
	s.deps.Config.Agents["quality"] = quality

	got := roleReposGet(t, s, "role=quality", "alice")
	if joinRepos(got.Repos) != "myorg/repo2,myorg/repo4" {
		t.Fatalf("repos = %q, want the role's own scope", joinRepos(got.Repos))
	}
	if len(got.Restricted) != 0 {
		t.Fatalf("restricted = %+v, want none: the scoped-out repos are not restrictions", got.Restricted)
	}
}

// The same gate as producer-allowed: an unknown identity and an ungranted
// caller learn nothing about the hive's repositories.
func TestRoleReposKeepsTheIdentityAndGrantGate(t *testing.T) {
	s := roleReposServer(t)

	anon := roleReposGet(t, s, "role=quality", "")
	if anon.Refusal != "identity_unknown" || len(anon.Repos) != 0 || anon.Restricted != nil {
		t.Fatalf("anonymous caller = %+v, want identity_unknown and no repositories", anon)
	}
	writeContributorProfileForTest(t, &ContributorProfile{GitHubUsername: "mallory", ContributorID: "c-mallory", TrustTier: "trusted"})
	ungranted := roleReposGet(t, s, "role=quality", "mallory")
	if ungranted.Refusal != taskUnavailableRoleNotPermitted || len(ungranted.Repos) != 0 {
		t.Fatalf("ungranted caller = %+v, want the grant refusal and no repositories", ungranted)
	}
	junk := roleReposGet(t, s, "role=no-such-role", "alice")
	if junk.Refusal != taskUnavailableRoleNotPermitted {
		t.Fatalf("unknown role = %+v, want refused", junk)
	}
	if empty := roleReposGet(t, s, "", "alice"); empty.Refusal != taskUnavailableRoleNotPermitted {
		t.Fatalf("no role = %+v, want refused", empty)
	}
}
