package config

import (
	"strings"
	"testing"
)

// The contract the feature is sold on: with no ignore_paths anywhere, every
// call site sees exactly the paths it saw before.
func TestRepoIgnorePathsDefaultOffIsNoOp(t *testing.T) {
	cfg := newPauseTestConfig(t, "flux", "web")
	paths := []string{"apps/web/main.go", "clusters/prod/app.yaml", ".github/workflows/ci.yml"}

	for _, repo := range []string{"flux", "web", "acme/flux", "unknown"} {
		if got := cfg.RepoIgnorePaths(repo); got != nil {
			t.Errorf("RepoIgnorePaths(%q) = %v, want nil", repo, got)
		}
		if cfg.RepoPathIgnored(repo, paths[0]) {
			t.Errorf("RepoPathIgnored(%q) = true with no list", repo)
		}
		kept, ignored := cfg.FilterRepoIgnoredPaths(repo, paths)
		if ignored != nil {
			t.Errorf("FilterRepoIgnoredPaths(%q) ignored %v with no list", repo, ignored)
		}
		for i := range paths {
			if kept[i] != paths[i] {
				t.Fatalf("FilterRepoIgnoredPaths(%q) changed %d: %q", repo, i, kept[i])
			}
		}
		if got := cfg.IgnorePathsPromptSection(repo); got != "" {
			t.Errorf("IgnorePathsPromptSection(%q) = %q, want empty", repo, got)
		}
	}

	// An explicit empty list is also off.
	cfg.Project.RepoPolicies = []RepoPolicy{{Repo: "flux", IgnorePaths: []string{}}}
	if got := cfg.RepoIgnorePaths("flux"); got != nil {
		t.Fatalf("empty list = %v, want nil", got)
	}

	var nilCfg *Config
	if nilCfg.RepoPathIgnored("flux", "a/b") {
		t.Fatal("nil config ignored a path")
	}
	kept, ignored := nilCfg.FilterRepoIgnoredPaths("flux", paths)
	if ignored != nil || len(kept) != len(paths) {
		t.Fatalf("nil config filter = %v, %v", kept, ignored)
	}
}

func TestRepoIgnorePathsExcludeFilesFromListing(t *testing.T) {
	cfg := newPauseTestConfig(t, "flux")
	cfg.Project.RepoPolicies = []RepoPolicy{{
		Repo: "flux",
		IgnorePaths: []string{
			"clusters/*/apps/personal-*/**",
			"apps/sandbox/**",
		},
	}}

	in := []string{
		"clusters/prod/apps/business/main.go",
		"clusters/prod/apps/personal-shop/manifest.yaml",
		"apps/sandbox/playground.go",
		".github/workflows/ci.yml",
	}
	kept, ignored := cfg.FilterRepoIgnoredPaths("flux", in)
	wantKept := []string{"clusters/prod/apps/business/main.go", ".github/workflows/ci.yml"}
	if strings.Join(kept, ",") != strings.Join(wantKept, ",") {
		t.Fatalf("kept = %v, want %v", kept, wantKept)
	}
	wantIgnored := []string{"clusters/prod/apps/personal-shop/manifest.yaml", "apps/sandbox/playground.go"}
	if strings.Join(ignored, ",") != strings.Join(wantIgnored, ",") {
		t.Fatalf("ignored = %v, want %v", ignored, wantIgnored)
	}
	if got := cfg.RepoIgnoredPathsAmong("acme/flux", in); len(got) != 2 {
		t.Fatalf("org-qualified lookup ignored %v", got)
	}

	// The prompt block names every pattern and tells the agent they are out
	// of scope, with the PR-review exception (#22244); it never appears for
	// a repo without a list.
	section := cfg.IgnorePathsPromptSection("flux")
	for _, want := range []string{"OUT-OF-SCOPE PATHS", "clusters/*/apps/personal-*/**", "apps/sandbox/**", "Do not scan, refactor", "you must still review it like any other changed file"} {
		if !strings.Contains(section, want) {
			t.Errorf("prompt section missing %q:\n%s", want, section)
		}
	}
	if got := cfg.IgnorePathsPromptSection("web"); got != "" {
		t.Errorf("prompt section leaked to a repo with no list: %q", got)
	}
}

func TestRepoIgnorePathsProtectedNeverIgnored(t *testing.T) {
	cfg := newPauseTestConfig(t, "flux")
	cfg.Project.RepoPolicies = []RepoPolicy{{Repo: "flux", IgnorePaths: []string{"apps/**"}}}

	for _, p := range []string{".github/workflows/ci.yml", "README.md", "SECURITY.md", "CODEOWNERS"} {
		if cfg.RepoPathIgnored("flux", p) {
			t.Errorf("protected path %q was ignored", p)
		}
	}
	if !cfg.RepoPathIgnored("flux", "apps/x/y.go") {
		t.Fatal("ordinary path under the pattern was not ignored")
	}
}

func TestSetRepoIgnorePathsForRepoAndSave(t *testing.T) {
	cfg := newPauseTestConfig(t, "flux", "web")
	changed, err := cfg.SetRepoIgnorePathsForRepoAndSave("flux", []string{"  apps/sandbox/**  ", "", "apps/sandbox/**"})
	if err != nil || !changed {
		t.Fatalf("set: changed=%v err=%v", changed, err)
	}
	rp, ok := cfg.RepoPolicyFor("flux")
	if !ok || strings.Join(rp.IgnorePaths, ",") != "apps/sandbox/**" {
		t.Fatalf("stored policy = %+v ok=%v", rp, ok)
	}

	reloaded, err := Load(cfg.SourcePath)
	if err != nil {
		t.Fatalf("Load after save: %v", err)
	}
	if got := reloaded.RepoIgnorePaths("flux"); strings.Join(got, ",") != "apps/sandbox/**" {
		t.Fatalf("ignore list did not persist: %v", got)
	}
	if got := reloaded.RepoIgnorePaths("web"); got != nil {
		t.Fatalf("other repo changed: %v", got)
	}

	// Idempotent in any spelling.
	if changed, err = cfg.SetRepoIgnorePathsForRepoAndSave("ACME/FLUX", []string{"apps/sandbox/**"}); err != nil || changed {
		t.Fatalf("idempotent set: changed=%v err=%v", changed, err)
	}

	// Overbroad and protected patterns are refused, and nothing moves.
	for _, bad := range []string{"**", "*", ".github/**", "*.md", "!apps/**"} {
		if _, err := cfg.SetRepoIgnorePathsForRepoAndSave("flux", []string{bad}); err == nil {
			t.Errorf("pattern %q was accepted", bad)
		}
	}
	if got := cfg.RepoIgnorePaths("flux"); strings.Join(got, ",") != "apps/sandbox/**" {
		t.Fatalf("a refused save moved the list: %v", got)
	}

	// Clearing removes the list (and the row, when it carries nothing else).
	if changed, err = cfg.SetRepoIgnorePathsForRepoAndSave("flux", nil); err != nil || !changed {
		t.Fatalf("clear: changed=%v err=%v", changed, err)
	}
	if got := cfg.RepoIgnorePaths("flux"); got != nil {
		t.Fatalf("list after clear = %v", got)
	}
	if _, ok := cfg.RepoPolicyFor("flux"); ok {
		t.Fatal("empty policy row was left behind")
	}
	if changed, err = cfg.SetRepoIgnorePathsForRepoAndSave("flux", nil); err != nil || changed {
		t.Fatalf("clearing an empty list: changed=%v err=%v", changed, err)
	}
}

// A policy row carrying another field must survive an ignore-path edit and a
// clear.
func TestSetRepoIgnorePathsKeepsOtherRepoPolicyFields(t *testing.T) {
	cfg := newPauseTestConfig(t, "flux")
	off := false
	cfg.Project.RepoPolicies = []RepoPolicy{{Repo: "flux", AutoMerge: &off}}

	if _, err := cfg.SetRepoIgnorePathsForRepoAndSave("flux", []string{"apps/sandbox/**"}); err != nil {
		t.Fatal(err)
	}
	if rp, _ := cfg.RepoPolicyFor("flux"); rp.AutoMerge == nil || *rp.AutoMerge {
		t.Fatalf("auto_merge was lost: %+v", rp)
	}
	if _, err := cfg.SetRepoIgnorePathsForRepoAndSave("flux", nil); err != nil {
		t.Fatal(err)
	}
	if rp, ok := cfg.RepoPolicyFor("flux"); !ok || rp.AutoMerge == nil || *rp.AutoMerge {
		t.Fatalf("clearing ignore_paths dropped the rest of the row: %+v ok=%v", rp, ok)
	}
}

func TestAdoptOverlayRepoIgnorePaths(t *testing.T) {
	seed := newPauseTestConfig(t, "flux", "web")
	seed.Project.RepoPolicies = []RepoPolicy{{Repo: "flux", OpenPRs: "off"}}
	overlay := &Config{Project: ProjectConfig{
		Org: "acme",
		RepoPolicies: []RepoPolicy{
			{Repo: "flux", IgnorePaths: []string{"apps/sandbox/**"}},
			{Repo: "gone", IgnorePaths: []string{"apps/x/**"}},
		},
	}}
	adoptOverlayRepoIgnorePaths(seed, overlay)

	if got := seed.RepoIgnorePaths("flux"); strings.Join(got, ",") != "apps/sandbox/**" {
		t.Fatalf("overlay list not adopted: %v", got)
	}
	if got := seed.RepoIgnorePaths("gone"); got != nil {
		t.Fatalf("list adopted for an unwatched repo: %v", got)
	}
	if rp, _ := seed.RepoPolicyFor("flux"); rp.OpenPRs != "off" {
		t.Fatalf("adopt replaced the seed's other fields: %+v", rp)
	}
}

func TestIgnorePathsByRepo(t *testing.T) {
	cfg := newPauseTestConfig(t, "flux", "web")
	if got := cfg.IgnorePathsByRepo(); got != nil {
		t.Fatalf("no lists = %v, want nil", got)
	}
	cfg.Project.RepoPolicies = []RepoPolicy{
		{Repo: "flux", IgnorePaths: []string{"apps/sandbox/**"}},
		{Repo: "web"},
	}
	got := cfg.IgnorePathsByRepo()
	if len(got) != 1 || strings.Join(got["flux"], ",") != "apps/sandbox/**" {
		t.Fatalf("IgnorePathsByRepo = %v", got)
	}
}
