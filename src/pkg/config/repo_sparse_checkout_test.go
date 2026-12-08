package config

import (
	"reflect"
	"testing"

	"github.com/hivecommons/hive/pkg/pathignore"
)

func sparseTestConfig(t *testing.T, optIn *bool, paths ...string) *Config {
	t.Helper()
	cfg := newPauseTestConfig(t, "flux", "web")
	cfg.Project.RepoPolicies = []RepoPolicy{{Repo: "flux", IgnorePaths: paths, SparseCheckoutIgnorePaths: optIn}}
	return cfg
}

func TestRepoSparseCheckoutPatternsOffByDefault(t *testing.T) {
	off := false
	for name, cfg := range map[string]*Config{
		"no policy":         newPauseTestConfig(t, "flux"),
		"key unset":         sparseTestConfig(t, nil, "apps/sandbox/**"),
		"key false":         sparseTestConfig(t, &off, "apps/sandbox/**"),
		"on, no paths":      sparseTestConfig(t, boolPtrSparse(true)),
		"on, invalid paths": sparseTestConfig(t, boolPtrSparse(true), "**"),
	} {
		if got := cfg.RepoSparseCheckoutPatterns("flux", "scanner"); got != nil {
			t.Errorf("%s: patterns = %v, want nil", name, got)
		}
	}
	var nilCfg *Config
	if got := nilCfg.RepoSparseCheckoutPatterns("flux", "scanner"); got != nil {
		t.Errorf("nil config: patterns = %v, want nil", got)
	}
}

func TestRepoSparseCheckoutPatternsOn(t *testing.T) {
	cfg := sparseTestConfig(t, boolPtrSparse(true), " ./clusters/*/apps/personal-*/** ", "apps/sandbox/**", "apps/sandbox/**", "generated/")
	got := cfg.RepoSparseCheckoutPatterns("acme/flux", "scanner")
	if len(got) < 5 {
		t.Fatalf("patterns = %v, want at least 5", got)
	}
	wantHead := []string{"/*", "!clusters/*/apps/personal-*/**", "!apps/sandbox/**", "!generated/", "/.[Gg][Ii][Tt][Hh][Uu][Bb]/"}
	if !reflect.DeepEqual(got[:5], wantHead) {
		t.Fatalf("patterns head = %v, want %v", got[:5], wantHead)
	}
	rest := got[5:]
	if len(rest) != len(sparseCheckoutProtectedRootNames) {
		t.Fatalf("root re-includes = %d, want %d", len(rest), len(sparseCheckoutProtectedRootNames))
	}
	if rest[1] != "/[Rr][Ee][Aa][Dd][Mm][Ee].[Mm][Dd]" {
		t.Errorf("README.md re-include = %q", rest[1])
	}

	// Another repo, with no policy, keeps a full checkout.
	if got := cfg.RepoSparseCheckoutPatterns("web", "scanner"); got != nil {
		t.Errorf("web patterns = %v, want nil", got)
	}
}

// The checkout excludes the same list the matcher and the kick's
// out-of-scope block use (hivecommons/hive#22388): the operator list plus
// the committed .hiveignore. A repo with only a .hiveignore still gets a
// sparse checkout, and the file alone does not opt a repo in.
func TestRepoSparseCheckoutPatternsIncludeHiveignore(t *testing.T) {
	installIgnoreFileSource(t, map[string][]string{
		"acme/flux": {"personal-*", "apps/sandbox/**"},
	})
	gh := "/.[Gg][Ii][Tt][Hh][Uu][Bb]/"

	fileOnly := sparseTestConfig(t, boolPtrSparse(true))
	want := []string{"/*", "!personal-*", "!apps/sandbox/**", gh}
	if got := fileOnly.RepoSparseCheckoutPatterns("flux", "scanner"); len(got) < len(want) || !reflect.DeepEqual(got[:len(want)], want) {
		t.Fatalf(".hiveignore-only patterns = %v, want head %v", got, want)
	}
	if !fileOnly.RepoPathIgnored("flux", "personal-notes/a.md") {
		t.Fatal("matcher does not ignore a .hiveignore path the checkout excludes")
	}

	both := sparseTestConfig(t, boolPtrSparse(true), "generated/", "apps/sandbox/**")
	want = []string{"/*", "!generated/", "!apps/sandbox/**", "!personal-*", gh}
	if got := both.RepoSparseCheckoutPatterns("flux", "scanner"); len(got) < len(want) || !reflect.DeepEqual(got[:len(want)], want) {
		t.Fatalf("union patterns = %v, want head %v", got, want)
	}

	if got := sparseTestConfig(t, nil).RepoSparseCheckoutPatterns("flux", "scanner"); got != nil {
		t.Fatalf("key unset with a .hiveignore: patterns = %v, want nil", got)
	}
}

func TestRepoSparseCheckoutPatternsExcludedLanes(t *testing.T) {
	cfg := sparseTestConfig(t, boolPtrSparse(true), "apps/sandbox/**")
	cfg.Agents["ci-maintainer"] = AgentConfig{Backend: "claude"}
	cfg.Agents["ci-maintainer-2"] = AgentConfig{Backend: "claude", ReplicaOf: "ci-maintainer"}
	cfg.Agents["runner"] = AgentConfig{Backend: "claude", Role: "tester"}
	for _, agent := range []string{"ci-maintainer", "CI-Maintainer", "ci-maintainer-2", "ci-maintainer-3", "test", "tester", "e2e-test", "integration_tests", "runner", "", "  "} {
		if got := cfg.RepoSparseCheckoutPatterns("flux", agent); got != nil {
			t.Errorf("agent %q: patterns = %v, want nil (full checkout)", agent, got)
		}
	}
	for _, agent := range []string{"scanner", "scanner-2", "quality", "architect", "contest", "attestation"} {
		if got := cfg.RepoSparseCheckoutPatterns("flux", agent); got == nil {
			t.Errorf("agent %q: patterns = nil, want sparse patterns", agent)
		}
	}
}

// The re-include list duplicates pathignore's unexported protected names;
// every entry must really be protected so the checkout and the matcher agree.
func TestSparseCheckoutProtectedRootNamesAreProtected(t *testing.T) {
	for _, name := range append([]string{".github/workflows/ci.yml"}, sparseCheckoutProtectedRootNames...) {
		if !pathignore.Protected(name) {
			t.Errorf("%q is not pathignore.Protected", name)
		}
	}
}

func TestRepoPolicySparseCheckoutCountsAsOverride(t *testing.T) {
	if repoPolicyHasNoOverrides(RepoPolicy{Repo: "flux", SparseCheckoutIgnorePaths: boolPtrSparse(false)}) {
		t.Fatal("a set sparse_checkout_ignore_paths must count as an override")
	}
}

func boolPtrSparse(v bool) *bool { return &v }
