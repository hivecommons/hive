package dashboard

import (
	"fmt"
	"strings"
)

// Gap-issue guidance for the contributor agents that pick ACMM gap issues up
// (#22275). A bare "add any one of these files" left a weak model to choose
// between dozens of paths with nothing to choose by, and some choices change
// how the repository's existing checks behave. The guidance here is static
// text per criterion: one recommended file where the pattern list offers a
// choice, a "Do not change" list and a check step for every gap issue, and a
// warning on files the hive's own agents read.
//
// Every string here ends up in an issue body that CreateIssue checks with
// issueshape.UnsubstitutedTemplatePlaceholder, so none may contain an
// angle-bracket token such as a hyphenated name in angle brackets (#22269).

// acmmIssueRecommendation is the one file a gap issue asks for and what it
// should hold.
type acmmIssueRecommendation struct {
	// file must be one of the criterion's patterns, or sit under one of its
	// directory patterns, so the recommended file passes the criterion.
	file string
	// guidance says what the file should contain and what to avoid.
	guidance string
}

// acmmAgentInstructionsGuidance is shared by the criteria that recommend
// AGENTS.md.
const acmmAgentInstructionsGuidance = "Write short, tool-agnostic instructions for AI agents: how to build and test the " +
	"repository and the conventions a change must follow. Take every command from the repository itself " +
	"(its README, CONTRIBUTING guide, Makefile or CI workflows) and name nothing it does not have."

// acmmIssueRecommendations maps a criterion ID to its recommended file. A
// criterion with no entry keeps its full pattern list as the choice: either
// its patterns depend on the repository's language or tooling, or its
// how-to-fix text already names the path to use.
var acmmIssueRecommendations = map[string]acmmIssueRecommendation{
	"acmm:prereq-code-style": {".editorconfig",
		"Add an `.editorconfig` with `root = true` and only settings that match how the files are already written. " +
			"Do not set `trim_trailing_whitespace` or `insert_final_newline` for `*.patch`, `*.diff` or Markdown files: " +
			"trailing whitespace is part of a patch's content and is a hard line break in Markdown, so an editor " +
			"applying those settings corrupts them the next time someone edits them. " +
			"Do not add a linter or formatter config (ESLint, Prettier, Ruff, golangci-lint, ShellCheck, Biome and the like) " +
			"instead: those change what the repository's existing checks report."},
	"acmm:prereq-pr-template": {".github/pull_request_template.md",
		"Keep it short: a summary prompt and a checklist that names only checks and steps the repository " +
			"already has (read its CONTRIBUTING guide and CI workflows to find them). Do not add boxes for " +
			"checks the repository does not run."},
	"acmm:prereq-issue-template": {".github/ISSUE_TEMPLATE/bug_report.md",
		"Add one bug-report template with YAML front matter (`name`, `about`) and a few short sections. " +
			"Use only labels that already exist in the repository."},
	"acmm:prereq-contrib-guide": {"CONTRIBUTING.md",
		"Explain how to build, test and submit a change, using only commands the repository already " +
			"documents or runs in CI."},
	"acmm:agent-instructions": {"AGENTS.md", acmmAgentInstructionsGuidance},
	"aef:session-continuity":  {"AGENTS.md", acmmAgentInstructionsGuidance},
	"aef:cross-tool-config":   {"AGENTS.md", acmmAgentInstructionsGuidance},
	"acmm:pr-acceptance-metric": {"docs/metrics.md",
		"Describe how the project measures whether pull requests are accepted (for example the share of PRs " +
			"merged versus closed) and where those numbers can be seen. Add no script or workflow."},
	"acmm:pr-review-rubric": {"docs/review-rubric.md",
		"List what a reviewer checks on a pull request, based on what the repository's CONTRIBUTING guide " +
			"and CI already require."},
	"acmm:quality-dashboard": {"docs/quality.md",
		"Describe where the project's quality signals (CI results, coverage, open bugs) can be seen today. " +
			"Add no script, page or workflow."},
	"acmm:auto-label": {".github/labeler.yml",
		"Map paths to labels that already exist in the repository. The file takes effect only once a labeling " +
			"workflow runs it; adding that workflow is a separate change."},
	"acmm:tier-classifier": {"docs/risk-tiers.md",
		"Describe how the project classifies changes by risk and what each tier requires before merge."},
	"acmm:security-ai-md": {"SECURITY-AI.md",
		"State the project's policy for AI-generated contributions: what agents may and may not change, and " +
			"how a person reviews their work."},
	"aef:structural-gates": {".github/CODEOWNERS",
		"Name only people or teams that already maintain the repository (from its maintainers file, README or " +
			"recent reviews); do not guess owners. If branch protection requires code-owner review, this file " +
			"decides who must approve every pull request."},
}

// acmmIssueRecommendationFor returns the criterion's recommended file, if it
// has one.
func acmmIssueRecommendationFor(criterion *ACMMCriterion) (acmmIssueRecommendation, bool) {
	rec, ok := acmmIssueRecommendations[criterion.ID]
	return rec, ok
}

// acmmIssueSummaryLine is the one-line plain summary at the top of a gap
// issue, before the ACMM metadata.
func acmmIssueSummaryLine(criterion *ACMMCriterion) string {
	if rec, ok := acmmIssueRecommendationFor(criterion); ok {
		return fmt.Sprintf("**Summary:** Add one new file, `%s`, so this repository meets the ACMM %q criterion. "+
			"Change nothing else.", rec.file, criterion.Name)
	}
	return fmt.Sprintf("**Summary:** Add one of the paths listed below so this repository meets the ACMM %q criterion. "+
		"Change nothing else.", criterion.Name)
}

// acmmIssueWhatsNeeded is the "What's needed" section body: the recommended
// file with the full pattern list folded away, or the full list when the
// criterion has no recommendation.
func acmmIssueWhatsNeeded(criterion *ACMMCriterion, advance string) string {
	var patterns strings.Builder
	for _, p := range criterion.Patterns {
		patterns.WriteString(fmt.Sprintf("- `%s`\n", p))
	}
	rec, ok := acmmIssueRecommendationFor(criterion)
	if !ok {
		return "This repository is missing one of the following files or directories:\n\n" +
			patterns.String() + "\n" + advance
	}
	return fmt.Sprintf("**Recommended file:** `%s`\n\n"+
		"%s\n\n"+
		"<details>\n<summary>Every path the ACMM check accepts (%d)</summary>\n\n"+
		"%s\n"+
		"%s\n\n"+
		"</details>",
		rec.file, rec.guidance, len(criterion.Patterns), patterns.String(), advance)
}

// acmmIssueHowToFix is the "How to fix" section body.
func acmmIssueHowToFix(criterion *ACMMCriterion) string {
	if rec, ok := acmmIssueRecommendationFor(criterion); ok {
		return fmt.Sprintf("Create `%s` as described above. The ACMM evaluation checks only that the file exists "+
			"and does not read its content, so write it for the people and tools that will read it.", rec.file)
	}
	return acmmCriterionHowToFix(criterion)
}

// acmmIssueHiveReadsNote is the line on a gap issue whose files the hive
// reads (ACMMHiveUseUsed) in the repository the issue is filed against:
// their content steers the hive's agents.
func acmmIssueHiveReadsNote(use ACMMHiveUse) string {
	if use != ACMMHiveUseUsed {
		return ""
	}
	return "\n\n**The hive reads this file.** Its content steers the hive's agents on every later issue and " +
		"pull request, so keep it short and accurate: describe only what the repository already does, and " +
		"do not invent commands, checks, labels or people."
}

// acmmWorkflowsDir is the directory an agent can push to only when the hive's
// App holds workflows: write.
const acmmWorkflowsDir = ".github/workflows/"

// acmmOnlyWorkflowPatterns reports whether every path the criterion accepts
// is a GitHub Actions workflow, so an agent without that permission cannot add
// any of them.
func acmmOnlyWorkflowPatterns(criterion *ACMMCriterion) bool {
	if len(criterion.Patterns) == 0 {
		return false
	}
	for _, p := range criterion.Patterns {
		if !strings.HasPrefix(p, acmmWorkflowsDir) {
			return false
		}
	}
	return true
}

// acmmIssueDoNotChange is the "Do not change" section body, on every gap
// issue. agentsPushWorkflows is true only when this hive's App is known to
// hold the workflows permission; otherwise the text keeps its warning
// (#28864).
func acmmIssueDoNotChange(criterion *ACMMCriterion, agentsPushWorkflows bool) string {
	var b strings.Builder
	b.WriteString("- **Existing files.** This issue adds new files only: do not edit, rename or delete any file " +
		"already in the repository.\n")
	switch {
	case acmmOnlyWorkflowPatterns(criterion) && agentsPushWorkflows:
		b.WriteString("- **Existing workflows in `" + acmmWorkflowsDir + "`.** Every path this criterion accepts is a " +
			"GitHub Actions workflow, so add the one new workflow file. Do not edit any existing workflow.\n")
	case acmmOnlyWorkflowPatterns(criterion):
		b.WriteString("- **Existing workflows in `" + acmmWorkflowsDir + "`.** Every path this criterion accepts is a " +
			"GitHub Actions workflow, and agents may not be able to push changes under `" + acmmWorkflowsDir +
			"` on this hive, so a person may have to add this file. Do not edit any existing workflow.\n")
	case agentsPushWorkflows:
		b.WriteString("- **Existing workflows in `" + acmmWorkflowsDir + "`.** Do not edit any existing workflow: " +
			"a workflow change alters what CI runs. Adding one new workflow file from the accepted paths is allowed.\n")
	default:
		b.WriteString("- **Anything under `" + acmmWorkflowsDir + "`.** Agents may not be able to push workflow " +
			"changes on this hive, so do not add or change a workflow; where an accepted path is a workflow, " +
			"that path is not available here. A workflow change also alters what CI runs.\n")
	}
	if rec, ok := acmmIssueRecommendationFor(criterion); ok {
		b.WriteString("- **Other files from the ACMM pattern list.** Add only `" + rec.file + "`.\n")
	} else {
		b.WriteString("- **Other files from the ACMM pattern list.** Add only one of them.\n")
	}
	if criterion.ID == "acmm:prereq-code-style" {
		b.WriteString("- **Linter and formatter configuration.** Do not add or change one: it changes what the " +
			"repository's existing checks report.\n")
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// acmmIssueCheckStep is the "Check" section body, on every gap issue.
func acmmIssueCheckStep(criterion *ACMMCriterion) string {
	want := "the new file or directory you added"
	if rec, ok := acmmIssueRecommendationFor(criterion); ok {
		want = "`" + rec.file + "` (shown as `?? " + rec.file + "`, or as its parent directory when that directory is new too)"
	}
	return "Before you commit, run:\n\n" +
		"```sh\ngit status --short\n```\n\n" +
		"It must list only " + want + ". If it lists any other path, undo that change before you commit."
}
