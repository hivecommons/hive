package dashboard

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/governor"
)

// The dashboard's per-repo role coverage (hivecommons/hive#28769): the
// per-repo transpose of the role-repos answer the workers act on. The
// invariant is the issue's rule — every managed repository is covered by the
// hive's running roles unless one of the repository's own settings restricts
// the hive — and the incident behind it: two repositories no producer ever
// visited, with nothing reporting the difference. The repo card must show
// which roles cover it, name the setting that restricts a role that does
// not, and keep "covered but held" distinguishable from "not covered".

// repoCoverageTestConfig is a hive managing four repositories under myorg
// with three running roles. No repo scope, no repo policy: the default every
// fresh hive ships.
func repoCoverageTestConfig() *config.Config {
	cfg := &config.Config{}
	cfg.Project.Org = "myorg"
	cfg.Project.Repos = []string{"repo1", "repo2", "repo3", "repo4"}
	cfg.Agents = map[string]config.AgentConfig{
		"scanner":  {Enabled: true},
		"quality":  {Enabled: true},
		"reviewer": {Enabled: true},
	}
	return cfg
}

func repoCoverageRows(t *testing.T, repos []FrontendRepo, repo string) []FrontendRepoRoleCoverage {
	t.Helper()
	for _, r := range repos {
		if r.Name == repo {
			return r.RoleCoverage
		}
	}
	t.Fatalf("repository %s not found in %d rows", repo, len(repos))
	return nil
}

func repoCoverageByRole(rows []FrontendRepoRoleCoverage) map[string]FrontendRepoRoleCoverage {
	out := make(map[string]FrontendRepoRoleCoverage, len(rows))
	for _, row := range rows {
		out[row.Role] = row
	}
	return out
}

// A fresh hive with N managed repositories shows all N covered by every
// running role, with no worker-side or per-role list set (#28769
// acceptance): the dashboard reads the same source the workers' role-repos
// answer serves, so the two can never disagree. A repository added to the
// hive is covered by every role on the next refresh, with no worker-side
// change.
func TestRepoRoleCoverageDefaultsToEveryRunningRole(t *testing.T) {
	cfg := repoCoverageTestConfig()
	repos := buildRepos(cfg, nil, governor.State{})
	if len(repos) != 4 {
		t.Fatalf("repos = %d, want 4", len(repos))
	}
	for _, repo := range []string{"repo1", "repo2", "repo3", "repo4"} {
		rows := repoCoverageRows(t, repos, repo)
		if len(rows) != 3 {
			t.Fatalf("%s coverage = %+v, want the three running roles", repo, rows)
		}
		// Sorted, so a card's tooltip reads the same way every refresh.
		if !(rows[0].Role == "quality" && rows[1].Role == "reviewer" && rows[2].Role == "scanner") {
			t.Errorf("%s roles = %q %q %q, want sorted", repo, rows[0].Role, rows[1].Role, rows[2].Role)
		}
		for _, row := range rows {
			if !row.Covered || row.Setting != "" {
				t.Errorf("%s %s = %+v, want covered with no setting: the default is full coverage", repo, row.Role, row)
			}
		}
	}
	// A repository added to the hive is covered by every role on the next
	// refresh (#28769 acceptance).
	cfg.Project.Repos = append(cfg.Project.Repos, "repo5")
	repos = buildRepos(cfg, nil, governor.State{})
	rows := repoCoverageRows(t, repos, "repo5")
	if len(rows) != 3 {
		t.Fatalf("repo5 coverage = %+v, want every running role covering the new repository", rows)
	}
	for _, row := range rows {
		if !row.Covered {
			t.Errorf("repo5 %s = %+v, want covered: a new repository needs no per-role setup", row.Role, row)
		}
	}
}

// The payload keys the repo card reads: the rows and the held settings must
// reach the browser as roleCoverage and coverageHeld, or the card silently
// renders no pill at all — the failure shape #28769 opened on.
func TestRepoRoleCoveragePayloadKeys(t *testing.T) {
	cfg := repoCoverageTestConfig()
	level := 6
	cfg.ACMMLevel = &level
	cfg.Project.RepoPolicies = []config.RepoPolicy{{Repo: "repo3", OpenPRs: "off"}}
	repos := buildRepos(cfg, nil, governor.State{})
	b, err := json.Marshal(repos)
	if err != nil {
		t.Fatal(err)
	}
	var all []map[string]any
	if err := json.Unmarshal(b, &all); err != nil {
		t.Fatal(err)
	}
	for _, row := range all {
		if row["name"] == "repo3" {
			rows, ok := row["roleCoverage"].([]any)
			if !ok || len(rows) != 3 {
				t.Fatalf("repo3 roleCoverage = %#v, want three rows", row["roleCoverage"])
			}
			first, ok := rows[0].(map[string]any)
			if !ok || first["role"] == "" || first["covered"] != true {
				t.Fatalf("repo3 first row = %#v, want role and covered", rows[0])
			}
			held, ok := row["coverageHeld"].([]any)
			if !ok || len(held) != 1 || held[0] != roleRepoRestrictionOpenPRsOff {
				t.Fatalf("repo3 coverageHeld = %#v, want [%q]", row["coverageHeld"], roleRepoRestrictionOpenPRsOff)
			}
			return
		}
	}
	t.Fatal("repo3 not found in payload")
}

// Turning a setting off removes exactly what that setting restricts, and the
// dashboard names the setting (#28769 acceptance). A pause removes every
// role's coverage of the repository (it holds back all agent work); the
// pull-request and auto-merge settings remove none (they hold back writes),
// so their repositories stay covered and the setting is named in coverageHeld
// instead — "covered but held", never a silent gap.
func TestRepoRoleCoverageNamesTheSettingThatRestrictsARepository(t *testing.T) {
	cfg := repoCoverageTestConfig()
	cfg.Project.PausedRepos = []config.RepoPause{{Repo: "repo2", By: "owner", Reason: "release freeze"}}
	off := false
	level := 6
	cfg.ACMMLevel = &level
	cfg.Project.RepoPolicies = []config.RepoPolicy{
		{Repo: "repo3", OpenPRs: "off"},
		{Repo: "repo4", AutoMerge: &off},
	}

	repos := buildRepos(cfg, nil, governor.State{})

	// repo1: nothing restricts it.
	for role, row := range repoCoverageByRole(repoCoverageRows(t, repos, "repo1")) {
		if !row.Covered || row.Setting != "" {
			t.Errorf("repo1 %s = %+v, want covered", role, row)
		}
	}

	// repo2: the pause removes every role's coverage, with the setting named.
	for role, row := range repoCoverageByRole(repoCoverageRows(t, repos, "repo2")) {
		if row.Covered || row.Setting != roleRepoRestrictionPaused {
			t.Errorf("repo2 %s = %+v, want not covered with setting %q", role, row, roleRepoRestrictionPaused)
		}
	}

	// repo3: open-PRs off removes no role (it holds back pull requests, not
	// the analyse-comment-file-issues work a turn is for) and is named.
	for role, row := range repoCoverageByRole(repoCoverageRows(t, repos, "repo3")) {
		if !row.Covered {
			t.Errorf("repo3 %s = %+v, want covered: open_prs off holds back writes, not coverage", role, row)
		}
	}
	if held := repoCoverageHeld(cfg, "myorg/repo3"); len(held) != 1 || held[0] != roleRepoRestrictionOpenPRsOff {
		t.Errorf("repo3 held = %v, want [%q]", held, roleRepoRestrictionOpenPRsOff)
	}
	for _, r := range repos {
		if r.Name == "repo3" && (len(r.CoverageHeld) != 1 || r.CoverageHeld[0] != roleRepoRestrictionOpenPRsOff) {
			t.Errorf("repo3 card held = %v, want [%q]", r.CoverageHeld, roleRepoRestrictionOpenPRsOff)
		}
	}

	// repo4: auto-merge off removes no role and is named.
	for role, row := range repoCoverageByRole(repoCoverageRows(t, repos, "repo4")) {
		if !row.Covered {
			t.Errorf("repo4 %s = %+v, want covered: auto_merge off holds back merges, not coverage", role, row)
		}
	}
	for _, r := range repos {
		if r.Name == "repo4" && (len(r.CoverageHeld) != 1 || r.CoverageHeld[0] != roleRepoRestrictionAutoMergeOff) {
			t.Errorf("repo4 card held = %v, want [%q]", r.CoverageHeld, roleRepoRestrictionAutoMergeOff)
		}
	}

	// The operator's free-text pause reason is owner-only (#23234): the
	// setting name is the handle the card needs, the reason never reaches
	// the payload the browser reads.
	// Only the coverage fields this feature adds are checked: the card's
	// pre-existing pauseReason field is a separate, older surface.
	type coveragePayload struct {
		RoleCoverage []FrontendRepoRoleCoverage `json:"roleCoverage"`
		CoverageHeld []string                   `json:"coverageHeld"`
	}
	for _, r := range repos {
		b, err := json.Marshal(coveragePayload{RoleCoverage: r.RoleCoverage, CoverageHeld: r.CoverageHeld})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "release freeze") {
			t.Errorf("%s coverage payload leaks the owner-only pause reason", r.Name)
		}
	}
}

// A repository may carry more than one restricting setting at once: the
// pause still removes coverage and the write holds are still named, so the
// card reads "paused" and "writes held" rather than one collapsed reason.
func TestRepoRoleCoverageCombinesRestrictionsOnOneRepository(t *testing.T) {
	cfg := repoCoverageTestConfig()
	cfg.Project.PausedRepos = []config.RepoPause{{Repo: "repo1"}}
	cfg.Project.RepoPolicies = []config.RepoPolicy{{Repo: "repo1", OpenPRs: "workflow_only"}}

	repos := buildRepos(cfg, nil, governor.State{})
	rows := repoCoverageRows(t, repos, "repo1")
	if len(rows) != 3 {
		t.Fatalf("repo1 coverage = %+v, want the three running roles", rows)
	}
	for _, row := range rows {
		if row.Covered || row.Setting != roleRepoRestrictionPaused {
			t.Errorf("repo1 %s = %+v, want not covered with setting %q", row.Role, row, roleRepoRestrictionPaused)
		}
	}
	for _, r := range repos {
		if r.Name == "repo1" {
			if len(r.CoverageHeld) != 1 || r.CoverageHeld[0] != roleRepoRestrictionOpenPRsWorkflowOnly {
				t.Errorf("repo1 held = %v, want [%q]", r.CoverageHeld, roleRepoRestrictionOpenPRsWorkflowOnly)
			}
			if !r.Paused {
				t.Error("repo1 card not marked paused")
			}
		}
	}
}

// The role's own scope still narrows its coverage the way it narrows the
// role-repos answer (#6204): a repo-scoped role covers only its scope, and
// the per-repo view names the scope as the reason — a hive-side scoping
// choice, not a repository restriction, so it must not read as one.
func TestRepoRoleCoverageKeepsTheRoleOwnScope(t *testing.T) {
	cfg := repoCoverageTestConfig()
	quality := cfg.Agents["quality"]
	quality.Repos = []string{"repo2", "repo4"}
	cfg.Agents["quality"] = quality

	repos := buildRepos(cfg, nil, governor.State{})
	byRole := repoCoverageByRole(repoCoverageRows(t, repos, "repo1"))
	if row := byRole["quality"]; row.Covered || row.Setting != repoCoverageSettingScope {
		t.Errorf("repo1 quality = %+v, want not covered with setting %q", row, repoCoverageSettingScope)
	}
	if row := byRole["scanner"]; !row.Covered {
		t.Errorf("repo1 scanner = %+v, want covered: an unscoped role covers every managed repository", row)
	}
	byRole = repoCoverageByRole(repoCoverageRows(t, repos, "repo2"))
	if row := byRole["quality"]; !row.Covered {
		t.Errorf("repo2 quality = %+v, want covered: the role's own scope includes it", row)
	}
}

// A role the operator disabled or paused hive-side runs no turns anywhere,
// so it is not a per-repository question: it must appear as neither covering
// nor missing — showing a disabled role "not covering" a repository would
// cry wolf on every card, and showing it covering one would claim visits
// that never happen.
func TestRepoRoleCoverageSkipsRolesThatCannotRun(t *testing.T) {
	cfg := repoCoverageTestConfig()
	cfg.Agents["disabled-role"] = config.AgentConfig{Enabled: false}
	cfg.Agents["paused-role"] = config.AgentConfig{Enabled: true, Paused: true}

	repos := buildRepos(cfg, nil, governor.State{})
	rows := repoCoverageRows(t, repos, "repo1")
	if len(rows) != 3 {
		t.Fatalf("repo1 coverage = %+v, want only the three running roles", rows)
	}
	for _, row := range rows {
		if row.Role == "disabled-role" || row.Role == "paused-role" {
			t.Errorf("repo1 carries a role that cannot run: %+v", row)
		}
	}
}
