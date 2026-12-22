package main

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cruxconfig "github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/writeback"
)

const testForgejoTokenEnv = "HIVE_TEST_FORGEJO_SWEEP_TOKEN"

func forgejoSweepTestConfig() *config.Config {
	level := config.SelfMergeMinACMMLevel
	cfg := &config.Config{
		ACMMLevel: &level,
		Project: config.ProjectConfig{
			Org:   "acme",
			Forge: config.ForgeForgejo,
			Repos: []string{"widgets", "gadgets"},
			RepoPolicies: []config.RepoPolicy{
				{Repo: "gadgets", Forge: config.ForgeGitea, ForgeURL: "https://gitea.example.com"},
			},
		},
		Forgejo: config.ForgejoConfig{URL: "https://forgejo.example.com", ForgeTokens: cruxconfig.ForgeTokens{TokenSource: cruxconfig.TokenSource{TokenEnv: testForgejoTokenEnv}}},
	}
	cfg.Governor.Labels.AutoMerge = "lgtm"
	cfg.Governor.Labels.Exempt = []string{"meta-tracker"}
	return cfg
}

// stubForgejoSweepAPI replaces the client constructor and records what it was
// built with.
func stubForgejoSweepAPI(t *testing.T, api forge.SweepAPI, err error) *[]forge.Options {
	t.Helper()
	var built []forge.Options
	prev := newForgejoSweepAPI
	newForgejoSweepAPI = func(token string, opts forge.Options) (forge.SweepAPI, error) {
		if token != "fj-secret" {
			t.Errorf("token = %q", token)
		}
		built = append(built, opts)
		return api, err
	}
	t.Cleanup(func() { newForgejoSweepAPI = prev })
	return &built
}

// sweepAPIStub answers every sweep read with "nothing to do".
type sweepAPIStub struct {
	forge.SweepAPI
	listed int
}

func (s *sweepAPIStub) ListOpenChangeRequests(context.Context, string) ([]forge.ChangeRequest, error) {
	s.listed++
	return nil, nil
}
func (s *sweepAPIStub) Self(context.Context) (string, error) { return "hive-bot", nil }
func (s *sweepAPIStub) Permission(context.Context, string, string) (string, error) {
	return "write", nil
}
func (s *sweepAPIStub) RecentlyMergedPulls(context.Context, string, int) ([]forge.MergedPull, error) {
	return nil, nil
}

func TestForgejoSweepAPIForRepo(t *testing.T) {
	cfg := forgejoSweepTestConfig()
	built := stubForgejoSweepAPI(t, &sweepAPIStub{}, nil)

	if _, err := forgejoSweepAPIForRepo(cfg, "gadgets"); err == nil || !strings.Contains(err.Error(), "not on forgejo") {
		t.Errorf("gitea repo: err = %v", err)
	}
	t.Setenv(testForgejoTokenEnv, "")
	if _, err := forgejoSweepAPIForRepo(cfg, "widgets"); err == nil || !strings.Contains(err.Error(), testForgejoTokenEnv) {
		t.Errorf("no token: err = %v", err)
	}
	t.Setenv(testForgejoTokenEnv, "fj-secret")
	cfg.Forgejo.Login = "hive-bot"
	if _, err := forgejoSweepAPIForRepo(cfg, "widgets"); err != nil {
		t.Fatalf("widgets: %v", err)
	}
	// forgejo.login reaches the client, so Self can answer for a repo-limited
	// token (#19994).
	if len(*built) != 1 || (*built)[0].BaseURL != "https://forgejo.example.com" || (*built)[0].Org != "acme" || (*built)[0].Login != "hive-bot" {
		t.Errorf("built = %+v", *built)
	}

	// A repo_policies forge_url on another host would send the forgejo
	// token there: refused before any client is built.
	cfg.Project.RepoPolicies = append(cfg.Project.RepoPolicies, config.RepoPolicy{Repo: "widgets", ForgeURL: "https://evil.example.com"})
	if _, err := forgejoSweepAPIForRepo(cfg, "widgets"); err == nil {
		t.Error("foreign forge_url host: want an error")
	}
	if len(*built) != 1 {
		t.Errorf("a client was built for a foreign host: %+v", *built)
	}
}

func TestForgejoSweeperFor(t *testing.T) {
	if forgejoSweeperFor(nil, forgejoSweepDeps{}) != nil {
		t.Error("nil config: want nil")
	}
	gh := &config.Config{Project: config.ProjectConfig{Org: "acme", Repos: []string{"widgets"}}}
	if forgejoSweeperFor(gh, forgejoSweepDeps{}) != nil {
		t.Error("GitHub hive: want no Forgejo sweeper")
	}
	cfg := forgejoSweepTestConfig()
	cfg.AutoMerge.MaxMerges = 3
	s := forgejoSweeperFor(cfg, forgejoSweepDeps{})
	if s == nil {
		t.Fatal("want a sweeper")
	}
	if len(s.Repos) != 1 || s.Repos[0] != "widgets" {
		t.Errorf("Repos = %v, want only the forgejo repo", s.Repos)
	}
	if s.AutoMergeLabel != "lgtm" || s.MaxMerges != 3 || !s.AutoMergeEnabled("widgets") {
		t.Errorf("sweeper = %+v", s)
	}
	// The queue pass needs the recorded-verdict resolver to admit an
	// approved change request itself (#25939); the GitLab sweeper
	// deliberately installs none.
	if s.Verdict == nil {
		t.Error("no verdict resolver: the queue pass would be off")
	}
	joined := strings.Join(s.BlockingLabels, ",")
	for _, want := range []string{forgejoHoldLabel, cfg.Sentinel.LabelOrDefault(), cfg.Governor.Labels.DecisionNeededLabelOrDefault(), "meta-tracker",
		github.ReadyForReviewLabelName(), github.DecisionNeededLabelName(), github.DefaultReadyForReviewLabel, github.DefaultDecisionNeededLabel} {
		if !strings.Contains(joined, want) {
			t.Errorf("BlockingLabels %v lacks %q", s.BlockingLabels, want)
		}
	}
	if s.Gate != nil {
		t.Error("no write-back gate given: want a nil Gate")
	}
	if len(s.ContributorLogins) != 0 {
		t.Errorf("no integration: ContributorLogins = %v, want none", s.ContributorLogins)
	}
	cfg.Forgejo.Integration = &config.ForgejoIntegrationConfig{
		ContributorLogin: "relay-bot",
		ContributorIdentities: map[string]config.ForgejoContributorIdentityConfig{
			"alice": {Login: "alice-forgejo", Audiences: map[string]string{"acme/widgets": "alice-aud"}},
		},
	}
	// A mapped per-contributor login counts for claims and assignment
	// (#21125) but stays untrusted by the sweeps, like the shared login.
	if got := forgejoSweeperFor(cfg, forgejoSweepDeps{}).ContributorLogins; len(got) != 2 || got[0] != "relay-bot" || got[1] != "alice-forgejo" {
		t.Errorf("ContributorLogins = %v, want [relay-bot alice-forgejo]", got)
	}
	t.Setenv(testForgejoTokenEnv, "fj-secret")
	stubForgejoSweepAPI(t, &sweepAPIStub{}, nil)
	if _, err := s.API("widgets"); err != nil {
		t.Errorf("API: %v", err)
	}

	gate := writeback.New(writeback.Config{}, writeback.Deps{}, filepath.Join(t.TempDir(), "writeback.json"))
	gated := forgejoSweeperFor(cfg, forgejoSweepDeps{Gate: gate})
	if gated.Gate == nil {
		t.Fatal("write-back gate given: want Gate set")
	}
	// The hive's own issue is never gated (outside per-repo mode off).
	if d := gated.Gate("widgets", writeback.Item{Number: 5, HiveAuthored: true}, writeback.KindIssueClose, "close"); !d.Allowed {
		t.Errorf("own item refused: %+v", d)
	}
}

func TestRunForgejoSweepPass(t *testing.T) {
	t.Setenv(testForgejoTokenEnv, "fj-secret")
	stub := &sweepAPIStub{}
	stubForgejoSweepAPI(t, stub, nil)
	cfg := forgejoSweepTestConfig()
	if m, c := runForgejoSweepPass(context.Background(), nil, forgejoSweepDeps{}); m != nil || c != nil {
		t.Errorf("nil config: %v %v", m, c)
	}
	runForgejoSweepPass(context.Background(), cfg, forgejoSweepDeps{})
	if stub.listed != 1 {
		t.Errorf("listed = %d, want one automerge listing", stub.listed)
	}
	off := false
	cfg.Issues.CloseOnMerge = &off
	runForgejoSweepPass(context.Background(), cfg, forgejoSweepDeps{})
	if stub.listed != 2 {
		t.Errorf("listed = %d", stub.listed)
	}
}

func TestSafeForgejoSweepPassRecovers(t *testing.T) {
	t.Setenv(testForgejoTokenEnv, "fj-secret")
	// A nil API inside the stub panics on the first call.
	stubForgejoSweepAPI(t, &panicAPI{}, nil)
	_, _, err := safeForgejoSweepPass(context.Background(), forgejoSweepTestConfig(), forgejoSweepDeps{})
	if err == nil {
		t.Error("want the panic reported as an error")
	}
	stubForgejoSweepAPI(t, nil, errors.New("down"))
	if _, _, err := safeForgejoSweepPass(context.Background(), forgejoSweepTestConfig(), forgejoSweepDeps{}); err != nil {
		t.Errorf("client error must not panic: %v", err)
	}
}

type panicAPI struct{ forge.SweepAPI }

func TestStartForgejoSweepsRunsAndStops(t *testing.T) {
	t.Setenv(testForgejoTokenEnv, "fj-secret")
	stub := &sweepAPIStub{}
	stubForgejoSweepAPI(t, stub, nil)
	cfg := forgejoSweepTestConfig()
	ctx, cancel := context.WithCancel(context.Background())
	passes := make(chan struct{}, 8)
	done := startForgejoSweeps(ctx, func() *config.Config {
		select {
		case passes <- struct{}{}:
		default:
		}
		return cfg
	}, forgejoSweepDeps{}, time.Millisecond)
	select {
	case <-passes:
	case <-time.After(5 * time.Second):
		t.Fatal("no sweep pass ran")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("sweep loop did not stop")
	}
	// A zero interval falls back to the default and still stops.
	ctx2, cancel2 := context.WithCancel(context.Background())
	done2 := startForgejoSweeps(ctx2, func() *config.Config { return nil }, forgejoSweepDeps{}, 0)
	cancel2()
	<-done2
}

func TestStartForgejoSweepsLogsPanic(t *testing.T) {
	t.Setenv(testForgejoTokenEnv, "fj-secret")
	stubForgejoSweepAPI(t, &panicAPI{}, nil)
	cfg := forgejoSweepTestConfig()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ran := make(chan struct{}, 1)
	done := startForgejoSweeps(ctx, func() *config.Config {
		select {
		case ran <- struct{}{}:
		default:
		}
		return cfg
	}, forgejoSweepDeps{Logger: slog.New(slog.DiscardHandler)}, time.Millisecond)
	<-ran
	cancel()
	<-done
}

// gatedPullAPI serves one open pull request that carries lgtm and the
// relay's ready-for-review hold. Any read past the label gate (timeline,
// permission, status) or a merge hits the nil embedded SweepAPI and panics.
type gatedPullAPI struct {
	forge.SweepAPI
	labels []string
}

func (g *gatedPullAPI) ListOpenChangeRequests(context.Context, string) ([]forge.ChangeRequest, error) {
	return []forge.ChangeRequest{{Number: 6, Labels: g.labels}}, nil
}

func (g *gatedPullAPI) PullFacts(context.Context, string, int) (forge.PullFacts, error) {
	return forge.PullFacts{Number: 6, State: "open", Mergeable: true, Author: "hive-bot", Labels: g.labels, HeadSHA: "abc", Base: "main"}, nil
}

// TestForgejoAutoMergeHonoursReadyForReview is #19912: the PR relay holds
// every PR it opens with ready-for-review, and the sweep must not merge one
// that still carries it, even with lgtm and green CI.
func TestForgejoAutoMergeHonoursReadyForReview(t *testing.T) {
	for _, gate := range []string{github.ReadyForReviewLabelName(), "Ready-For-Review", github.DefaultDecisionNeededLabel} {
		t.Setenv(testForgejoTokenEnv, "fj-secret")
		stubForgejoSweepAPI(t, &gatedPullAPI{labels: []string{"lgtm", gate}}, nil)
		s := forgejoSweeperFor(forgejoSweepTestConfig(), forgejoSweepDeps{})
		out := s.AutoMerge(context.Background())
		if len(out) != 1 || out[0].Merged || !strings.HasPrefix(out[0].Reason, "blocked-by-label:") {
			t.Errorf("%s: outcomes = %+v, want the PR skipped as blocked by the gate label", gate, out)
		}
	}
}

// A renamed ready_for_review label blocks on a forge-only hive, where no
// GitHub client installs the configured gate names into pkg/github.
func TestForgejoAutoMergeHonoursRenamedReadyForReview(t *testing.T) {
	t.Setenv(testForgejoTokenEnv, "fj-secret")
	stubForgejoSweepAPI(t, &gatedPullAPI{labels: []string{"lgtm", "needs-human-review"}}, nil)
	cfg := forgejoSweepTestConfig()
	cfg.Governor.Labels.ReadyForReview = "needs-human-review"
	out := forgejoSweeperFor(cfg, forgejoSweepDeps{}).AutoMerge(context.Background())
	if len(out) != 1 || out[0].Merged || out[0].Reason != "blocked-by-label:needs-human-review" {
		t.Errorf("outcomes = %+v, want the PR blocked by the renamed gate label", out)
	}
}

func TestForgejoAutoMergeHonoursDashboardHold(t *testing.T) {
	for _, hiveID := range []string{"h1", strings.Repeat("long-hive-id-", 5)} {
		t.Run(hiveID, func(t *testing.T) {
			t.Setenv(testForgejoTokenEnv, "fj-secret")
			cfg := forgejoSweepTestConfig()
			cfg.HiveID = hiveID
			hold := github.CanonicalHiveHoldLabel(hiveID)
			stubForgejoSweepAPI(t, &gatedPullAPI{labels: []string{"lgtm", strings.ToUpper(hold)}}, nil)
			out := forgejoSweeperFor(cfg, forgejoSweepDeps{}).AutoMerge(context.Background())
			if len(out) != 1 || out[0].Merged || out[0].Reason != "blocked-by-label:"+hold {
				t.Errorf("outcomes = %+v, want the PR blocked by %q", out, hold)
			}
		})
	}
}

// identityReleaseAPI serves one open, green, lgtm-labelled pull request whose
// label was last added by labeler and whose author is author.
type identityReleaseAPI struct {
	forge.SweepAPI
	author  string
	labeler string
	perms   map[string]string
	merged  bool
}

func (a *identityReleaseAPI) ListOpenChangeRequests(context.Context, string) ([]forge.ChangeRequest, error) {
	return []forge.ChangeRequest{{Number: 7, Labels: []string{"lgtm"}}}, nil
}

func (a *identityReleaseAPI) PullFacts(context.Context, string, int) (forge.PullFacts, error) {
	return forge.PullFacts{Number: 7, State: "open", Mergeable: true, Author: a.author, Labels: []string{"lgtm"}, HeadSHA: "abc"}, nil
}

func (a *identityReleaseAPI) LabelLastAdded(context.Context, string, int, string) (forge.LabelAdd, bool, error) {
	return forge.LabelAdd{Login: a.labeler}, true, nil
}

func (a *identityReleaseAPI) Permission(_ context.Context, _ string, login string) (string, error) {
	return a.perms[login], nil
}

func (a *identityReleaseAPI) CombinedStatus(context.Context, string, string) (string, int, error) {
	return "success", 1, nil
}

func (a *identityReleaseAPI) Merge(context.Context, string, int, forge.MergeOptions) error {
	a.merged = true
	return nil
}

// TestForgejoMappedIdentityNeverReleasesMerge is #21125: a mapped
// per-contributor user counts for claims and assignment, but its automerge
// label is never a release, including on a pull request it authored.
func TestForgejoMappedIdentityNeverReleasesMerge(t *testing.T) {
	cases := []struct {
		name    string
		author  string
		labeler string
	}{
		{"mapped user's own PR", "alice-forgejo", "alice-forgejo"},
		{"another mapped user labels", "alice-forgejo", "bob-forgejo"},
		{"the shared user labels a mapped user's PR", "alice-forgejo", "relay-bot"},
		{"a mapped user labels another author's PR", "hive-bot", "alice-forgejo"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(testForgejoTokenEnv, "fj-secret")
			api := &identityReleaseAPI{
				author:  tc.author,
				labeler: tc.labeler,
				perms:   map[string]string{"alice-forgejo": "admin", "bob-forgejo": "admin", "relay-bot": "write"},
			}
			stubForgejoSweepAPI(t, api, nil)
			cfg := forgejoSweepTestConfig()
			cfg.Forgejo.Integration = &config.ForgejoIntegrationConfig{
				ContributorLogin: "relay-bot",
				ContributorIdentities: map[string]config.ForgejoContributorIdentityConfig{
					"alice": {Login: "alice-forgejo", Audiences: map[string]string{"acme/widgets": "alice-aud"}},
					"bob":   {Login: "bob-forgejo", Audiences: map[string]string{"acme/widgets": "bob-aud"}},
				},
			}
			out := forgejoSweeperFor(cfg, forgejoSweepDeps{}).AutoMerge(context.Background())
			if len(out) != 1 || out[0].Merged || api.merged {
				t.Fatalf("outcomes = %+v merged = %v, want the contributor identity's label refused", out, api.merged)
			}
			want := "labeler-is-contributor-identity"
			if tc.author == tc.labeler {
				want = "self-approved"
			}
			if out[0].Reason != want {
				t.Errorf("reason = %q, want %q", out[0].Reason, want)
			}
		})
	}
}
