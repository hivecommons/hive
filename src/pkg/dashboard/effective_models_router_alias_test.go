package dashboard

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

const confirmedAliasForTest = "rits/zai-org/glm-5-3"

func confirmedAliasServer(aliases map[string]string) *Server {
	cfg := &config.Config{}
	cfg.Dashboard.EffectiveModels.RouterAliases = aliases
	return &Server{deps: &Dependencies{Config: cfg}}
}

// An owner who knows which model a router alias serves can say so, and the
// runs already recorded under that alias then count for that model.
func TestConfirmedRouterAliasCountsUnderItsModel(t *testing.T) {
	t.Setenv("HIVE_CONTRIBUTORS_DIR", t.TempDir())
	s := confirmedAliasServer(map[string]string{confirmedAliasForTest: "glm-5.3"})
	for _, tc := range []struct{ name, model, source, resolved, want string }{
		{"confirmed alias", confirmedAliasForTest, modelSourceRouterAlias, "", "glm-5.3"},
		{"confirmed alias, other letter case", "RITS/zai-org/GLM-5-3", modelSourceRouterAlias, "", "glm-5.3"},
		{"a recorded model wins", confirmedAliasForTest, modelSourceRouterAlias, "zai/glm-5.3-turbo", "zai/glm-5.3-turbo"},
		{"an alias nobody confirmed", "team/other", modelSourceRouterAlias, "", modelStatsUnresolvedAlias},
		{"an unknown source is not an alias", confirmedAliasForTest, modelSourceUnknown, "", modelStatsUnknownSource},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rc := RunConfig{Version: 1, Backend: "litellm", ExecutorModel: tc.model, ExecutorEffort: "high"}.finalize()
			runs := []TaskRunRecord{{
				TS: "2026-12-20T12:00:00Z", Backend: "litellm", Model: tc.model, Effort: "high", ModelSource: tc.source,
				ResolvedModel: tc.resolved, ResolvedModelStatus: "http_403", DurationS: 60, PRVerified: true,
				PRURL: "https://github.com/org/repo/pull/1", RunConfig: &rc,
			}}
			prs := []ghpkg.PullRequest{{Repo: "org/repo", Number: 1, HiveAttributed: true, HiveModel: tc.model, HiveBackend: "litellm"}}
			gotPRs, gotRuns := s.modelStatsEfforts(prs, runs)
			if gotRuns[0].Model != tc.want || gotPRs[0].HiveModel != tc.want {
				t.Fatalf("run counts under %q and its PR under %q, want %q", gotRuns[0].Model, gotPRs[0].HiveModel, tc.want)
			}
			if got := gotRuns[0].EffectiveRunConfig().ExecutorModel; got != tc.want {
				t.Fatalf("run configuration counts under %q, want %q", got, tc.want)
			}
			if runs[0].Model != tc.model || runs[0].ResolvedModel != tc.resolved || prs[0].HiveModel != tc.model {
				t.Fatal("the stored records must not be rewritten")
			}
		})
	}
}

// A PR whose run has already left the log is matched by its own trailer. A PR
// opened outside the queue carries no trailer and stays unresolved.
func TestConfirmedRouterAliasCoversPRsWithoutARun(t *testing.T) {
	t.Setenv("HIVE_CONTRIBUTORS_DIR", t.TempDir())
	if err := saveContributorProfile(&ContributorProfile{
		GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted",
		CLIBackend: "litellm", Model: confirmedAliasForTest, ModelSource: modelSourceRouterAlias,
	}); err != nil {
		t.Fatal(err)
	}
	prs := []ghpkg.PullRequest{
		{Repo: "org/repo", Number: 1, Author: "alice", HiveAttributed: true, HiveModel: confirmedAliasForTest, HiveBackend: "litellm"},
		{Repo: "org/repo", Number: 2, Author: "alice", OutsideQueue: true},
	}
	got, _ := confirmedAliasServer(map[string]string{confirmedAliasForTest: "glm-5.3"}).modelStatsEfforts(prs, nil)
	if got[0].HiveModel != "glm-5.3" {
		t.Fatalf("PR without a run counts under %q, want %q", got[0].HiveModel, "glm-5.3")
	}
	if got[1].HiveModel != modelStatsUnresolvedAlias {
		t.Fatalf("outside-the-queue PR counts under %q, want %q", got[1].HiveModel, modelStatsUnresolvedAlias)
	}
}

// A PR whose run has left the log is matched by its own trailer even when no
// saved profile names the alias any more: the author may have none, or may
// have moved on to another model. The owner's confirmation still applies, and
// a run that is still in the log keeps the model it recorded.
func TestConfirmedRouterAliasCoversPRsWithoutAProfile(t *testing.T) {
	t.Setenv("HIVE_CONTRIBUTORS_DIR", t.TempDir())
	if err := saveContributorProfile(&ContributorProfile{
		GitHubUsername: "bob", ContributorID: "c-bob", TrustTier: "trusted",
		CLIBackend: "litellm", Model: "glm-5.3", ModelSource: modelSourceObserved,
	}); err != nil {
		t.Fatal(err)
	}
	prs := []ghpkg.PullRequest{
		{Repo: "org/repo", Number: 1, Author: "alice", HiveAttributed: true, HiveModel: confirmedAliasForTest, HiveBackend: "litellm"},
		{Repo: "org/repo", Number: 2, Author: "bob", HiveAttributed: true, HiveModel: confirmedAliasForTest, HiveBackend: "litellm"},
	}
	got, _ := confirmedAliasServer(map[string]string{confirmedAliasForTest: "glm-5.3"}).modelStatsEfforts(prs, nil)
	for i, tc := range []struct{ name, want string }{
		{"PR with no profile", "glm-5.3"},
		{"PR whose author moved on to another model", "glm-5.3"},
	} {
		if got[i].HiveModel != tc.want {
			t.Fatalf("%s counts under %q, want %q", tc.name, got[i].HiveModel, tc.want)
		}
	}
}

func TestRouterAliasSettingSavesAndValidates(t *testing.T) {
	put := func(next *config.DashboardConfig, body string) error {
		t.Helper()
		var p dashboardEffectiveModelsPayload
		if err := json.Unmarshal([]byte(body), &p); err != nil {
			t.Fatal(err)
		}
		return applyDashboardEffectiveModelsSettings(next, &p)
	}
	var next config.DashboardConfig
	if err := put(&next, `{"router_aliases":{" team/glm ":" glm-5.3 "}}`); err != nil {
		t.Fatal(err)
	}
	if got := next.EffectiveModels.RouterAliases; len(got) != 1 || got["team/glm"] != "glm-5.3" {
		t.Fatalf("saved aliases = %v, want team/glm to be glm-5.3", got)
	}
	shown, err := json.Marshal(dashboardEffectiveModelsSaved(next.EffectiveModels))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(shown), `"router_aliases":{"team/glm":"glm-5.3"}`) {
		t.Fatalf("settings response = %s, want the saved alias", shown)
	}
	if err := put(&next, `{"min_runs":3}`); err != nil || len(next.EffectiveModels.RouterAliases) != 1 {
		t.Fatalf("a save without router_aliases changed them: %v, %v", next.EffectiveModels.RouterAliases, err)
	}
	for _, bad := range []string{
		`{"router_aliases":{"team/glm":""}}`,
		`{"router_aliases":{"":"glm-5.3"}}`,
		`{"router_aliases":{"team/glm":"glm 5.3"}}`,
		`{"router_aliases":{"team/glm":"unknown"}}`,
		`{"router_aliases":{"team/glm":"glm-5.3","TEAM/glm":"claude-opus-5.5"}}`,
	} {
		if err := put(&next, bad); err == nil {
			t.Errorf("%s was accepted, want an error", bad)
		}
	}
	if err := put(&next, `{"router_aliases":{}}`); err != nil || len(next.EffectiveModels.RouterAliases) != 0 {
		t.Fatalf("an empty map must clear the aliases: %v, %v", next.EffectiveModels.RouterAliases, err)
	}
}

func TestRouterAliasSettingIsOnTheSettingsPage(t *testing.T) {
	page, err := os.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"function markDashboardRouterAliases(value)",
		`data-change-action="markDashboardRouterAliases"`,
		"yamlHint('dashboard.effective_models.router_aliases')",
	} {
		if !strings.Contains(string(page), want) {
			t.Errorf("static/index.html does not contain %q", want)
		}
	}
}
