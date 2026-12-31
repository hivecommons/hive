package ingest

import (
	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/hivecommons/hive/pkg/workflowmodel/githubactions"
)

// LineageFor builds the metadata.lineage block for an ingest that read
// files (the tree a repository fetch returned, or pasted files) at commit
// (hivecommons/hive#28760). forgeKind and forgeHost say which forge the
// read went through and may be empty when there was none (pasted files, a
// cluster); commit may be empty when the read resolved to no commit. Every
// file the ingest kept is classified into derivedFrom, so the block
// records the ownership files, templates and branch rules spec.sources
// does not carry.
func LineageFor(forgeKind, forgeHost, repository, commit string, files map[string][]byte, readAt string) *workflowmodel.Lineage {
	return &workflowmodel.Lineage{
		Forge:       workflowmodel.LineageForge{Kind: forgeKind, Host: forgeHost},
		Repository:  repository,
		Commit:      commit,
		ReadAt:      readAt,
		DerivedFrom: LineageSources(files),
		Made: &workflowmodel.LineageMade{
			How: workflowmodel.LineageHowIngested, Tool: LineageTool, Version: LineageToolVersion,
		},
	}
}

// LineageTool and LineageToolVersion identify this package in the lineage
// blocks it writes. Bump the version when what the ingest understands
// changes, so a block always says which ingest produced it.
const (
	LineageTool        = "workflow-ingest"
	LineageToolVersion = "1"
)

// LineageSources classifies every path in files (the ReadTree selection)
// into a derivedFrom entry, in path order. The kinds are the
// workflowmodel.LineageKind* vocabulary; a path nothing matches keeps the
// generic "other" so the record never silently drops an input.
func LineageSources(files map[string][]byte) []workflowmodel.LineageSource {
	paths := sortedPaths(files)
	out := make([]workflowmodel.LineageSource, 0, len(paths))
	for _, p := range paths {
		out = append(out, workflowmodel.LineageSource{Kind: lineageSourceKind(p), Path: p})
	}
	return out
}

// lineageSourceKind maps one repo-relative path to its derivedFrom kind,
// using the same matchers the ingest reads with (tree.go, intake.go).
func lineageSourceKind(rel string) string {
	switch {
	case rel == BranchRulesPath:
		return workflowmodel.LineageKindBranchRules
	case githubactions.IsWorkflowPath(rel):
		return workflowmodel.LineageKindGitHubActions
	case underTektonDir(rel) || hintsPipeline(rel):
		return workflowmodel.LineageKindTekton
	case isIssueTemplatePath(rel) || isIssueTemplateConfig(rel):
		return workflowmodel.LineageKindIssueTemplates
	case isPRTemplatePath(rel):
		return workflowmodel.LineageKindPullRequestTemplate
	case pathIs(rel, "codeowners", ".github/codeowners", "docs/codeowners"):
		return workflowmodel.LineageKindCodeowners
	case pathIs(rel, "owners", "owners_aliases", "maintainers", "maintainers.md", ".github/maintainers.md", "docs/maintainers.md"):
		return workflowmodel.LineageKindOwners
	case pathIs(rel, "contributing.md", ".github/contributing.md", "docs/contributing.md"):
		return workflowmodel.LineageKindContributing
	case pathIs(rel, ".github/labels.yml", ".github/labels.yaml", ".github/labeler.yml", ".github/labeler.yaml"):
		return workflowmodel.LineageKindLabels
	case pathIs(rel, ".github/settings.yml"):
		return workflowmodel.LineageKindSettings
	default:
		return "other"
	}
}
