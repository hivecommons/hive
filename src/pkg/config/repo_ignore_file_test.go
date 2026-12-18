package config

import (
	"strings"
	"testing"
)

// installIgnoreFileSource wires a fake .hiveignore reader for one test.
func installIgnoreFileSource(t *testing.T, files map[string][]string) *[]string {
	t.Helper()
	var asked []string
	SetRepoIgnoreFileSource(func(repo string) []string {
		asked = append(asked, repo)
		return files[repo]
	})
	t.Cleanup(func() { SetRepoIgnoreFileSource(nil) })
	return &asked
}

// The committed .hiveignore and the operator list combine as a union
// (#22189): both sources' patterns apply, operator entries come first, and
// a pattern listed in both is kept once.
func TestRepoIgnoreFileUnionWithOperatorList(t *testing.T) {
	cfg := newPauseTestConfig(t, "flux")
	cfg.Project.RepoPolicies = []RepoPolicy{{Repo: "flux", IgnorePaths: []string{"apps/sandbox/**"}}}
	asked := installIgnoreFileSource(t, map[string][]string{
		"acme/flux": {"personal-*", "apps/sandbox/**"},
	})

	if got, want := strings.Join(cfg.EffectiveRepoIgnorePaths("flux"), ","), "apps/sandbox/**,personal-*"; got != want {
		t.Fatalf("EffectiveRepoIgnorePaths = %q, want %q", got, want)
	}
	if got, want := strings.Join(cfg.RepoIgnoreFilePaths("flux"), ","), "personal-*"; got != want {
		t.Fatalf("RepoIgnoreFilePaths = %q, want %q (operator duplicates dropped)", got, want)
	}
	if got := strings.Join(cfg.RepoIgnorePaths("flux"), ","); got != "apps/sandbox/**" {
		t.Fatalf("operator list changed to %q", got)
	}
	for _, p := range []string{"apps/sandbox/a.yaml", "clusters/prod/apps/personal-blog/x.yaml"} {
		if !cfg.RepoPathIgnored("flux", p) {
			t.Errorf("%s should be ignored by the union", p)
		}
	}
	if cfg.RepoPathIgnored("flux", "apps/business/main.go") {
		t.Error("an in-scope path was ignored")
	}
	if !strings.Contains(cfg.IgnorePathsPromptSection("flux"), "  personal-*\n") {
		t.Error("kick section must name the file-sourced pattern")
	}
	if len(*asked) == 0 || (*asked)[0] != "acme/flux" {
		t.Fatalf("file source asked for %q, want the org-qualified repo", *asked)
	}

	// File only, no operator list: the file alone applies.
	cfg.Project.RepoPolicies = nil
	if !cfg.RepoPathIgnored("flux", "apps/personal-shop/main.go") {
		t.Error("file-only pattern should apply with no operator list")
	}
}

// A missing, empty or unreadable file reaches config as nil and leaves the
// operator list exactly as it was.
func TestRepoIgnoreFileMissingIsOperatorListOnly(t *testing.T) {
	cfg := newPauseTestConfig(t, "flux", "web")
	cfg.Project.RepoPolicies = []RepoPolicy{{Repo: "flux", IgnorePaths: []string{"apps/sandbox/**"}}}
	installIgnoreFileSource(t, map[string][]string{"acme/web": {}})

	if got := strings.Join(cfg.EffectiveRepoIgnorePaths("flux"), ","); got != "apps/sandbox/**" {
		t.Fatalf("EffectiveRepoIgnorePaths = %q, want the operator list only", got)
	}
	if got := cfg.RepoIgnoreFilePaths("flux"); got != nil {
		t.Fatalf("RepoIgnoreFilePaths = %q, want nil", got)
	}
	if got := cfg.EffectiveRepoIgnorePaths("web"); got != nil {
		t.Fatalf("empty file and no list = %q, want nil", got)
	}
	paths := []string{"apps/web/main.go"}
	kept, ignored := cfg.FilterRepoIgnoredPaths("web", paths)
	if ignored != nil || len(kept) != 1 {
		t.Fatalf("FilterRepoIgnoredPaths = %v, %v; want a no-op", kept, ignored)
	}
	if got := cfg.IgnorePathsPromptSection("web"); got != "" {
		t.Fatalf("IgnorePathsPromptSection = %q, want empty", got)
	}
}
