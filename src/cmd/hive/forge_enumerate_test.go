package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/forgesweep"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/governor"
	"github.com/hivecommons/hive/pkg/issueclaim"
)

const (
	forgejoTestTokenEnv = "HIVE_TEST_FORGEJO_ENUM_TOKEN"
	forgejoTestToken    = "fj-enum-token"
)

// fakeForgejoIssuesJSON is a Forgejo /issues page: one plain issue, one held,
// one exempt, one gated by the issue filter, and a PR stub the adapter drops.
const fakeForgejoIssuesJSON = `[
	{"number": 1, "title": "Fix the widget", "body": "it breaks", "state": "open",
	 "labels": [{"name": "kind/bug"}, {"name": "hive-ok"}],
	 "html_url": "https://fj.example/acme/widgets/issues/1",
	 "created_at": "2026-11-01T12:00:00Z", "updated_at": "2026-11-02T12:00:00Z",
	 "user": {"login": "alice"}, "assignees": [{"login": "bob"}]},
	{"number": 2, "title": "Parked", "state": "open",
	 "labels": [{"name": "hold"}, {"name": "hive-ok"}],
	 "html_url": "https://fj.example/acme/widgets/issues/2",
	 "created_at": "2026-11-01T12:00:00Z", "user": {"login": "alice"}},
	{"number": 3, "title": "Not for agents", "state": "open",
	 "labels": [{"name": "do-not-touch"}, {"name": "hive-ok"}],
	 "created_at": "2026-11-01T12:00:00Z", "user": {"login": "alice"}},
	{"number": 4, "title": "No admit label", "state": "open", "labels": [],
	 "created_at": "2026-11-01T12:00:00Z", "user": {"login": "alice"}},
	{"number": 5, "title": "A PR stub", "state": "open", "labels": [],
	 "user": {"login": "alice"}, "pull_request": {"merged": false}}
]`

// fakeForgejoPullsJSON is a Forgejo /pulls page: one open PR, one draft and
// one held PR.
const fakeForgejoPullsJSON = `[
	{"number": 10, "title": "fix: the widget", "state": "open", "labels": [],
	 "html_url": "https://fj.example/acme/widgets/pulls/10",
	 "created_at": "2026-11-03T12:00:00Z", "draft": false, "user": {"login": "carol"},
	 "head": {"ref": "fix-widget", "sha": "abc123"}, "base": {"ref": "main", "sha": "def456"}},
	{"number": 11, "title": "wip", "state": "open", "labels": [],
	 "created_at": "2026-11-03T12:00:00Z", "draft": true, "user": {"login": "carol"},
	 "head": {"ref": "wip"}, "base": {"ref": "main"}},
	{"number": 12, "title": "held change", "state": "open", "labels": [{"name": "hold"}],
	 "created_at": "2026-11-03T12:00:00Z", "draft": false, "user": {"login": "dave"},
	 "head": {"ref": "held", "sha": "999"}, "base": {"ref": "main"}}
]`

// fakeForgejo serves the two list endpoints for acme/widgets and records the
// Authorization header and paths it saw.
type fakeForgejo struct {
	mu    sync.Mutex
	auths []string
	paths []string
	fail  bool
}

func (f *fakeForgejo) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.auths = append(f.auths, r.Header.Get("Authorization"))
		f.paths = append(f.paths, r.URL.Path)
		f.mu.Unlock()
		if f.fail {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"boom"}`))
			return
		}
		if r.Method != http.MethodGet {
			t.Errorf("unexpected %s %s: enumeration must only read", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		// Page 2 and later are empty so the adapter stops paginating.
		if p := r.URL.Query().Get("page"); p != "" && p != "1" {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		switch r.URL.Path {
		case "/api/v1/repos/acme/widgets/issues":
			_, _ = w.Write([]byte(fakeForgejoIssuesJSON))
		case "/api/v1/repos/acme/widgets/pulls":
			_, _ = w.Write([]byte(fakeForgejoPullsJSON))
		case "/api/v1/repos/acme/widgets/pulls/10":
			_, _ = w.Write([]byte(`{"number": 10, "state": "open", "mergeable": true,
				"head": {"ref": "fix-widget", "sha": "abc123"}, "base": {"ref": "main"}}`))
		case "/api/v1/repos/acme/widgets/pulls/12":
			_, _ = w.Write([]byte(`{"number": 12, "state": "open", "mergeable": false,
				"head": {"ref": "held", "sha": "999"}, "base": {"ref": "main"}}`))
		case "/api/v1/repos/acme/widgets/commits/abc123/status":
			_, _ = w.Write([]byte(`{"state": "failure", "statuses": [
				{"context": "ci/build", "status": "success"},
				{"context": "ci/test", "status": "failure"}]}`))
		case "/api/v1/repos/acme/widgets/commits/999/status":
			_, _ = w.Write([]byte(`{"state": "success", "statuses": [{"context": "ci/build", "status": "success"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"not found"}`))
		}
	}
}

func forgejoOnlyConfig(url string) *config.Config {
	cfg := &config.Config{}
	cfg.HiveID = "test-hive"
	cfg.Project.Org = "acme"
	cfg.Project.Forge = config.ForgeForgejo
	cfg.Project.Repos = []string{"widgets"}
	cfg.Forgejo.URL = url
	cfg.Forgejo.TokenEnv = forgejoTestTokenEnv
	cfg.Governor.Labels.Exempt = []string{"do-not-touch"}
	cfg.Project.IssueFilter.RequireLabels = []string{"hive-ok"}
	return cfg
}

func TestEnumerateForgeActionableAgainstFakeForgejo(t *testing.T) {
	t.Setenv(forgejoTestTokenEnv, forgejoTestToken)
	fake := &fakeForgejo{}
	srv := httptest.NewServer(fake.handler(t))
	defer srv.Close()
	cfg := forgejoOnlyConfig(srv.URL)

	got, err := enumerateActionableForCycle(context.Background(), cfg, nil, discardLogger())
	if err != nil {
		t.Fatalf("enumerate: %v", err)
	}

	for _, a := range fake.auths {
		if a != "token "+forgejoTestToken {
			t.Fatalf("Authorization = %q, want the forgejo token from token_env", a)
		}
	}

	if got.Issues.Count != 1 || len(got.Issues.Items) != 1 {
		t.Fatalf("actionable issues = %+v, want only #1", got.Issues.Items)
	}
	is := got.Issues.Items[0]
	if is.Repo != "widgets" || is.Number != 1 || is.Title != "Fix the widget" || is.Body != "it breaks" ||
		is.Author != "alice" || !is.AuthorIsHuman || is.URL != "https://fj.example/acme/widgets/issues/1" {
		t.Errorf("issue #1 mapped wrong: %+v", is)
	}
	if !reflect.DeepEqual(is.Assignees, []string{"bob"}) {
		t.Errorf("assignees = %v, want [bob]", is.Assignees)
	}
	if want := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC); !is.UpdatedAt.Equal(want) {
		t.Errorf("UpdatedAt = %v, want %v", is.UpdatedAt, want)
	}

	if got.PRs.Count != 1 || len(got.PRs.Items) != 1 {
		t.Fatalf("actionable PRs = %+v, want only #10 (draft dropped, held moved)", got.PRs.Items)
	}
	pr := got.PRs.Items[0]
	if pr.Number != 10 || pr.HeadSHA != "abc123" || pr.HeadRef != "fix-widget" || pr.BaseRef != "main" ||
		pr.Author != "carol" {
		t.Errorf("PR #10 mapped wrong: %+v", pr)
	}
	// CI and mergeability come from the per-PR reads (hivecommons/hive#20364).
	if pr.Mergeable != github.MergeableYes || pr.CIStatus != "failure" ||
		!reflect.DeepEqual(pr.FailingChecks, []string{"ci/test"}) || !pr.CIRealCheckRunsKnown || pr.CIRealCheckRuns != 2 {
		t.Errorf("PR #10 CI/mergeability = mergeable %q ci %q failing %v runs %d (known %v), want yes/failure/[ci/test]/2",
			pr.Mergeable, pr.CIStatus, pr.FailingChecks, pr.CIRealCheckRuns, pr.CIRealCheckRunsKnown)
	}
	if len(got.PRs.Held) != 1 || got.PRs.Held[0].Number != 12 {
		t.Fatalf("held PRs = %+v, want #12", got.PRs.Held)
	}
	if h := got.PRs.Held[0]; h.CIStatus != "success" || h.Mergeable != github.MergeableNo || h.MergeableState != "dirty" {
		t.Errorf("held PR #12 CI/mergeability = ci %q mergeable %q state %q, want success/no/dirty", h.CIStatus, h.Mergeable, h.MergeableState)
	}

	if got.Hold.Total != 2 || got.Hold.Issues != 1 || got.Hold.PRs != 1 {
		t.Errorf("hold = %+v, want one issue (#2) and one PR (#12)", got.Hold)
	}
	if c := got.TotalByRepo["widgets"]; c.Issues != 4 || c.PRs != 3 {
		t.Errorf("TotalByRepo[widgets] = %+v, want 4 issues and 3 PRs", c)
	}
	if got.Stale() {
		t.Errorf("result marked stale: %v", got.StaleRepos)
	}
}

func TestEnumerateForgeActionableAllReposFailKeepsPriorState(t *testing.T) {
	t.Setenv(forgejoTestTokenEnv, forgejoTestToken)
	fake := &fakeForgejo{fail: true}
	srv := httptest.NewServer(fake.handler(t))
	defer srv.Close()

	cfg := forgejoOnlyConfig(srv.URL)
	got, err := enumerateForgeActionable(context.Background(), cfg, discardLogger())
	if err == nil || got != nil {
		t.Fatalf("want an error and no result when every repo fails, got %+v, %v", got, err)
	}
	if !strings.Contains(err.Error(), "all 1 repos failed") {
		t.Errorf("error = %v, want the all-repos-failed message", err)
	}
	gov := governor.New(cfg.Governor, cfg.Agents, nil)
	status := dashboard.BuildFrontendStatus(gov.GetState(), got, nil, cfg, nil, gov, nil, nil, t.Context(), nil)
	if !status.OverviewKPIIncomplete || len(status.Repos) != 1 || !status.Repos[0].CountsIncomplete {
		t.Fatal("a failed first scan must not publish complete dashboard or repository counts")
	}
}

func TestEnumerateForgeActionablePartialFailureMarksRepoStale(t *testing.T) {
	t.Setenv(forgejoTestTokenEnv, forgejoTestToken)
	fake := &fakeForgejo{}
	srv := httptest.NewServer(fake.handler(t))
	defer srv.Close()
	cfg := forgejoOnlyConfig(srv.URL)
	// "missing" is not served by the fake, so its listing 404s.
	cfg.Project.Repos = []string{"widgets", "missing"}

	got, err := enumerateForgeActionable(context.Background(), cfg, discardLogger())
	if err != nil {
		t.Fatalf("enumerate: %v", err)
	}
	if !got.RepoStale("missing") || got.RepoStale("widgets") {
		t.Errorf("stale repos = %v, want only missing", got.StaleRepos)
	}
	if got.StaleSince.IsZero() {
		t.Error("StaleSince is zero with a stale repo")
	}
	if _, ok := got.TotalByRepo["missing"]; ok {
		t.Error("failed repo must not report a count as if it were scanned")
	}
	if got.Issues.Count != 1 {
		t.Errorf("issues = %d, want the healthy repo's 1", got.Issues.Count)
	}
	gov := governor.New(cfg.Governor, cfg.Agents, nil)
	status := dashboard.BuildFrontendStatus(gov.GetState(), got, nil, cfg, nil, gov, nil, nil, t.Context(), nil)
	for _, repo := range status.Repos {
		if repo.Name == "missing" {
			if !repo.CountsIncomplete || !repo.CountsStale {
				t.Fatalf("failed repo counts incomplete=%t stale=%t", repo.CountsIncomplete, repo.CountsStale)
			}
			return
		}
	}
	t.Fatal("failed repository must still appear in dashboard status")
}

func TestEnumerateForgeActionableSkipsPausedRepos(t *testing.T) {
	t.Setenv(forgejoTestTokenEnv, forgejoTestToken)
	fake := &fakeForgejo{}
	srv := httptest.NewServer(fake.handler(t))
	defer srv.Close()
	cfg := forgejoOnlyConfig(srv.URL)
	cfg.Project.Repos = []string{"widgets", "paused"}
	cfg.Project.PausedRepos = []config.RepoPause{{Repo: "paused"}}

	got, err := enumerateForgeActionable(context.Background(), cfg, discardLogger())
	if err != nil {
		t.Fatalf("enumerate: %v", err)
	}
	if _, ok := got.TotalByRepo["paused"]; ok {
		t.Error("paused repo was enumerated")
	}
	for _, p := range fake.paths {
		if strings.Contains(p, "/paused/") {
			t.Errorf("paused repo was listed: %s", p)
		}
	}
}

func TestForgeIssueGateReporterTrustFailsClosed(t *testing.T) {
	on := true
	cfg := &config.Config{}
	cfg.Project.IssueFilter.ReporterTrust.Enabled = &on
	cfg.Project.IssueFilter.ReporterTrust.TrustedLogins = []string{"maintainer"}
	gate := newForgeIssueGate(cfg)

	if got := gate.classifyIssue("stranger", nil); got != forgeGateReporterTriage {
		t.Errorf("stranger with no triage label = %q, want %q (no association on forge payloads)", got, forgeGateReporterTriage)
	}
	triage := config.DefaultUntrustedRequireLabels[0]
	if got := gate.classifyIssue("stranger", []string{triage}); got != "" {
		t.Errorf("stranger with %q = %q, want actionable", triage, got)
	}
	if got := gate.classifyIssue("maintainer", nil); got != "" {
		t.Errorf("trusted login = %q, want actionable", got)
	}
}

func TestForgeIssueGateHardSuppress(t *testing.T) {
	gate := newForgeIssueGate(&config.Config{})
	if got := gate.classifyIssue("alice", []string{config.DefaultNeedsHumanLabel}); got != config.DefaultNeedsHumanLabel {
		t.Errorf("needs-human issue = %q, want %q", got, config.DefaultNeedsHumanLabel)
	}
}

// TestHoldLabelsForConfigMatchesGitHubClient pins that the forge enumeration
// holds exactly what the GitHub client is configured to hold.
func TestHoldLabelsForConfigMatchesGitHubClient(t *testing.T) {
	on := true
	cfg := &config.Config{}
	cfg.HiveID = "hive-x"
	cfg.Project.IssueFilter.ReporterTrust.ClankerRequested = &on
	b := &boot{cfg: cfg}
	if got, want := holdLabelsForConfig(cfg), b.githubHoldLabels(); !reflect.DeepEqual(got, want) {
		t.Errorf("holdLabelsForConfig = %v, want the GitHub client's %v", got, want)
	}
}

// TestEnumerateActionableForCycleKeepsGitHubPath is the negative test: a
// GitHub hive, and a hive with any repo on GitHub, must still enumerate
// through the GitHub client first. A failed GitHub pass returns before any
// forge lister is built, so the cycle keeps its prior state.
func TestEnumerateActionableForCycleKeepsGitHubPath(t *testing.T) {
	prev := forgeListerForRepo
	t.Cleanup(func() { forgeListerForRepo = prev })
	forgeListerForRepo = func(*config.Config, string) (forgeLister, error) {
		t.Fatal("forge lister built on a hive with a GitHub repo")
		return nil, nil
	}

	ghCfg := &config.Config{}
	ghCfg.Project.Org = "acme"
	ghCfg.Project.Repos = []string{"widgets"}

	mixed := forgejoOnlyConfig("https://fj.example")
	mixed.Project.RepoPolicies = []config.RepoPolicy{{Repo: "gh-repo", Forge: config.ForgeGitHub}}

	for name, cfg := range map[string]*config.Config{"github": ghCfg, "mixed": mixed} {
		t.Run(name, func(t *testing.T) {
			// A nil client is the GitHub path's own refusal: proof the call
			// went to github.Client.EnumerateActionable.
			_, err := enumerateActionableForCycle(context.Background(), cfg, nil, discardLogger())
			if !errors.Is(err, github.ErrNoGitHubClient) {
				t.Fatalf("err = %v, want the GitHub client's ErrNoGitHubClient", err)
			}
		})
	}
}

func TestForgeListerForRepoRefusesGitHubAndForeignHost(t *testing.T) {
	cfg := &config.Config{}
	if _, err := forgeListerForRepo(cfg, "widgets"); !errors.Is(err, errForgeNotOffGitHub) {
		t.Errorf("GitHub repo: err = %v, want errForgeNotOffGitHub", err)
	}

	cfg = forgejoOnlyConfig("https://fj.example")
	cfg.Project.RepoPolicies = []config.RepoPolicy{{Repo: "widgets", ForgeURL: "https://elsewhere.example"}}
	if _, err := forgeListerForRepo(cfg, "widgets"); err == nil || !strings.Contains(err.Error(), "differs from") {
		t.Errorf("foreign forge_url: err = %v, want the token host refusal", err)
	}

	t.Setenv(forgejoTestTokenEnv, forgejoTestToken)
	for _, kind := range []string{config.ForgeGitLab, config.ForgeGitea, config.ForgeForgejo} {
		cfg := &config.Config{}
		cfg.Project.Forge = kind
		cfg.GitLab.URL, cfg.Gitea.URL, cfg.Forgejo.URL = "https://gl.example", "https://gt.example", "https://fj.example"
		cfg.Forgejo.TokenEnv = forgejoTestTokenEnv
		l, err := forgeListerForRepo(cfg, "widgets")
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		if f, ok := l.(forge.Forge); !ok || string(f.Kind()) != kind {
			t.Errorf("%s: lister = %T, want the %s adapter", kind, l, kind)
		}
	}
}

// fillForgePRState maps Forgejo's reads onto the classifier's fields and
// leaves a PR unknown whenever it cannot vouch for what it read
// (hivecommons/hive#20364).
func TestFillForgePRState(t *testing.T) {
	newPR := func() github.PullRequest { return github.PullRequest{Repo: "widgets", Number: 50, HeadSHA: "abc"} }
	cases := []struct {
		name          string
		api           fakeReadAPI
		wantErr       bool
		wantCI        string
		wantFailing   []string
		wantMergeable github.Mergeable
	}{
		{name: "green and mergeable",
			api:    fakeReadAPI{pull: forge.PullView{HeadSHA: "abc", Mergeable: true}, state: "success", statuses: []forge.CommitStatus{{Context: "ci", State: "success"}}},
			wantCI: "success", wantMergeable: github.MergeableYes},
		{name: "error status is red",
			api:    fakeReadAPI{pull: forge.PullView{HeadSHA: "abc", Mergeable: true}, state: "error", statuses: []forge.CommitStatus{{Context: "ci", State: "error"}}},
			wantCI: "failure", wantFailing: []string{"ci"}, wantMergeable: github.MergeableYes},
		{name: "no statuses is pending, not green",
			api:    fakeReadAPI{pull: forge.PullView{HeadSHA: "abc", Mergeable: true}, state: "success"},
			wantCI: "pending", wantMergeable: github.MergeableYes},
		{name: "warning is not green",
			api:    fakeReadAPI{pull: forge.PullView{HeadSHA: "abc", Mergeable: true}, state: "warning", statuses: []forge.CommitStatus{{Context: "ci", State: "warning"}}},
			wantCI: "pending", wantMergeable: github.MergeableYes},
		{name: "not mergeable is a conflict",
			api:    fakeReadAPI{pull: forge.PullView{HeadSHA: "abc"}, state: "pending", statuses: []forge.CommitStatus{{Context: "ci", State: "pending"}}},
			wantCI: "pending", wantMergeable: github.MergeableNo},
		{name: "head moved", api: fakeReadAPI{pull: forge.PullView{HeadSHA: "def", Mergeable: true}, state: "success"}, wantErr: true},
		{name: "read fails", api: fakeReadAPI{err: errors.New("boom")}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pr := newPR()
			err := fillForgePRState(context.Background(), &tc.api, &pr)
			if tc.wantErr {
				if err == nil {
					t.Fatal("want an error")
				}
				if pr.CIStatus != "" || pr.Mergeable != github.MergeableUnknown || pr.CIRealCheckRunsKnown {
					t.Errorf("PR changed on a failed read: %+v", pr)
				}
				return
			}
			if err != nil {
				t.Fatalf("fill: %v", err)
			}
			if pr.CIStatus != tc.wantCI || !reflect.DeepEqual(pr.FailingChecks, tc.wantFailing) || pr.Mergeable != tc.wantMergeable || !pr.CIRealCheckRunsKnown {
				t.Errorf("got ci %q failing %v mergeable %q known %v, want %q %v %q", pr.CIStatus, pr.FailingChecks, pr.Mergeable, pr.CIRealCheckRunsKnown,
					tc.wantCI, tc.wantFailing, tc.wantMergeable)
			}
			if tc.wantMergeable == github.MergeableNo && pr.MergeableState != "dirty" {
				t.Errorf("MergeableState = %q, want dirty so the classifier routes it to the conflict bucket", pr.MergeableState)
			}
		})
	}
}

// A GitLab merge request gets a real CI and mergeability verdict in work
// discovery, read through the GitLab adapter's forge.ReadAPI
// (hivecommons/hive#22107), instead of staying at "CI unknown".
func TestEnumerateForgeRepoFillsGitLabMergeRequestState(t *testing.T) {
	const project = "/api/v4/projects/acme%2Fwidgets"
	routes := map[string]string{
		project + "/issues": `[]`,
		project + "/merge_requests": `[{"iid":10,"title":"fix: the widget","state":"opened","author":{"username":"carol"},
			"source_branch":"fix-widget","target_branch":"main","sha":"abc123","created_at":"2026-11-03T12:00:00Z"}]`,
		project + "/merge_requests/10":                  `{"iid":10,"state":"opened","has_conflicts":false,"sha":"abc123"}`,
		project + "/repository/commits/abc123/statuses": `[{"name":"build","status":"success"},{"name":"test","status":"failed"}]`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := routes[r.URL.EscapedPath()]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	adapter, err := forge.NewForge(forge.KindGitLab, "gl-token", forge.Options{BaseURL: srv.URL, Org: "acme"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := adapter.(forge.ReadAPI); !ok {
		t.Fatal("the GitLab adapter does not implement forge.ReadAPI, so work discovery leaves its merge requests at CI unknown")
	}
	enum, err := enumerateForgeRepo(context.Background(), adapter, "widgets", newForgeIssueGate(&config.Config{}), time.Now(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if len(enum.prs) != 1 {
		t.Fatalf("prs = %+v, want the one merge request", enum.prs)
	}
	pr := enum.prs[0]
	if pr.CIStatus != "failure" || !reflect.DeepEqual(pr.FailingChecks, []string{"test"}) || pr.CIRealCheckRuns != 2 ||
		!pr.CIRealCheckRunsKnown || pr.Mergeable != github.MergeableYes {
		t.Errorf("merge request state = CI %q failing %v runs %d known %v mergeable %v; want a failure on test, mergeable",
			pr.CIStatus, pr.FailingChecks, pr.CIRealCheckRuns, pr.CIRealCheckRunsKnown, pr.Mergeable)
	}
}

func TestForgeClaimFromLabels(t *testing.T) {
	for _, tc := range []struct {
		name   string
		labels []string
		holder string
		kind   string
	}{
		{"agent claim", []string{"kind/bug", "hive/claimed-by-architect"}, "architect", "agent"},
		{"replica collapses to lane", []string{"hive/claimed-by-scanner-3"}, "scanner", "agent"},
		{"human claim", []string{"hive/claimed-by-human"}, "human", "human"},
		{"backend name never a holder", []string{"hive/claimed-by-copilot"}, "agent", "agent"},
		{"fallback suffix", []string{"hive/claimed-by-agent"}, "agent", "agent"},
		{"no claim label", []string{"kind/bug", "hive-ok"}, "", ""},
		{"empty prefix is not a claim", []string{"hive/claimed-by-"}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			holder, kind := forgeClaimFromLabels(tc.labels)
			if holder != tc.holder || kind != tc.kind {
				t.Errorf("forgeClaimFromLabels(%v) = (%q, %q), want (%q, %q)", tc.labels, holder, kind, tc.holder, tc.kind)
			}
		})
	}
}

func TestForgeClosingRefs(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string
		want []int
	}{
		{"fixes", "This closes #12 for good", []int{12}},
		{"resolve with colon", "Resolves: #34", []int{34}},
		{"multiple", "Fixes #1 and closes #2", []int{1, 2}},
		{"cross repo is not a ref", "Fixes acme/other#5", nil},
		{"plain mention is not closing", "See #7 for context", nil},
		{"zero and invalid", "fixes #0", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := forgesweep.ClosingRefs(tc.text)
			if len(got) != len(tc.want) {
				t.Fatalf("forgeClosingRefs(%q) = %v, want %v", tc.text, got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("forgeClosingRefs(%q) = %v, want %v", tc.text, got, tc.want)
				}
			}
		})
	}
}

func TestEnumerateForgeRepoAppliesClaimFacts(t *testing.T) {
	now := time.Now()
	lister := &fakeClaimLister{
		issues: []forge.Issue{
			{Repo: "acme/widgets", Number: 1, Title: "Claimed by agent", State: "open",
				Author: "alice", Labels: []string{"hive-ok", "hive/claimed-by-architect"},
				UpdatedAt: now.Add(-time.Minute)},
			{Repo: "acme/widgets", Number: 2, Title: "Held by assignee", State: "open",
				Author: "alice", Labels: []string{"hive-ok"}, Assignees: []string{"bob"},
				UpdatedAt: now.Add(-time.Minute)},
			{Repo: "acme/widgets", Number: 3, Title: "Covered by PR", State: "open",
				Author: "alice", Labels: []string{"hive-ok"},
				UpdatedAt: now.Add(-time.Minute)},
		},
		crs: []forge.ChangeRequest{
			{Repo: "acme/widgets", Number: 10, Title: "fix: the widget", State: "open",
				Author: "carol", Body: "Fixes #3\n\nThe rest is detail.", HeadSHA: "abc"},
		},
	}
	gate := forgeIssueGate{filter: config.IssueFilterConfig{RequireLabels: []string{"hive-ok"}}}
	enum, err := enumerateForgeRepo(context.Background(), lister, "acme/widgets", gate, now, nil)
	if err != nil {
		t.Fatalf("enumerateForgeRepo: %v", err)
	}
	if len(enum.issues) != 3 {
		t.Fatalf("issues = %d, want 3", len(enum.issues))
	}
	byNumber := map[int]github.Issue{}
	for _, is := range enum.issues {
		byNumber[is.Number] = is
	}
	if is := byNumber[1]; is.ClaimedBy != "architect" || is.ClaimKind != "agent" || is.ClaimSource != issueclaim.SourceLabel {
		t.Errorf("issue 1 claim = (%q, %q, %q), want (architect, agent, %s)", is.ClaimedBy, is.ClaimKind, is.ClaimSource, issueclaim.SourceLabel)
	}
	if is := byNumber[2]; is.ClaimedBy != "bob" || is.ClaimSource != issueclaim.SourceAssignee {
		t.Errorf("issue 2 claim = (%q, %q), want (bob, %s)", is.ClaimedBy, is.ClaimSource, issueclaim.SourceAssignee)
	}
	is := byNumber[3]
	if is.ClaimContext == nil || is.ClaimContext.PRNumber != 10 || !is.ClaimContext.Closing || is.ClaimContext.PRAuthor != "carol" {
		t.Errorf("issue 3 claim context = %+v, want PR 10 by carol closing", is.ClaimContext)
	}
	if is.ClaimContext.Decision != github.ClaimDecisionCoveredByOpenPR || !is.ClaimContext.CoveredLabelSynthesized {
		t.Errorf("issue 3 decision = %q synthesized = %v, want %q synthesized", is.ClaimContext.Decision, is.ClaimContext.CoveredLabelSynthesized, github.ClaimDecisionCoveredByOpenPR)
	}
	if !slices.Contains(is.Labels, github.CoveredByPRLabel) {
		t.Errorf("issue 3 labels = %v, want the synthesised %s", is.Labels, github.CoveredByPRLabel)
	}
	// The stage the engine derives from these facts: covered by an open PR,
	// not stuck at actionable.
	if b := (&fakeClaimDeriver{}).bucketFor(byNumber[3]); b != "claimed_by_pr" {
		t.Errorf("issue 3 derived bucket = %q, want claimed_by_pr", b)
	}
}

// fakeClaimDeriver is a thin mirror of the bucket choice
// issueFactsForRef makes from the claim fields, so the test asserts the
// walk, not just the fields.
type fakeClaimDeriver struct{}

func (f *fakeClaimDeriver) bucketFor(is github.Issue) string {
	if is.ClaimContext != nil && is.ClaimContext.PRNumber > 0 && !is.ClaimContext.MergedPR &&
		is.ClaimContext.Decision == github.ClaimDecisionCoveredByOpenPR {
		return "claimed_by_pr"
	}
	if is.ClaimedBy != "" {
		return "claimed"
	}
	return ""
}

func TestEnumerateForgeRepoClaimExpiryBounds(t *testing.T) {
	lister := &fakeClaimLister{
		issues: []forge.Issue{
			// No UpdatedAt: the assignee cannot be bounded, so no claim.
			{Repo: "acme/widgets", Number: 1, Title: "Unbounded", State: "open",
				Author: "alice", Labels: []string{"hive-ok"}, Assignees: []string{"bob"}},
			// A claim whose TTL has lapsed releases the issue.
			{Repo: "acme/widgets", Number: 2, Title: "Stale", State: "open",
				Author: "alice", Labels: []string{"hive-ok", "hive/claimed-by-scanner"},
				UpdatedAt: time.Now().Add(-2 * issueclaim.DefaultTTL)},
		},
		crs: []forge.ChangeRequest{},
	}
	gate := forgeIssueGate{filter: config.IssueFilterConfig{RequireLabels: []string{"hive-ok"}}}
	enum, err := enumerateForgeRepo(context.Background(), lister, "acme/widgets", gate, time.Now(), nil)
	if err != nil {
		t.Fatalf("enumerateForgeRepo: %v", err)
	}
	for _, is := range enum.issues {
		if is.ClaimedBy != "" {
			t.Errorf("issue %d asserted claim %q, want none (unbounded or lapsed)", is.Number, is.ClaimedBy)
		}
	}
}

// fakeClaimLister is a forgeLister carrying the claim-facts fixture.
type fakeClaimLister struct {
	issues []forge.Issue
	crs    []forge.ChangeRequest
}

func (f *fakeClaimLister) ListOpenIssues(context.Context, string) ([]forge.Issue, error) {
	return f.issues, nil
}
func (f *fakeClaimLister) ListOpenChangeRequests(context.Context, string) ([]forge.ChangeRequest, error) {
	return f.crs, nil
}
