package ingest

import (
	"testing"

	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// TestLineageSourcesClassifiesEveryInput pins that the lineage block
// records every file the ingest reads, not only the CI definitions
// spec.sources carries (hivecommons/hive#28760).
func TestLineageSourcesClassifiesEveryInput(t *testing.T) {
	files := map[string][]byte{
		".github/workflows/ci.yml":          []byte("on: [push]"),
		".github/workflows/release.yml":     []byte("on: [push]"),
		".tekton/pipeline.yaml":             []byte("apiVersion: tekton.dev/v1"),
		"ci/tekton/build.yaml":              []byte("apiVersion: tekton.dev/v1"),
		BranchRulesPath:                     []byte("{}"),
		"CODEOWNERS":                        []byte("* @team"),
		".github/codeowners":                []byte("* @team"),
		"OWNERS":                            []byte("approvers:\n- alice\n"),
		"docs/maintainers.md":               []byte("- alice\n"),
		".github/ISSUE_TEMPLATE/bug.yml":    []byte("name: bug\n"),
		".github/ISSUE_TEMPLATE/config.yml": []byte("blank_issues_enabled: false\n"),
		".github/pull_request_template.md":  []byte("- [ ] tested\n"),
		"CONTRIBUTING.md":                   []byte("be nice\n"),
		".github/labels.yaml":               []byte("bug: ff0000\n"),
		".github/settings.yml":              []byte("branches:\n"),
	}
	got := LineageSources(files)
	// Path order (sortedPaths is lexical): dot-prefixed, then upper-case,
	// then lower-case.
	want := []workflowmodel.LineageSource{
		{Kind: "issue-templates", Path: ".github/ISSUE_TEMPLATE/bug.yml"},
		{Kind: "issue-templates", Path: ".github/ISSUE_TEMPLATE/config.yml"},
		{Kind: "codeowners", Path: ".github/codeowners"},
		{Kind: "labels", Path: ".github/labels.yaml"},
		{Kind: "pull-request-template", Path: ".github/pull_request_template.md"},
		{Kind: "settings", Path: ".github/settings.yml"},
		{Kind: "github-actions", Path: ".github/workflows/ci.yml"},
		{Kind: "github-actions", Path: ".github/workflows/release.yml"},
		{Kind: "branch-rules", Path: BranchRulesPath},
		{Kind: "tekton", Path: ".tekton/pipeline.yaml"},
		{Kind: "codeowners", Path: "CODEOWNERS"},
		{Kind: "contributing", Path: "CONTRIBUTING.md"},
		{Kind: "owners", Path: "OWNERS"},
		{Kind: "tekton", Path: "ci/tekton/build.yaml"},
		{Kind: "owners", Path: "docs/maintainers.md"},
	}
	if len(got) != len(want) {
		t.Fatalf("LineageSources = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("LineageSources[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
	// An input nothing matches is recorded as "other", never dropped.
	if got := LineageSources(map[string][]byte{"CONVENTIONS.txt": nil}); len(got) != 1 || got[0].Kind != "other" || got[0].Path != "CONVENTIONS.txt" {
		t.Fatalf("unmatched input = %v", got)
	}
}

func TestLineageForRecordsSourceAndTool(t *testing.T) {
	l := LineageFor("github", "github.example.com", "acme/widgets", "0123abc", map[string][]byte{".github/workflows/ci.yml": []byte("on: [push]")}, "2026-12-30")
	if l.Forge != (workflowmodel.LineageForge{Kind: "github", Host: "github.example.com"}) ||
		l.Repository != "acme/widgets" || l.Commit != "0123abc" || l.ReadAt != "2026-12-30" {
		t.Fatalf("lineage = %+v", l)
	}
	if len(l.DerivedFrom) != 1 || l.DerivedFrom[0].Kind != "github-actions" {
		t.Fatalf("derivedFrom = %v", l.DerivedFrom)
	}
	if l.Made == nil || l.Made.How != workflowmodel.LineageHowIngested || l.Made.Tool != LineageTool || l.Made.Version != LineageToolVersion {
		t.Fatalf("made = %+v", l.Made)
	}
	// A pasted-files ingest records no forge, repository or commit.
	l = LineageFor("", "", "", "", map[string][]byte{".github/workflows/ci.yml": []byte("on: [push]")}, "2026-12-30")
	if l.Forge.Kind != "" || l.Repository != "" || l.Commit != "" {
		t.Fatalf("pasted lineage = %+v", l)
	}
}
