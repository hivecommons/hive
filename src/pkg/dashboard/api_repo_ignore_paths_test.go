package dashboard

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// UI/API round trip for the per-repo path ignore list (#21574): the list is
// validated, in force at once, persisted, shown on Settings → Repos, and
// clearing it puts every path back in scope.
func TestRepoIgnorePathsEndpointRoundTrip(t *testing.T) {
	srv := newFullServer(t)
	cfg := srv.deps.Config

	w := postRepoPause(t, srv, "/api/repos/ignore-paths",
		`{"repo":"testrepo","paths":["apps/sandbox/**","personal-*"]}`, true)
	if w.Code != http.StatusOK {
		t.Fatalf("set ignore paths: code = %d body = %s", w.Code, w.Body.String())
	}
	body := decodeRepoPauseBody(t, w)
	if body["changed"] != true || body["persisted"] != true {
		t.Fatalf("response = %v", body)
	}
	if got := cfg.RepoIgnorePaths("testrepo"); strings.Join(got, ",") != "apps/sandbox/**,personal-*" {
		t.Fatalf("list in force = %v", got)
	}
	if !cfg.RepoPathIgnored("testrepo", "apps/sandbox/manifest.yaml") {
		t.Fatal("ignored path not filtered in force")
	}
	if cfg.RepoPathIgnored("testrepo", "apps/business/main.go") {
		t.Fatal("in-scope path was filtered")
	}

	reloaded, err := config.Load(cfg.SourcePath)
	if err != nil {
		t.Fatalf("Load persisted config: %v", err)
	}
	if got := reloaded.RepoIgnorePaths("testrepo"); strings.Join(got, ",") != "apps/sandbox/**,personal-*" {
		t.Fatalf("list did not persist: %v", got)
	}

	rec := doOwnerGet(srv, "/api/config/governor")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET governor: %d %s", rec.Code, rec.Body.String())
	}
	var gov struct {
		RepoIgnorePaths map[string]map[string]any `json:"repoIgnorePaths"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &gov); err != nil {
		t.Fatal(err)
	}
	found := false
	for repo, e := range gov.RepoIgnorePaths {
		if strings.HasSuffix(repo, "/testrepo") {
			patterns, _ := e["patterns"].([]any)
			found = len(patterns) == 2
		}
	}
	if !found {
		t.Fatalf("Settings → Repos payload lacks the list: %v", gov.RepoIgnorePaths)
	}

	// Clearing puts every path back in scope.
	if w = postRepoPause(t, srv, "/api/repos/ignore-paths", `{"repo":"testrepo","paths":[]}`, true); w.Code != http.StatusOK {
		t.Fatalf("clear: %d %s", w.Code, w.Body.String())
	}
	if got := cfg.RepoIgnorePaths("testrepo"); got != nil {
		t.Fatalf("list after clear = %v", got)
	}
}

func TestRepoIgnorePathsEndpointRejectsBadInput(t *testing.T) {
	srv := newFullServer(t)
	cfg := srv.deps.Config
	for _, body := range []string{
		`{"repo":"testrepo","paths":["**"]}`,
		`{"repo":"testrepo","paths":["*"]}`,
		`{"repo":"testrepo","paths":[".github/**"]}`,
		`{"repo":"testrepo","paths":["*.md"]}`,
		`{"repo":"testrepo","paths":["!apps/**"]}`,
		`{"repo":"not-watched","paths":["apps/sandbox/**"]}`,
		`{"paths":["apps/sandbox/**"]}`,
	} {
		if w := postRepoPause(t, srv, "/api/repos/ignore-paths", body, true); w.Code != http.StatusBadRequest {
			t.Errorf("%s: code = %d, want 400 (%s)", body, w.Code, w.Body.String())
		}
	}
	if got := cfg.RepoIgnorePaths("testrepo"); got != nil {
		t.Fatalf("a rejected save changed the list: %v", got)
	}
}

// A committed .hiveignore (#22189) shows on Settings → Repos as filePatterns,
// separate from the editable operator list, which it never changes.
func TestRepoIgnorePathsPayloadShowsFilePatterns(t *testing.T) {
	srv := newFullServer(t)
	cfg := srv.deps.Config
	config.SetRepoIgnoreFileSource(func(repo string) []string {
		if repo == "testrepo" || strings.HasSuffix(repo, "/testrepo") {
			return []string{"apps/sandbox/**", "personal-*"}
		}
		return nil
	})
	t.Cleanup(func() { config.SetRepoIgnoreFileSource(nil) })

	if _, err := cfg.SetRepoIgnorePathsForRepoAndSave("testrepo", []string{"apps/sandbox/**"}); err != nil {
		t.Fatal(err)
	}
	e := repoIgnorePathsPayload(cfg, "testrepo")
	if got := strings.Join(e["patterns"].([]string), ","); got != "apps/sandbox/**" {
		t.Fatalf("patterns = %q, want the operator list only", got)
	}
	if got := strings.Join(e["filePatterns"].([]string), ","); got != "personal-*" {
		t.Fatalf("filePatterns = %q, want the file's additions", got)
	}
	if !cfg.RepoPathIgnored("testrepo", "apps/personal-blog/x.yaml") {
		t.Fatal("file-sourced pattern not in force")
	}

	config.SetRepoIgnoreFileSource(nil)
	if fp, _ := repoIgnorePathsPayload(cfg, "testrepo")["filePatterns"].([]string); fp == nil || len(fp) != 0 {
		t.Fatalf("filePatterns with no file = %#v, want an empty array", fp)
	}
}
