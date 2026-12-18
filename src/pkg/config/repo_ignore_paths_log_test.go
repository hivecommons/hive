package config

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

// The live predicate is what every lane enumeration calls, so a skip must be
// visible from it: one line per repo and pattern, not one per path or per
// kick (hivecommons/hive#21574).
func TestRepoPathIgnoredLogsEachPatternOnce(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	cfg := newPauseTestConfig(t, "logonce-21574")
	cfg.Project.RepoPolicies = []RepoPolicy{{
		Repo:        "logonce-21574",
		IgnorePaths: []string{"apps/sandbox/**", "clusters/*/apps/personal-*/**"},
	}}

	// Repeated listings of the same tree, spelled bare and org-qualified.
	for i := 0; i < 3; i++ {
		for _, repo := range []string{"logonce-21574", "acme/logonce-21574"} {
			if !cfg.RepoPathIgnored(repo, "apps/sandbox/a.go") || !cfg.RepoPathIgnored(repo, "apps/sandbox/b.go") {
				t.Fatal("sandbox path not ignored")
			}
			if !cfg.RepoPathIgnored(repo, "clusters/prod/apps/personal-shop/m.yaml") {
				t.Fatal("personal path not ignored")
			}
			if cfg.RepoPathIgnored(repo, "apps/business/main.go") {
				t.Fatal("in-scope path ignored")
			}
			if cfg.RepoPathIgnored(repo, ".github/workflows/ci.yml") {
				t.Fatal("protected path ignored")
			}
		}
	}

	out := buf.String()
	if got := strings.Count(out, "pattern is skipping out-of-scope paths"); got != 2 {
		t.Fatalf("skip lines = %d, want one per pattern (2):\n%s", got, out)
	}
	for _, want := range []string{
		"repo=acme/logonce-21574",
		"pattern=apps/sandbox/**",
		"first_path=apps/sandbox/a.go",
		"pattern=clusters/*/apps/personal-*/**",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("log missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "apps/business") || strings.Contains(out, ".github") {
		t.Errorf("an in-scope path was logged as skipped:\n%s", out)
	}

	// A repo with no list stays silent.
	buf.Reset()
	if cfg.RepoPathIgnored("other-21574", "apps/sandbox/a.go") {
		t.Fatal("repo without a list ignored a path")
	}
	if buf.Len() != 0 {
		t.Fatalf("default-off repo logged: %s", buf.String())
	}
}
