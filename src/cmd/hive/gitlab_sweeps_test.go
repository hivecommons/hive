package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	cruxconfig "github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/writeback"
)

const testGitLabTokenEnv = "HIVE_TEST_GITLAB_SWEEP_TOKEN"

// gitLabSweepTestConfig is a GitLab hive with one Forgejo repo beside it.
func gitLabSweepTestConfig() *config.Config {
	level := config.SelfMergeMinACMMLevel
	cfg := &config.Config{
		ACMMLevel: &level,
		Project: config.ProjectConfig{
			Org:   "acme",
			Forge: config.ForgeGitLab,
			Repos: []string{"widgets", "gadgets"},
			RepoPolicies: []config.RepoPolicy{
				{Repo: "gadgets", Forge: config.ForgeForgejo},
			},
		},
		GitLab:  config.GitLabConfig{URL: "https://gitlab.example.com", ForgeTokens: cruxconfig.ForgeTokens{TokenSource: cruxconfig.TokenSource{TokenEnv: testGitLabTokenEnv}}},
		Forgejo: config.ForgejoConfig{URL: "https://forgejo.example.com", ForgeTokens: cruxconfig.ForgeTokens{TokenSource: cruxconfig.TokenSource{TokenEnv: testForgejoTokenEnv}}},
	}
	cfg.Governor.Labels.AutoMerge = "lgtm"
	cfg.Governor.Labels.Exempt = []string{"meta-tracker"}
	return cfg
}

// stubGitLabSweepAPI replaces the client constructor and records what it was
// built with.
func stubGitLabSweepAPI(t *testing.T, api forge.SweepAPI, err error) *[]forge.Options {
	t.Helper()
	var built []forge.Options
	prev := newGitLabSweepAPI
	newGitLabSweepAPI = func(token string, opts forge.Options) (forge.SweepAPI, error) {
		if token != "gl-secret" {
			t.Errorf("token = %q", token)
		}
		built = append(built, opts)
		return api, err
	}
	t.Cleanup(func() { newGitLabSweepAPI = prev })
	return &built
}

func TestGitLabSweepAPIForRepo(t *testing.T) {
	cfg := gitLabSweepTestConfig()
	built := stubGitLabSweepAPI(t, &sweepAPIStub{}, nil)

	if _, err := gitLabSweepAPIForRepo(cfg, "gadgets"); err == nil || !strings.Contains(err.Error(), "not on gitlab") {
		t.Errorf("forgejo repo: err = %v", err)
	}
	t.Setenv(testGitLabTokenEnv, "")
	if _, err := gitLabSweepAPIForRepo(cfg, "widgets"); err == nil || !strings.Contains(err.Error(), testGitLabTokenEnv) {
		t.Errorf("no token: err = %v", err)
	}
	t.Setenv(testGitLabTokenEnv, "gl-secret")
	if _, err := gitLabSweepAPIForRepo(cfg, "widgets"); err != nil {
		t.Fatalf("widgets: %v", err)
	}
	if len(*built) != 1 || (*built)[0].BaseURL != "https://gitlab.example.com" || (*built)[0].Org != "acme" {
		t.Errorf("built = %+v", *built)
	}
	// A repo_policies forge_url on another host would send the gitlab token
	// there: refused before any client is built.
	cfg.Project.RepoPolicies = append(cfg.Project.RepoPolicies, config.RepoPolicy{Repo: "widgets", ForgeURL: "https://evil.example.com"})
	if _, err := gitLabSweepAPIForRepo(cfg, "widgets"); err == nil {
		t.Error("foreign forge_url host: want an error")
	}
	if len(*built) != 1 {
		t.Errorf("a client was built for a foreign host: %+v", *built)
	}
}

func TestGitLabSweeperFor(t *testing.T) {
	if gitLabSweeperFor(nil, forgejoSweepDeps{}) != nil {
		t.Error("nil config: want nil")
	}
	if gitLabSweeperFor(forgejoSweepTestConfig(), forgejoSweepDeps{}) != nil {
		t.Error("hive with no GitLab repo: want no GitLab sweeper")
	}
	cfg := gitLabSweepTestConfig()
	cfg.AutoMerge.MaxMerges = 3
	s := gitLabSweeperFor(cfg, forgejoSweepDeps{})
	if s == nil {
		t.Fatal("want a sweeper")
	}
	if len(s.Repos) != 1 || s.Repos[0] != "widgets" {
		t.Errorf("Repos = %v, want only the gitlab repo", s.Repos)
	}
	if s.AutoMergeLabel != "lgtm" || s.MaxMerges != 3 || !s.AutoMergeEnabled("widgets") || s.ForgeName != "GitLab" {
		t.Errorf("sweeper = %+v", s)
	}
	joined := strings.Join(s.BlockingLabels, ",")
	for _, want := range []string{forgejoHoldLabel, cfg.Sentinel.LabelOrDefault(), "meta-tracker", cfg.Governor.Labels.ReadyForReviewLabelOrDefault()} {
		if !strings.Contains(joined, want) {
			t.Errorf("BlockingLabels %v lacks %q", s.BlockingLabels, want)
		}
	}
	if s.Gate != nil || len(s.ContributorLogins) != 0 {
		t.Errorf("Gate = %v ContributorLogins = %v, want neither", s.Gate != nil, s.ContributorLogins)
	}
	t.Setenv(testGitLabTokenEnv, "gl-secret")
	stubGitLabSweepAPI(t, &sweepAPIStub{}, nil)
	if _, err := s.API("widgets"); err != nil {
		t.Errorf("API: %v", err)
	}
	gate := writeback.New(writeback.Config{}, writeback.Deps{}, filepath.Join(t.TempDir(), "writeback.json"))
	if gitLabSweeperFor(cfg, forgejoSweepDeps{Gate: gate}).Gate == nil {
		t.Error("write-back gate given: want Gate set")
	}
}

func TestRunGitLabSweepPass(t *testing.T) {
	t.Setenv(testGitLabTokenEnv, "gl-secret")
	stub := &sweepAPIStub{}
	stubGitLabSweepAPI(t, stub, nil)
	cfg := gitLabSweepTestConfig()
	if m, c := runGitLabSweepPass(context.Background(), nil, forgejoSweepDeps{}); m != nil || c != nil {
		t.Errorf("nil config: %v %v", m, c)
	}
	runGitLabSweepPass(context.Background(), cfg, forgejoSweepDeps{})
	if stub.listed != 1 {
		t.Errorf("listed = %d, want one automerge listing", stub.listed)
	}
}

func TestSafeGitLabSweepPassRecovers(t *testing.T) {
	t.Setenv(testGitLabTokenEnv, "gl-secret")
	stubGitLabSweepAPI(t, &panicAPI{}, nil)
	if _, _, err := safeGitLabSweepPass(context.Background(), gitLabSweepTestConfig(), forgejoSweepDeps{}); err == nil {
		t.Error("want the panic reported as an error")
	}
	stubGitLabSweepAPI(t, nil, errors.New("down"))
	if _, _, err := safeGitLabSweepPass(context.Background(), gitLabSweepTestConfig(), forgejoSweepDeps{}); err != nil {
		t.Errorf("client error must not panic: %v", err)
	}
}

// A GitLab merge request carrying lgtm and the hold label is never merged:
// gatedPullAPI panics on any read past the label gate.
func TestGitLabAutoMergeHonoursHold(t *testing.T) {
	t.Setenv(testGitLabTokenEnv, "gl-secret")
	stubGitLabSweepAPI(t, &gatedPullAPI{labels: []string{"lgtm", "hold"}}, nil)
	out := gitLabSweeperFor(gitLabSweepTestConfig(), forgejoSweepDeps{}).AutoMerge(context.Background())
	if len(out) != 1 || out[0].Merged || out[0].Reason != "blocked-by-label:hold" {
		t.Errorf("outcomes = %+v, want the merge request blocked by hold", out)
	}
}

// fakeGitLab is a GitLab REST API v4 for one project, acme/widgets, serving
// the sweeps' reads and recording their writes. accessLevel maps a username
// to its project access level; a missing user has no membership.
type fakeGitLab struct {
	t           *testing.T
	accessLevel map[string]int
	mergedAt    time.Time
	writes      []string
	mergeBody   map[string]any
}

func (g *fakeGitLab) serve(w http.ResponseWriter, r *http.Request) {
	const project = "/api/v4/projects/acme%2Fwidgets"
	path := r.URL.EscapedPath()
	reply := func(body string) { _, _ = w.Write([]byte(body)) }
	if r.Method != http.MethodGet {
		g.writes = append(g.writes, r.Method+" "+strings.TrimPrefix(path, project))
		if strings.HasSuffix(path, "/merge") {
			_ = json.NewDecoder(r.Body).Decode(&g.mergeBody)
		}
		reply(`{}`)
		return
	}
	users := []string{"hive-bot", "maint", "alice", "rita"}
	switch {
	case path == "/api/v4/user":
		reply(`{"username":"hive-bot"}`)
	case path == "/api/v4/users":
		name := r.URL.Query().Get("username")
		for i, u := range users {
			if u == name {
				reply(fmt.Sprintf(`[{"id":%d,"username":%q}]`, i+1, u))
				return
			}
		}
		reply(`[]`)
	case strings.HasPrefix(path, project+"/members/all/"):
		id, _ := strconv.Atoi(strings.TrimPrefix(path, project+"/members/all/"))
		if id < 1 || id > len(users) || g.accessLevel[users[id-1]] == 0 {
			w.WriteHeader(http.StatusNotFound)
			reply(`{"message":"404 Not found"}`)
			return
		}
		reply(fmt.Sprintf(`{"access_level":%d,"state":"active"}`, g.accessLevel[users[id-1]]))
	case path == project+"/merge_requests" && r.URL.Query().Get("state") == "opened":
		reply(`[{"iid":7,"state":"opened","labels":["lgtm"],"sha":"abc","author":{"username":"alice"}}]`)
	case path == project+"/merge_requests" && r.URL.Query().Get("state") == "merged":
		reply(fmt.Sprintf(`[{"iid":8,"state":"merged","title":"Fix the widget","description":"Closes #5","target_branch":"release","author":{"username":"alice"},"merged_at":%q}]`, g.mergedAt.Format(time.RFC3339)))
	case path == project+"/merge_requests/7":
		reply(`{"iid":7,"state":"opened","detailed_merge_status":"mergeable","labels":["lgtm"],"sha":"abc","target_branch":"main","author":{"username":"alice"}}`)
	case path == project+"/merge_requests/7/resource_label_events":
		reply(`[{"id":1,"user":{"username":"maint"},"created_at":"2026-01-01T10:00:00Z","action":"add","label":{"name":"lgtm"}}]`)
	case path == project+"/merge_requests/7/versions":
		reply(`[{"id":1,"head_commit_sha":"abc","created_at":"2026-01-01T09:00:00Z"}]`)
	case path == project+"/repository/commits/abc/statuses":
		reply(`[{"name":"test","status":"success"},{"name":"lint","status":"failed","allow_failure":true}]`)
	case path == project+"/issues/5":
		reply(`{"iid":5,"state":"opened","author":{"username":"bob"},"labels":[],"created_at":"2026-01-01T08:00:00Z"}`)
	case path == project+"/issues/5/notes":
		reply(`[]`)
	default:
		g.t.Errorf("unexpected GET %s", r.URL.String())
		w.WriteHeader(http.StatusNotFound)
	}
}

func newFakeGitLabHive(t *testing.T, g *fakeGitLab) *config.Config {
	t.Helper()
	g.t = t
	srv := httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(srv.Close)
	t.Setenv(testGitLabTokenEnv, "gl-secret")
	cfg := gitLabSweepTestConfig()
	cfg.Project.Repos = []string{"widgets"}
	cfg.Project.RepoPolicies = nil
	cfg.GitLab.URL = srv.URL
	return cfg
}

// TestGitLabSweepsAgainstAFakeGitLab runs both sweeps through the real GitLab
// adapter: a labelled, green, mergeable merge request is merged at its head,
// and the issue a merged merge request closes is commented on and closed.
func TestGitLabSweepsAgainstAFakeGitLab(t *testing.T) {
	g := &fakeGitLab{
		accessLevel: map[string]int{"hive-bot": 30, "maint": 40, "alice": 30},
		mergedAt:    time.Now().Add(-time.Hour),
	}
	cfg := newFakeGitLabHive(t, g)
	s := gitLabSweeperFor(cfg, forgejoSweepDeps{})

	merges := s.AutoMerge(context.Background())
	if len(merges) != 1 || !merges[0].Merged {
		t.Fatalf("AutoMerge = %+v, want !7 merged", merges)
	}
	if g.mergeBody["sha"] != "abc" || g.mergeBody["squash"] != true {
		t.Errorf("merge body = %v, want pinned to abc and squashed", g.mergeBody)
	}

	closes := s.CloseOnMerge(context.Background())
	if len(closes) != 1 || !closes[0].Closed || closes[0].Issue != 5 || closes[0].PR != 8 {
		t.Fatalf("CloseOnMerge = %+v, want #5 closed for !8", closes)
	}
	joined := strings.Join(g.writes, ",")
	for _, want := range []string{"PUT /merge_requests/7/merge", "POST /issues/5/notes", "PUT /issues/5"} {
		if !strings.Contains(joined, want) {
			t.Errorf("writes %v lack %q", g.writes, want)
		}
	}
}

// A Reporter can label a merge request on GitLab but has no write: neither
// its automerge label nor its merged merge request is trusted.
func TestGitLabSweepsRefuseAReporter(t *testing.T) {
	g := &fakeGitLab{
		accessLevel: map[string]int{"hive-bot": 30, "maint": 20, "alice": 20},
		mergedAt:    time.Now().Add(-time.Hour),
	}
	cfg := newFakeGitLabHive(t, g)
	s := gitLabSweeperFor(cfg, forgejoSweepDeps{})
	merges := s.AutoMerge(context.Background())
	if len(merges) != 1 || merges[0].Merged || merges[0].Reason != "labeler-lacks-write" {
		t.Errorf("AutoMerge = %+v, want the Reporter's label refused", merges)
	}
	if closes := s.CloseOnMerge(context.Background()); len(closes) != 0 {
		t.Errorf("CloseOnMerge = %+v, want the Reporter's merge request ignored", closes)
	}
	if len(g.writes) != 0 {
		t.Errorf("writes = %v, want none", g.writes)
	}
}
