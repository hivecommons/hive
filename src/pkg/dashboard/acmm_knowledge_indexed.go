package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// acmmKnowledgeIndexedPaths are the knowledge directories the
// cross-session-knowledge criterion credits that the hive indexes once their
// repository is a knowledge git source (cmd/hive/boot_knowledge_seed.go
// probes the same two).
var acmmKnowledgeIndexedPaths = []string{"docs/knowledge", "src/docs/knowledge"}

// acmmKnowledgePrimaryRepo is the owner/repo whose knowledge directory the
// hive seeds as a git source at boot when knowledge.git_sources is empty:
// the project's primary repo (cfg.Project.PrimaryRepo), else its first repos entry. A bare name is
// qualified with project.org, the way the evaluation names repositories.
func acmmKnowledgePrimaryRepo(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	repo := strings.TrimSpace(cfg.Project.PrimaryRepo)
	if repo == "" && len(cfg.Project.Repos) > 0 {
		repo = strings.TrimSpace(cfg.Project.Repos[0])
	}
	if repo == "" {
		return ""
	}
	if !strings.Contains(repo, "/") {
		org := strings.TrimSpace(cfg.Project.Org)
		if org == "" {
			return ""
		}
		repo = org + "/" + repo
	}
	return repo
}

// acmmGitSourceRepo returns the owner/repo a knowledge git source URL names
// (https://host/owner/repo[.git] or git@host:owner/repo[.git]), or "" when
// the URL has no owner/repo tail.
func acmmGitSourceRepo(url string) string {
	u := strings.TrimSpace(url)
	u = strings.TrimSuffix(strings.TrimRight(u, "/"), ".git")
	if i := strings.Index(u, "://"); i >= 0 {
		u = u[i+3:]
	} else if i := strings.Index(u, ":"); i >= 0 {
		// scp-like git@host:owner/repo
		u = "host/" + u[i+1:]
	}
	parts := strings.Split(u, "/")
	if len(parts) < 3 {
		return ""
	}
	owner, name := parts[len(parts)-2], parts[len(parts)-1]
	if owner == "" || name == "" {
		return ""
	}
	return owner + "/" + name
}

// acmmGitSourceCoversKnowledgeDir reports whether a git source rooted at
// subpath indexes one of acmmKnowledgeIndexedPaths.
func acmmGitSourceCoversKnowledgeDir(subpath string) bool {
	s := strings.Trim(strings.TrimSpace(subpath), "/")
	if s == "" {
		return true
	}
	for _, p := range acmmKnowledgeIndexedPaths {
		if p == s || strings.HasPrefix(p, s+"/") {
			return true
		}
	}
	return false
}

// acmmKnowledgeIndexed reports whether the hive indexes fullRepo's
// docs/knowledge/ (or src/docs/knowledge/) (#22276). That is true when a
// configured knowledge.git_sources entry points at the repository and its
// subpath covers the directory, or when knowledge.git_sources is empty, no
// disconnect was recorded, and fullRepo is the primary repository the boot
// seed would add. The boot seed appends to the in-memory list, so a seeded
// hive matches through the first rule as well. A nil config gives no
// information and keeps the catalogue's static marker.
func acmmKnowledgeIndexed(cfg *config.Config, fullRepo string) bool {
	if cfg == nil {
		return true
	}
	fullRepo = strings.TrimSpace(fullRepo)
	if fullRepo == "" {
		return false
	}
	for _, gs := range cfg.Knowledge.GitSources {
		if strings.EqualFold(acmmGitSourceRepo(gs.URL), fullRepo) && acmmGitSourceCoversKnowledgeDir(gs.Subpath) {
			return true
		}
	}
	if len(cfg.Knowledge.GitSources) > 0 || cfg.Knowledge.GitSourcesDisconnected {
		return false
	}
	return strings.EqualFold(acmmKnowledgePrimaryRepo(cfg), fullRepo)
}

// acmmKnowledgeNotIndexedNote is the hive-use note for a repository whose
// knowledge directory the hive does not read.
func acmmKnowledgeNotIndexedNote(cfg *config.Config) string {
	where := "its primary repository"
	if p := acmmKnowledgePrimaryRepo(cfg); p != "" {
		where = "its primary repository (" + p + ")"
	}
	return "This hive does not read this repository's docs/knowledge/: it indexes that folder with no configuration only in " +
		where + ", and only while knowledge.git_sources is empty. An operator must add this repository as a " +
		"knowledge.git_sources entry before the hive reads it."
}

// HiveUseFor is HiveUse for one repository of this hive. It differs from
// HiveUse only for cross-session knowledge, which the hive reads only in the
// repositories it indexes as knowledge git sources (#22276).
func (c ACMMCriterion) HiveUseFor(cfg *config.Config, fullRepo string) (ACMMHiveUse, string) {
	if c.ID == acmmCrossSessionKnowledgeID && !acmmKnowledgeIndexed(cfg, fullRepo) {
		return ACMMHiveUseInformational, acmmKnowledgeNotIndexedNote(cfg)
	}
	return c.HiveUse()
}
