package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// acmmKnowledgeCfg is a two-repo hive whose primary repo is "main", with
// knowledge.git_sources left empty so the boot seed applies.
func acmmKnowledgeCfg() *config.Config {
	cfg := &config.Config{}
	cfg.Project.Org = "myorg"
	cfg.Project.Repos = []string{"main", "other"}
	cfg.Project.PrimaryRepo = "main"
	return cfg
}

// A repository that is not the project's primary repo and has no
// knowledge.git_sources entry must not be marked "used by the hive" for
// cross-session knowledge: the hive never reads its docs/knowledge/ (#22276).
func TestACMMCrossSessionKnowledge_NonPrimaryRepoNotUsed(t *testing.T) {
	c := crossSessionKnowledgeCriterion(t)
	use, note := c.HiveUseFor(acmmKnowledgeCfg(), "myorg/other")
	if use == ACMMHiveUseUsed {
		t.Fatalf("non-primary repo hive_use = %q, want not %q", use, ACMMHiveUseUsed)
	}
	if use != ACMMHiveUseInformational {
		t.Errorf("non-primary repo hive_use = %q, want %q", use, ACMMHiveUseInformational)
	}
	for _, want := range []string{"knowledge.git_sources", "myorg/main"} {
		if !strings.Contains(note, want) {
			t.Errorf("note %q lacks %q", note, want)
		}
	}
}

// The primary repository still shows "used": the boot seed indexes it.
func TestACMMCrossSessionKnowledge_PrimaryRepoUsed(t *testing.T) {
	c := crossSessionKnowledgeCriterion(t)
	cfg := acmmKnowledgeCfg()
	if use, _ := c.HiveUseFor(cfg, "myorg/main"); use != ACMMHiveUseUsed {
		t.Errorf("primary repo hive_use = %q, want %q", use, ACMMHiveUseUsed)
	}
	// With no primary_repo the seed falls back to the first repos entry.
	cfg.Project.PrimaryRepo = ""
	if use, _ := c.HiveUseFor(cfg, "myorg/main"); use != ACMMHiveUseUsed {
		t.Errorf("first repo (no primary_repo) hive_use = %q, want %q", use, ACMMHiveUseUsed)
	}
	if use, _ := c.HiveUseFor(cfg, "myorg/other"); use == ACMMHiveUseUsed {
		t.Errorf("second repo (no primary_repo) hive_use = %q, want not used", use)
	}
}

func TestACMMKnowledgeIndexed_GitSources(t *testing.T) {
	gs := func(url, subpath string) config.GitSourceConfigYAML {
		return config.GitSourceConfigYAML{Name: "k", URL: url, Subpath: subpath, Layer: "project"}
	}
	tests := []struct {
		name    string
		sources []config.GitSourceConfigYAML
		disc    bool
		repo    string
		want    bool
	}{
		{"seed applies to primary", nil, false, "myorg/main", true},
		{"seed skips other repo", nil, false, "myorg/other", false},
		{"disconnect stops the seed", nil, true, "myorg/main", false},
		{"operator list replaces the seed", []config.GitSourceConfigYAML{gs("https://github.com/myorg/wiki", "")}, false, "myorg/main", false},
		{"https source for repo", []config.GitSourceConfigYAML{gs("https://github.com/myorg/other", "docs/knowledge")}, false, "myorg/other", true},
		{".git suffix and case", []config.GitSourceConfigYAML{gs("https://github.com/MyOrg/Other.git", "")}, false, "myorg/other", true},
		{"scp-style url", []config.GitSourceConfigYAML{gs("git@github.com:myorg/other.git", "src/docs/knowledge")}, false, "myorg/other", true},
		{"parent subpath covers it", []config.GitSourceConfigYAML{gs("https://github.com/myorg/other", "docs")}, false, "myorg/other", true},
		{"unrelated subpath", []config.GitSourceConfigYAML{gs("https://github.com/myorg/other", "docs/reflections")}, false, "myorg/other", false},
		{"seeded entry matches primary", []config.GitSourceConfigYAML{gs("https://github.com/myorg/main", "docs/knowledge")}, false, "myorg/main", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := acmmKnowledgeCfg()
			cfg.Knowledge.GitSources = tc.sources
			cfg.Knowledge.GitSourcesDisconnected = tc.disc
			if got := acmmKnowledgeIndexed(cfg, tc.repo); got != tc.want {
				t.Errorf("acmmKnowledgeIndexed(%s) = %v, want %v", tc.repo, got, tc.want)
			}
		})
	}
	if !acmmKnowledgeIndexed(nil, "myorg/other") {
		t.Error("nil config must keep the static marker")
	}
}

// The gap issue for a non-indexed repo says plainly that the hive will not
// read the folder and names the setting; the primary repo's keeps "used".
func TestACMMIssueContentFor_CrossSessionKnowledgePerRepo(t *testing.T) {
	c := crossSessionKnowledgeCriterion(t)
	cfg := acmmKnowledgeCfg()

	_, other := acmmIssueContentFor(c, cfg, "myorg/other", false)
	if strings.Contains(other, "**Used by the hive:**") {
		t.Errorf("non-primary issue claims the hive uses it:\n%s", other)
	}
	for _, want := range []string{"**Informational:**", "This hive will not read this repository's `docs/knowledge/`", "`knowledge.git_sources` entry"} {
		if !strings.Contains(other, want) {
			t.Errorf("non-primary issue lacks %q:\n%s", want, other)
		}
	}

	_, primary := acmmIssueContentFor(c, cfg, "myorg/main", false)
	if !strings.Contains(primary, "**Used by the hive:**") {
		t.Errorf("primary issue lost the used line:\n%s", primary)
	}
	if strings.Contains(primary, "This hive will not read") {
		t.Errorf("primary issue says the hive will not read it:\n%s", primary)
	}
}

// The recommendation reason must not say the hive reads the file for a repo
// whose knowledge directory it does not index.
func TestACMMRecommendFor_CrossSessionKnowledgeNotIndexed(t *testing.T) {
	c := acmmCriterionByID(t, acmmCrossSessionKnowledgeID)
	cfg := acmmKnowledgeCfg()
	other := acmmRecommendFactsFor(cfg, "myorg/other", nil)
	if !other.KnowledgeNotIndexed {
		t.Fatal("facts for the non-primary repo should say its knowledge is not indexed")
	}
	if _, _, reason := acmmRecommendFor(c, false, acmmAllFailing(), other); reason == "the hive reads this file" {
		t.Errorf("non-primary recommendation reason = %q", reason)
	}
	if acmmRecommendFactsFor(cfg, "myorg/main", nil).KnowledgeNotIndexed {
		t.Error("facts for the primary repo should say its knowledge is indexed")
	}
}

// The fleet-wide row is "used" when any evaluated repo is indexed, and not
// when none is.
func TestACMMAggregateHiveUse_CrossSessionKnowledge(t *testing.T) {
	c := *crossSessionKnowledgeCriterion(t)
	cfg := acmmKnowledgeCfg()
	if use, _ := acmmAggregateHiveUse(c, cfg, "myorg", []string{"other", "main"}); use != ACMMHiveUseUsed {
		t.Errorf("aggregate with primary = %q, want used", use)
	}
	if use, _ := acmmAggregateHiveUse(c, cfg, "myorg", []string{"other"}); use == ACMMHiveUseUsed {
		t.Errorf("aggregate without an indexed repo = %q, want not used", use)
	}
}
